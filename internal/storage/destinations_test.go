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

func TestDestinationRegistrationAndRevocation(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		owner, w, update := outboxFixture(t, ctx, db, false)
		stranger, err := db.ProvisionIdentity(ctx, "site", "another", 0, "en")
		if err != nil {
			t.Fatal(err)
		}
		if err = db.SetWebhook(ctx, owner.ID, "receiver"); err != nil {
			t.Fatal(err)
		}
		for _, channel := range []string{"telegram", "webhook", "Telegram", "WebHook", "bad/name", ""} {
			if _, err = db.RegisterDestination(ctx, owner.ID, delivery.Route{Channel: channel, Instance: "default"}, "recipient"); !errors.Is(err, delivery.ErrInvalidDestination) {
				t.Fatalf("invalid channel %s accepted: %v", channel, err)
			}
		}
		destinations, err := db.Destinations(ctx, owner.ID)
		if err != nil || len(destinations) != 3 {
			t.Fatalf("destinations: %d %v", len(destinations), err)
		}
		for _, d := range destinations {
			if d.Channel == "telegram" || d.Channel == "webhook" {
				if err = db.RevokeDestination(ctx, owner.ID, d.ID); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("reserved revocation: %v", err)
				}
			}
		}
		route := delivery.Route{Channel: "viber", Instance: "default"}
		id, err := db.RegisterDestination(ctx, owner.ID, route, "recipient")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.RegisterDestination(ctx, stranger.ID, route, "recipient"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("address stolen: %v", err)
		}
		if err = db.RevokeDestination(ctx, stranger.ID, id); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("foreign revocation: %v", err)
		}
		if err = db.SetSubscription(ctx, stranger.ID, id, delivery.SlotsFound, false); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("foreign update: %v", err)
		}
		if err = db.SetSubscription(ctx, owner.ID, id, "invalid", false); !errors.Is(err, delivery.ErrInvalidKind) {
			t.Fatalf("invalid subscription: %v", err)
		}
		if err = db.SetSubscription(ctx, owner.ID, id, delivery.ReminderDay, false); err != nil {
			t.Fatal(err)
		}
		add := func(fingerprint string) {
			t.Helper()
			update.StartedAt = time.Now()
			update.Appointments = append(update.Appointments, model.Appointment{Fingerprint: fingerprint, DateTime: update.StartedAt.Add(30 * time.Hour)})
			if _, err = db.SaveSearchHistory(ctx, owner, update); err != nil {
				t.Fatal(err)
			}
		}
		now := time.Now().Add(time.Minute)
		nextDelivery(t, ctx, db, "viber", now, false)
		add("first")
		claim := nextDelivery(t, ctx, db, "viber", now, true)
		if err = db.RevokeDestination(ctx, owner.ID, id); err != nil {
			t.Fatal(err)
		}
		if previous, err := db.RegisterDestination(ctx, owner.ID, route, "recipient"); err != nil || previous != id {
			t.Fatalf("reverification: %d %v", previous, err)
		}
		if _, _, ok, err := db.BeginDelivery(ctx, claim, now); err != nil || ok {
			t.Fatalf("stale registration: %v %v", ok, err)
		}
		destinations, err = db.Destinations(ctx, owner.ID)
		if err != nil || len(destinations) != 4 || destinations[3].Enabled[delivery.ReminderDay] {
			t.Fatal("lost opt-out on re-verification")
		}
		add("second")
		claim = nextDelivery(t, ctx, db, "viber", now, true)
		if err = db.SetSubscription(ctx, owner.ID, id, delivery.SlotsFound, false); err != nil {
			t.Fatal(err)
		}
		add("ignored")
		nextDelivery(t, ctx, db, "viber", now, false)
		if err = db.SetSubscription(ctx, owner.ID, id, delivery.SlotsFound, true); err != nil {
			t.Fatal(err)
		}
		if _, _, ok, err := db.BeginDelivery(ctx, claim, now); err != nil || ok {
			t.Fatalf("replayed after resubscription: %v %v", ok, err)
		}
		nextDelivery(t, ctx, db, "viber", now, false)
		add("fresh")
		claim = nextDelivery(t, ctx, db, "viber", now, true)
		if err = db.SetSubscription(ctx, owner.ID, id, delivery.ReminderDay, true); err != nil {
			t.Fatal(err)
		}
		if err = db.SetSubscription(ctx, owner.ID, id, delivery.SlotsFound, true); err != nil {
			t.Fatal(err)
		}
		if _, msg, ok, err := db.BeginDelivery(ctx, claim, now); err != nil || !ok || msg.Watch.ID != w.ID || len(msg.Slots) != 1 || msg.Slots[0].Fingerprint != "fresh" {
			t.Fatalf("fresh alert: %v %v", ok, err)
		}
	})
}

func TestReconnectJournalRespectsSubscription(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		owner, _, _ := outboxFixture(t, ctx, db, false)
		if err := db.BeginLuxMedReconnectForMode(ctx, owner); err != nil {
			t.Fatal(err)
		}
		dest, err := db.Destinations(ctx, owner.ID)
		if err != nil || len(dest) != 2 || dest[0].Channel != "telegram" {
			t.Fatal("fixture destination")
		}
		for _, enabled := range []bool{false, true} {
			if err := db.SetSubscription(ctx, owner.ID, dest[0].ID, delivery.ReconnectRequired, enabled); err != nil {
				t.Fatal(err)
			}
			if claim, err := db.ClaimLuxMedReconnectDeliveryForMode(ctx, owner, time.Now()); err != nil || claim.Attempt > 0 {
				t.Fatalf("unexpected claim %v %v", claim, err)
			}
		}
		if err := db.ResolveLuxMedReconnectForMode(ctx, owner, false); err != nil {
			t.Fatal(err)
		}
		if err := db.BeginLuxMedReconnectForMode(ctx, owner); err != nil {
			t.Fatal(err)
		}
		if claim, err := db.ClaimLuxMedReconnectDeliveryForMode(ctx, owner, time.Now()); err != nil || claim.Attempt != 1 {
			t.Fatalf("new episode %v %v", claim, err)
		}
	})
}
