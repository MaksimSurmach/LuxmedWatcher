package storage

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
)

func TestExpireBrowserPushOnlyRetiresMatchingSubscription(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		owner, err := db.ProvisionIdentity(ctx, "local", "owner", 1, "en")
		if err != nil {
			t.Fatal(err)
		}
		other, err := db.ProvisionIdentity(ctx, "local", "other", 2, "en")
		if err != nil {
			t.Fatal(err)
		}
		enroll := func(sealed string) int64 {
			t.Helper()
			id, err := db.RegisterBrowserPush(ctx, owner.ID, "local", "owner", "device", sealed)
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		dest := delivery.Destination{ID: enroll("first"), UserID: owner.ID, Address: "device"}
		if err := db.SetSubscription(ctx, owner.ID, dest.ID, delivery.SlotsFound, false); err != nil {
			t.Fatal(err)
		}
		// The provider's reply for the first subscription arrives after a refresh.
		if enroll("current") != dest.ID {
			t.Fatal("duplicate destination")
		}
		if err := db.ExpireBrowserPush(ctx, dest, "first"); err != nil {
			t.Fatal(err)
		}
		wrongOwner := dest
		wrongOwner.UserID = other.ID
		if err := db.ExpireBrowserPush(ctx, wrongOwner, "current"); err != nil {
			t.Fatal(err)
		}
		if got, err := db.BrowserPush(ctx, dest); err != nil || got != "current" {
			t.Fatal("late or cross-account expiry removed the new subscription")
		}
		for range 2 {
			if err := db.ExpireBrowserPush(ctx, dest, "current"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.BrowserPush(ctx, dest); !errors.Is(err, sql.ErrNoRows) {
			t.Fatal("expired subscription still active")
		}
		if rows, err := db.Destinations(ctx, owner.ID); err != nil || len(rows) != 0 {
			t.Fatal("expired destination still enabled")
		}
		if enroll("next") != dest.ID {
			t.Fatal("lost destination on re-enrollment")
		}
		if rows, err := db.Destinations(ctx, owner.ID); err != nil || len(rows) != 1 || rows[0].Enabled[delivery.SlotsFound] {
			t.Fatal("lost opt-out on re-enrollment")
		}
	})
}
