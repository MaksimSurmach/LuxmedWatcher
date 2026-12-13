package storage

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func TestTelegramReceiptCannotMoveToReplacementChat(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		owner, err := db.ProvisionIdentity(ctx, "site", "web", 0, "en")
		must(err)
		link := func(subject string) model.User {
			t.Helper()
			must(db.StartLink(ctx, owner.ID, "site", "web", "telegram", subject, "challenge"))
			must(db.AcceptLink(ctx, "telegram", subject, "challenge"))
			user, err := db.ResolveIdentity(ctx, "telegram", subject)
			must(err)
			return user
		}
		first := link("101")
		id, err := db.CreateWatch(ctx, model.Watch{UserID: owner.ID})
		must(err)
		now := time.Now().UTC().Add(time.Second)
		send := func(fp string) int64 {
			t.Helper()
			_, err := db.SaveSearchHistory(ctx, owner, SearchHistoryUpdate{WatchID: id, ConfigVersion: 1, Enqueue: true, StartedAt: now,
				Appointments: []model.Appointment{{Fingerprint: fp, DateTime: now.Add(time.Hour)}}})
			must(err)
			claim := nextDelivery(t, ctx, db, "telegram", now, true)
			_, msg, send, err := db.BeginDelivery(ctx, claim, now)
			must(err)
			if !send || len(msg.Slots) != 1 {
				t.Fatal("missing Telegram batch")
			}
			must(db.FinishDelivery(ctx, claim, delivery.Result{Outcome: delivery.Accepted, Receipt: "42"}, now))
			return msg.Slots[0].ID
		}
		check := func(actor model.User, want int64) {
			t.Helper()
			list, err := db.AvailableNotificationOptions(ctx, actor, id, 42, now, 10, NotificationOptionsCursor{})
			must(err)
			if want == 0 && len(list) == 0 {
				return
			}
			if len(list) != 1 || list[0].ID != want {
				t.Fatalf("chat %d: unexpected receipt entries, count=%d want slot=%d", actor.TelegramChatID, len(list), want)
			}
		}
		old := send("first")
		check(first, old)
		must(db.RevokeLink(ctx, owner.ID, "site", "web", "telegram", "101"))
		check(first, 0)
		next := link("102")
		check(next, 0)
		fresh := send("second")
		check(next, fresh)
		check(first, 0)
		if err := db.HideNotificationOption(ctx, next, id, 42, old, now); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("new chat hid old option: %v", err)
		}
		if err := db.HideNotificationOption(ctx, first, id, 42, fresh, now); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("revoked chat hid current option: %v", err)
		}
		check(next, fresh)
		must(db.HideNotificationOption(ctx, next, id, 42, fresh, now))
		check(next, 0)
		if _, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 101, TelegramChatID: 101}); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("revoked address reused: %v", err)
		}
	})
}

func TestReconnectOptOutCoversJournalAndIndependentAdapters(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		user, _, update := outboxFixture(t, ctx, db, false)
		now := update.StartedAt.Add(time.Second)
		tg := nextDelivery(t, ctx, db, "telegram", now, true)
		other := nextDelivery(t, ctx, db, "other", now, true)
		must(db.BeginLuxMedReconnectForMode(ctx, user))
		claim, err := db.ClaimLuxMedReconnectDelivery(ctx, user.ID, now)
		must(err)
		if claim.Attempt != 1 {
			t.Fatal("missing first journal claim")
		}
		must(db.RecordLuxMedReconnectRejection(ctx, user.ID, claim, now.Add(time.Hour), 1))
		must(db.SetSubscription(ctx, user.ID, tg.DestinationID, delivery.ReconnectRequired, false))
		must(db.ResumeLuxMedReconnectDelivery(ctx, user.ID, now))
		for _, enabled := range []bool{false, true} {
			must(db.SetSubscription(ctx, user.ID, tg.DestinationID, delivery.ReconnectRequired, enabled))
			due, err := db.LuxMedReconnectDeliveryDue(ctx, user.ID, now)
			must(err)
			if due {
				t.Fatal("old reminder due after subscription change")
			}
			if c, err := db.ClaimLuxMedReconnectDelivery(ctx, user.ID, now); err != nil || c.Attempt != 0 {
				t.Fatalf("legacy claim bypassed opt-out: %v %v", c, err)
			}
		}
		c := nextDelivery(t, ctx, db, "other", now, true)
		if _, msg, send, err := db.BeginDelivery(ctx, c, now); err != nil || !send || msg.Kind != delivery.ReconnectRequired {
			t.Fatalf("independent recipient: %v %v", send, err)
		}
		must(db.FinishDelivery(ctx, c, delivery.Result{Outcome: delivery.Accepted}, now))
		must(db.ResolveLuxMedReconnectForMode(ctx, user, false))
		must(db.SetSubscription(ctx, user.ID, other.DestinationID, delivery.ReconnectRequired, false))
		must(db.BeginLuxMedReconnectForMode(ctx, user))
		nextDelivery(t, ctx, db, "other", now, false)
		if c, err := db.ClaimLuxMedReconnectDelivery(ctx, user.ID, now); err != nil || c.Attempt != 1 {
			t.Fatalf("fresh Telegram reconnect: %v %v", c, err)
		}
	})
}

func TestActivationRequiresExistingUnblockedUser(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		user, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 88, TelegramChatID: 88, Status: model.UserStatusBlocked})
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []int64{user.ID, user.ID + 1} {
			if err := db.SetUserActive(ctx, id, model.UserRoleAdmin); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("unexpected activation %d: %v", id, err)
			}
		}
		current, err := db.UserByID(ctx, user.ID)
		if err != nil || current.Status != model.UserStatusBlocked || current.IsAdmin() {
			t.Fatalf("blocked account changed: %v", err)
		}
	})
}
