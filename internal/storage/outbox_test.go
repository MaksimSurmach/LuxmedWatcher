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

func outboxFixture(t *testing.T, ctx context.Context, db *DB, auto bool) (model.User, model.Watch, SearchHistoryUpdate) {
	t.Helper()
	user, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 42, TelegramChatID: 42, Status: model.UserStatusActive})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.sql.ExecContext(ctx, "INSERT INTO destinations(user_id,channel,instance,address,verified_at) VALUES($1,'other','default','private',$2)", user.ID, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	id, err := db.CreateWatch(ctx, model.Watch{UserID: user.ID, AutoBook: auto})
	if err != nil {
		t.Fatal(err)
	}
	watch, err := db.Watch(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	update := SearchHistoryUpdate{Enqueue: true, WatchID: id, ConfigVersion: watch.ConfigVersion, StartedAt: now, Complete: true, RenotifyAt: now.Add(-time.Hour),
		Appointments: []model.Appointment{{Fingerprint: "fixture", DateTime: now.Add(30 * time.Hour), RawPayload: "secret"}}}
	if _, err = db.SaveSearchHistory(ctx, user, update); err != nil {
		t.Fatal(err)
	}
	return user, watch, update
}

func nextDelivery(t *testing.T, ctx context.Context, db *DB, channel string, now time.Time, want bool) delivery.Claim {
	t.Helper()
	c, ok, err := db.ClaimDelivery(ctx, delivery.Route{Channel: channel, Instance: "default"}, now)
	if err != nil || ok != want {
		t.Fatalf("claim %s ok=%v want=%v err=%v", channel, ok, want, err)
	}
	return c
}

func TestOutboxIndependentDestinationsAndReceipt(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		user, w, update := outboxFixture(t, ctx, db, false)
		now := update.StartedAt.Add(time.Second)
		if _, err := db.SaveSearchHistory(ctx, user, update); err != nil {
			t.Fatal(err)
		}
		_, err := db.sql.ExecContext(ctx, "INSERT INTO destinations(user_id,channel,instance,address,verified_at) VALUES($1,'late','default','private',$2)", user.ID, now)
		if err != nil {
			t.Fatal(err)
		}
		nextDelivery(t, ctx, db, "late", now, false)
		tg := nextDelivery(t, ctx, db, "telegram", now, true)
		other := nextDelivery(t, ctx, db, "other", now, true)
		if tg.EventID != other.EventID || tg.DestinationID == other.DestinationID {
			t.Fatal("missing fanout")
		}
		for _, c := range []delivery.Claim{tg, other} {
			to, msg, send, err := db.BeginDelivery(ctx, c, now)
			if err != nil || !send || to.UserID != user.ID || len(msg.Slots) != 1 || msg.Slots[0].RawPayload != "" || msg.Watch.ID != w.ID {
				t.Fatalf("wrong content send=%v err=%v", send, err)
			}
		}
		if err := db.FinishDelivery(ctx, tg, delivery.Result{Outcome: delivery.Accepted, Receipt: "99"}, now); err != nil {
			t.Fatal(err)
		}
		if err := db.FinishDelivery(ctx, other, delivery.Result{Outcome: delivery.ProvenUnsent, RetryAfter: 2 * time.Minute}, now); err != nil {
			t.Fatal(err)
		}
		list, err := db.AvailableNotificationOptions(ctx, user.ID, w.ID, 99, now, 5, NotificationOptionsCursor{})
		if err != nil || len(list) != 1 {
			t.Fatalf("lost keyboard mapping: %d %v", len(list), err)
		}
		nextDelivery(t, ctx, db, "other", now.Add(time.Minute), false)
		nextDelivery(t, ctx, db, "telegram", now.Add(time.Hour), false)
		nextDelivery(t, ctx, db, "other", now.Add(2*time.Minute), true)
	})
}

func TestOutboxClaimExpiryAndUnknown(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		_, _, update := outboxFixture(t, ctx, db, false)
		now := update.StartedAt.Add(time.Second)
		type outcome struct {
			c   delivery.Claim
			ok  bool
			err error
		}
		results := make(chan outcome, 2)
		for range 2 {
			go func() {
				c, ok, err := db.ClaimDelivery(ctx, delivery.Route{Channel: "telegram", Instance: "default"}, now)
				results <- outcome{c, ok, err}
			}()
		}
		a, b := <-results, <-results
		if a.err != nil || b.err != nil || a.ok == b.ok {
			t.Fatalf("concurrent claims: %+v %+v", a, b)
		}
		if !a.ok {
			a = b
		}
		later := now.Add(2 * time.Minute)
		replacement := nextDelivery(t, ctx, db, "telegram", later, true)
		if _, _, ok, err := db.BeginDelivery(ctx, a.c, later); ok || !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("old token: %v %v", ok, err)
		}
		if _, _, ok, err := db.BeginDelivery(ctx, replacement, later); !ok || err != nil {
			t.Fatalf("leased: %v %v", ok, err)
		}
		if err := db.PurgeOutbox(ctx, later.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		nextDelivery(t, ctx, db, "telegram", later.Add(time.Hour), false)
		c := nextDelivery(t, ctx, db, "other", later, true)
		if _, err := db.sql.ExecContext(ctx, "UPDATE destinations SET revision=revision+1 WHERE id=$1", c.DestinationID); err != nil {
			t.Fatal(err)
		}
		if _, _, ok, err := db.BeginDelivery(ctx, c, later); ok || err != nil {
			t.Fatalf("superseded address: %v %v", ok, err)
		}
	})
}

func TestOutboxHeldUntilBookingDecision(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		user, w, update := outboxFixture(t, ctx, db, true)
		now := update.StartedAt.Add(time.Second)
		nextDelivery(t, ctx, db, "other", now, false)
		slot, err := db.BookableWatchSlot(ctx, w.ID, update.Appointments[0], now)
		if err != nil {
			t.Fatal(err)
		}
		attempt, err := db.ClaimBooking(ctx, user, w, slot, true)
		if err != nil {
			t.Fatal(err)
		}
		if err = db.ResolveSlotEvents(ctx, w, false); err != nil {
			t.Fatal(err)
		}
		nextDelivery(t, ctx, db, "other", now, false)
		if err = db.FinishBooking(ctx, attempt, w, "provider", now); err != nil {
			t.Fatal(err)
		}
		if err = db.ResolveSlotEvents(ctx, w, true); err != nil {
			t.Fatal(err)
		}
		for _, channel := range []string{"telegram", "other"} {
			c := nextDelivery(t, ctx, db, channel, now, true)
			_, msg, ok, err := db.BeginDelivery(ctx, c, now)
			if err != nil || !ok || msg.Kind != "confirmed" || msg.Booking.AttemptKey != "" || msg.Booking.ID != attempt.ID {
				t.Fatalf("wrong confirmation: %v %v %q", ok, err, msg.Kind)
			}
			if err = db.FinishDelivery(ctx, c, delivery.Result{Outcome: delivery.Accepted}, now); err != nil {
				t.Fatal(err)
			}
			nextDelivery(t, ctx, db, channel, now.Add(time.Hour), false)
			due := now.Add(6 * time.Hour)
			c = nextDelivery(t, ctx, db, channel, due, true)
			if _, msg, ok, err := db.BeginDelivery(ctx, c, due); !ok || err != nil || msg.Kind != "day" {
				t.Fatalf("missing day reminder %v %v %q", ok, err, msg.Kind)
			}
		}
	})
}
