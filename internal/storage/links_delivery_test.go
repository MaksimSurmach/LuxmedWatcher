package storage

import (
	"context"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func TestRevokeSecondaryInvalidatesDependentDeliveryOnly(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		user, err := db.ProvisionIdentity(ctx, "site", "web", 991, "en")
		must(err)
		route := delivery.Route{Channel: "chat", Instance: "eu"}
		must(db.StartLink(ctx, user.ID, "site", "web", "chat", "user", "digest"))
		must(db.AcceptLink(ctx, "chat", "user", "digest"))
		_, err = db.RegisterDestination(ctx, user.ID, route, "user")
		must(err)
		_, err = db.RegisterLinkedDestination(ctx, user.ID, delivery.Route{Channel: "push", Instance: "default"}, "device", "chat", "user")
		must(err)
		independent, err := db.RegisterDestination(ctx, user.ID, delivery.Route{Channel: "email", Instance: "default"}, "user")
		must(err)
		w, err := db.CreateWatch(ctx, model.Watch{UserID: user.ID, CityID: 1, ServiceID: 2})
		must(err)
		now := time.Now().UTC()
		_, err = db.SaveSearchHistory(ctx, user, SearchHistoryUpdate{Enqueue: true, WatchID: w, ConfigVersion: 1, Complete: true, StartedAt: now, Appointments: []model.Appointment{{Fingerprint: "slot", DateTime: now.Add(time.Hour)}}})
		must(err)
		now = now.Add(time.Second)
		claim, ok, err := db.ClaimDelivery(ctx, route, now)
		must(err)
		if !ok {
			t.Fatal("expected claim")
		}
		must(db.RevokeLink(ctx, user.ID, "site", "web", "chat", "user"))
		if _, _, ok, err := db.BeginDelivery(ctx, claim, now); err != nil || ok {
			t.Fatalf("revoked claim began delivery: %v", err)
		}
		// Claiming a queue entry carries no content. Authorization happens
		// before BeginDelivery hands any patient data to a channel.
		queued := nextDelivery(t, ctx, db, "push", now, true)
		if to, msg, ok, err := db.BeginDelivery(ctx, queued, now); err != nil || ok || to.Address != "" || len(msg.Slots) != 0 {
			t.Fatalf("queued delivery survived revocation: %v", err)
		}
		nextDelivery(t, ctx, db, "email", now, true)
		if dest, err := db.Destinations(ctx, user.ID); err != nil || len(dest) != 1 || dest[0].ID != independent {
			t.Fatal("incorrect destination revocation")
		}
		if _, err := db.RegisterDestination(ctx, user.ID, route, "user"); err == nil {
			t.Fatal("revoked identity reactivated via registration")
		}
	})
}

func TestTelegramLinkConfirmationIsExclusive(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		a, err := db.ProvisionIdentity(ctx, "site", "first", 901, "en")
		must(err)
		b, err := db.ProvisionIdentity(ctx, "site", "second", 902, "en")
		must(err)
		_, err = db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 127, TelegramChatID: 127, Status: model.UserStatusPendingInvite})
		must(err)
		must(db.StartLink(ctx, a.ID, "site", "first", "telegram", "127", "A"))
		must(db.StartLink(ctx, b.ID, "site", "second", "telegram", "127", "B"))
		results := make(chan error, 2)
		for _, digest := range []string{"A", "B"} {
			go func() { results <- db.AcceptLink(ctx, "telegram", "127", digest) }()
		}
		first, second := <-results, <-results
		if (first == nil) == (second == nil) {
			t.Fatalf("want exactly one success: %v %v", first, second)
		}
		tg, err := db.UserByTelegramID(ctx, 127)
		must(err)
		if !(tg.ID == a.ID && tg.ProfileKey == 901 || tg.ID == b.ID && tg.ProfileKey == 902) || tg.TelegramChatID != 127 {
			t.Fatal("bad owner or browser mapping")
		}
		primary, err := db.IsPrimaryIdentity(ctx, tg.ID, "telegram", "127")
		must(err)
		if primary {
			t.Fatal("secondary became primary")
		}
	})
}

func TestTelegramLinkRejectsNonemptyPendingAndActivatedAccounts(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		owner, err := db.ProvisionIdentity(ctx, "site", "web", 901, "en")
		must(err)
		pending, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 128, TelegramChatID: 128})
		must(err)
		_, err = db.CreateWatch(ctx, model.Watch{UserID: pending.ID})
		must(err)
		if err := db.StartLink(ctx, owner.ID, "site", "web", "telegram", "128", "spent"); err == nil {
			t.Fatal("nonempty pending account accepted")
		}
		must(db.StartLink(ctx, owner.ID, "site", "web", "telegram", "129", "fresh"))
		active, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 129, TelegramChatID: 129, Status: model.UserStatusActive})
		must(err)
		if err := db.AcceptLink(ctx, "telegram", "129", "fresh"); err == nil {
			t.Fatal("late account collision accepted")
		}
		current, err := db.UserByTelegramID(ctx, 129)
		must(err)
		if current.ID != active.ID || current.ProfileKey != 129 {
			t.Fatal("altered existing account")
		}
	})
}
