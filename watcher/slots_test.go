package watcher_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

func TestSlotCursorAndOriginalBatch(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "slots.sqlite"))
	must(err)
	defer db.Close()
	user, err := db.ProvisionIdentity(ctx, "site", "owner", 0, "en")
	must(err)
	_, err = db.ProvisionIdentity(ctx, "site", "other", 0, "en")
	must(err)
	route := delivery.Route{Channel: "push", Instance: "eu"}
	_, err = db.RegisterDestination(ctx, user.ID, route, "phone")
	must(err)
	engine, err := watcher.Open(ctx, db, watcher.Config{MasterKey: make([]byte, 32), MinimumInterval: time.Minute})
	must(err)
	defer engine.Close()
	owner, err := engine.Session(ctx, "site", "owner")
	must(err)
	other, err := engine.Session(ctx, "site", "other")
	must(err)
	id, err := db.CreateWatch(ctx, model.Watch{UserID: user.ID, CityID: 1, ServiceID: 2, NextDays: 4, CheckIntervalSeconds: 300})
	must(err)
	now := time.Now()
	today, _ := model.SearchDateBounds(now)
	midnight := today.AddDate(0, 0, 1)
	update := store.SearchHistoryUpdate{Enqueue: true, WatchID: id, ConfigVersion: 1, StartedAt: now, Complete: true,
		Appointments: []model.Appointment{
			{Fingerprint: "a", DateTime: midnight},
			{Fingerprint: "b", DateTime: midnight},
			{Fingerprint: "c", DateTime: midnight.AddDate(0, 0, 1)},
		}}
	rows, err := db.SaveSearchHistory(ctx, user, update)
	must(err)
	claim, ok, err := db.ClaimDelivery(ctx, route, now.Add(time.Second))
	must(err)
	if !ok || len(rows) != 3 {
		t.Fatal("missing initial batch")
	}
	_, _, ok, err = db.BeginDelivery(ctx, claim, now.Add(time.Second))
	must(err)
	if !ok {
		t.Fatal("delivery did not start")
	}
	must(db.FinishDelivery(ctx, claim, delivery.Result{Outcome: delivery.Accepted}, now.Add(time.Second)))
	q := watcher.SlotQuery{Date: midnight.Format(time.DateOnly), Limit: 1}
	first, err := owner.ListSlots(ctx, q)
	must(err)
	if len(first.Slots) != 1 || first.Slots[0].ID != rows[0].ID || first.NextCursor == "" {
		t.Fatalf("first page: %+v", first)
	}
	must(owner.HideSlot(ctx, rows[0].ID))
	q.Cursor = first.NextCursor
	second, err := owner.ListSlots(ctx, q)
	must(err)
	if len(second.Slots) != 1 || second.Slots[0].ID != rows[1].ID || second.NextCursor != "" {
		t.Fatalf("unstable cursor or date: %+v", second)
	}

	_, _, err = db.UpsertAppointmentHistory(ctx, id, model.Appointment{Fingerprint: "later", DateTime: midnight.Add(time.Hour)})
	must(err)
	q = watcher.SlotQuery{Limit: 10}
	fromBatch, err := owner.ForDelivery(ctx, claim.EventID, q)
	must(err)
	if len(fromBatch.Slots) != 2 || fromBatch.Slots[0].ID != rows[1].ID || fromBatch.Slots[1].ID != rows[2].ID {
		t.Fatalf("batch changed: %+v", fromBatch)
	}
	foreign, err := other.ForDelivery(ctx, claim.EventID, q)
	must(err)
	if len(foreign.Slots) != 0 || foreign.NextCursor != "" {
		t.Fatal("foreign event visible")
	}
	if _, err = owner.ForDelivery(ctx, 0, q); !errors.Is(err, watches.ErrInvalid) {
		t.Fatal("zero event escaped scope")
	}
	for _, bad := range []watcher.SlotQuery{{Limit: 0}, {Limit: 101}, {Limit: 1, Cursor: "bogus"}, {Limit: 1, Date: "2030-02-29"}} {
		if _, err = owner.ListSlots(ctx, bad); !errors.Is(err, watches.ErrInvalid) {
			t.Fatalf("accepted query %+v: %v", bad, err)
		}
	}
}
