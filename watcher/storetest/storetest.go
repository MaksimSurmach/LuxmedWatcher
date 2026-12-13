// Package storetest exercises Watcher storage implementations without a driver,
// SQL dialect, or an import of internal packages. Use only a disposable database.
package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// Backend is the subset exercised by the portable suite.
type Backend interface {
	store.Backend
	watches.Store
	delivery.Queue
	MarkWatchCheckedForMode(context.Context, model.User, model.Watch, bool, string) error
	PurgeUnavailableSlots(context.Context, time.Time, time.Time) error
	HistoryByIDs(context.Context, int64, time.Time, []int64) ([]model.AppointmentHistory, error)
}

// Run needs an empty database with one active user and one verified destination
// subscribed to slot notifications on route. Run acquires and releases the engine.
func Run(t *testing.T, db Backend, u model.User, route delivery.Route) {
	t.Helper()
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	owner, err := db.AcquireOwner(ctx)
	must(err)
	if _, err := db.AcquireOwner(ctx); !errors.Is(err, store.ErrOwnerBusy) {
		t.Fatalf("second engine: %v", err)
	}
	id, err := db.CreateWatch(ctx, model.Watch{UserID: u.ID, CityID: 1, ServiceID: 2, NextDays: 10, CheckIntervalSeconds: 300})
	must(err)
	w, err := db.Watch(ctx, id)
	must(err)
	must(db.MarkWatchCheckedForMode(ctx, u, w, true, ""))
	now := time.Now().UTC()
	update := store.SearchHistoryUpdate{
		WatchID: id, ConfigVersion: w.ConfigVersion, StartedAt: now, Complete: true,
		Appointments: []model.Appointment{{Fingerprint: "storetest", DateTime: now.Add(48 * time.Hour)}},
	}
	old, err := db.SaveSearchHistory(ctx, u, update)
	must(err)
	if len(old) != 1 {
		t.Fatalf("initial slots: %d", len(old))
	}
	// A user edit and a concurrent stale search may complete in either order,
	// but the stale result must never remain available after the edit.
	done := make(chan error, 1)
	go func() { done <- db.UpdateWatch(ctx, w) }()
	_, _ = db.SaveSearchHistory(ctx, u, update)
	must(<-done)
	if err := db.UpdateWatch(ctx, w); err == nil {
		t.Fatal("stale edit accepted")
	}
	if _, err := db.SaveSearchHistory(ctx, u, update); err == nil {
		t.Fatal("stale search accepted")
	}
	stale, err := db.HistoryByIDs(ctx, u.ID, now, []int64{old[0].ID})
	must(err)
	if len(stale) != 0 {
		t.Fatal("stale slots available after edit")
	}
	must(db.PurgeUnavailableSlots(ctx, now, now))
	w, err = db.Watch(ctx, id)
	must(err)
	update.ConfigVersion = w.ConfigVersion
	update.Enqueue = true
	slots, err := db.SaveSearchHistory(ctx, u, update)
	must(err)
	if len(slots) != 1 || slots[0].ID == old[0].ID {
		t.Fatal("deleted slot ID reused or inventory missing")
	}

	type reservation struct {
		ok  bool
		err error
	}
	claims := make(chan reservation, 2)
	for range 2 {
		go func() {
			_, ok, err := db.ClaimDelivery(ctx, route, now.Add(time.Second))
			claims <- reservation{ok, err}
		}()
	}
	a, b := <-claims, <-claims
	must(a.err)
	must(b.err)
	if a.ok == b.ok {
		t.Fatalf("concurrent delivery claims: %t / %t", a.ok, b.ok)
	}

	booking, err := db.ClaimBooking(ctx, u, w, slots[0], false)
	must(err)
	if booking.AttemptKey == "" {
		t.Fatal("missing booking attempt key")
	}
	if _, err := db.ClaimBooking(ctx, u, w, slots[0], false); err == nil {
		t.Fatal("duplicate booking")
	}
	must(owner.Release(ctx))
	if _, err := db.AcquireOwner(ctx); !errors.Is(err, store.ErrOwnerBusy) {
		t.Fatalf("rebound a handle that still has delayed operations: %v", err)
	}
	if err := db.UpdateWatch(ctx, w); !errors.Is(err, store.ErrOwnerLost) {
		t.Fatalf("stale engine wrote a search: %v", err)
	}
	wrong := booking
	wrong.AttemptKey += "x"
	if err := db.FinishBooking(ctx, wrong, w, "provider", now); err == nil {
		t.Fatal("accepted another attempt's confirmation")
	}
	must(db.FinishBooking(ctx, booking, w, "provider", now))
	must(db.FinishBooking(ctx, booking, w, "provider", now))
	if err := db.RejectBooking(ctx, booking, store.BookingSlotTaken); err == nil {
		t.Fatal("late rejection reversed a confirmation")
	}
	confirmed, err := db.BookingBySlot(ctx, u.ID, slots[0].ID)
	must(err)
	if confirmed.Status != "confirmed" {
		t.Fatalf("late booking result: %q", confirmed.Status)
	}
}
