package watcher_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
)

func TestSessionSubscriptions(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "subscriptions.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	user, err := db.ProvisionIdentity(ctx, "site", "owner", 0, "en")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ProvisionIdentity(ctx, "site", "stranger", 0, "en"); err != nil {
		t.Fatal(err)
	}
	route := delivery.Route{Channel: "push", Instance: "eu"}
	id, err := db.RegisterDestination(ctx, user.ID, route, "verified-device")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := watcher.Open(ctx, db, watcher.Config{MasterKey: make([]byte, 32), MinimumInterval: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	owner, err := engine.Session(ctx, "site", "owner")
	if err != nil {
		t.Fatal(err)
	}
	other, err := engine.Session(ctx, "site", "stranger")
	if err != nil {
		t.Fatal(err)
	}
	if list, err := other.Destinations(ctx); err != nil || len(list) != 0 {
		t.Fatal("foreign device visible")
	}
	if err = other.SetSubscription(ctx, id, delivery.SlotsFound, false); err == nil {
		t.Fatal("foreign update accepted")
	}
	if err = owner.SetSubscription(ctx, id, "bad-kind", false); !errors.Is(err, delivery.ErrInvalidKind) {
		t.Fatalf("validation: %v", err)
	}
	list, err := owner.Destinations(ctx)
	if err != nil || len(list) != 1 || list[0].Route != route || list[0].ID != id || !list[0].Enabled[delivery.SlotsFound] {
		t.Fatalf("registration: %+v %v", list, err)
	}
	if err = owner.SetSubscription(ctx, id, delivery.SlotsFound, false); err != nil {
		t.Fatal(err)
	}
	list, err = owner.Destinations(ctx)
	if err != nil || len(list) != 1 || list[0].Enabled[delivery.SlotsFound] || !list[0].Enabled[delivery.ReconnectRequired] {
		t.Fatalf("preferences: %+v %v", list, err)
	}
	if err = db.RevokeDestination(ctx, user.ID, id); err != nil {
		t.Fatal(err)
	}
	if list, err = owner.Destinations(ctx); err != nil || len(list) != 0 {
		t.Fatalf("revoked: %+v %v", list, err)
	}
	if err = owner.SetSubscription(ctx, id, delivery.SlotsFound, true); err == nil {
		t.Fatal("revoked device updated")
	}
}
