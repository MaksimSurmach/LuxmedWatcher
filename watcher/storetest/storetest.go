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
	store.Destinations
	store.SlotReader
	watches.Store
	delivery.Queue
	MarkWatchCheckedForMode(context.Context, model.User, model.Watch, bool, string) error
	PurgeUnavailableSlots(context.Context, time.Time, time.Time) error
	HistoryByIDs(context.Context, int64, time.Time, []int64) ([]model.AppointmentHistory, error)
}

// Fixture supplies two active users. Only User has a verified destination on
// Route. Successor must be a separate engine handle for the same database.
type Fixture struct {
	User, OtherUser model.User
	Route           delivery.Route
	Successor       Backend
	// RotateCredentials persists a sign-in mode change and reloads the user.
	RotateCredentials func(context.Context, model.User) (model.User, error)
	// SQLite implementations should replace the stored timestamp with the
	// supplied legacy text. Leave nil for engines without legacy SQLite rows.
	SetLegacyTime func(ctx context.Context, slotID int64, value string) error
}

// Run acquires and releases both engines on an otherwise empty database.
func Run(t *testing.T, db Backend, f Fixture) {
	t.Helper()
	ctx := t.Context()
	if f.User.ID == f.OtherUser.ID || !f.User.IsActive() || !f.OtherUser.IsActive() || f.Successor == nil || f.RotateCredentials == nil {
		t.Fatal("need two active users, two handles and credential rotation")
	}
	owner, err := db.AcquireOwner(ctx)
	must(t, err)
	if _, err := f.Successor.AcquireOwner(ctx); !errors.Is(err, store.ErrOwnerBusy) {
		t.Fatalf("second engine: %v", err)
	}

	id, err := db.CreateWatch(ctx, model.Watch{UserID: f.User.ID, CityID: 1, ServiceID: 2, NextDays: 10, CheckIntervalSeconds: 300})
	must(t, err)
	w, err := db.Watch(ctx, id)
	must(t, err)
	must(t, db.MarkWatchCheckedForMode(ctx, f.User, w, true, ""))
	checked, err := db.Watch(ctx, id)
	must(t, err)
	if w.ConfigVersion != 1 || checked.ConfigVersion != w.ConfigVersion {
		t.Fatalf("background check changed watch version: %d -> %d", w.ConfigVersion, checked.ConfigVersion)
	}
	u, err := f.RotateCredentials(ctx, f.User)
	must(t, err)
	if u.ID != f.User.ID || u.CredentialRevision == f.User.CredentialRevision {
		t.Fatal("credential revision did not change")
	}
	w, err = db.Watch(ctx, id)
	must(t, err)
	now := time.Now().UTC().Truncate(time.Second)
	update := store.SearchHistoryUpdate{
		WatchID: id, ConfigVersion: w.ConfigVersion, StartedAt: now, Complete: true,
		Appointments: []model.Appointment{{Fingerprint: "storetest", DateTime: now.Add(48 * time.Hour)}},
	}
	if _, err := db.SaveSearchHistory(ctx, f.User, update); !errors.Is(err, store.ErrCredentialsChanged) {
		t.Fatalf("stale login search: %v", err)
	}
	old, err := db.SaveSearchHistory(ctx, u, update)
	must(t, err)
	if len(old) != 1 || old[0].SeenCount != 1 {
		t.Fatal("stale login wrote inventory or initial slot missing")
	}
	checkPartialSearch(t, db, f, u, update, old[0])
	update.StartedAt = time.Now().UTC()
	old, err = db.SaveSearchHistory(ctx, u, update)
	must(t, err)
	if len(old) != 1 {
		t.Fatal("missing slot before concurrent edit")
	}

	// Either order is legal. The stale result must never survive the edit.
	done := make(chan error, 1)
	go func() { done <- db.UpdateWatch(ctx, w) }()
	_, searchErr := db.SaveSearchHistory(ctx, u, update)
	must(t, <-done)
	if searchErr != nil && !errors.Is(searchErr, model.ErrWatchChanged) {
		t.Fatalf("unexpected concurrent search error: %v", searchErr)
	}
	if err := db.UpdateWatch(ctx, w); !errors.Is(err, model.ErrWatchChanged) {
		t.Fatalf("stale edit: %v", err)
	}
	for _, version := range []int64{w.ConfigVersion, 0} {
		update.ConfigVersion = version
		if _, err := db.SaveSearchHistory(ctx, u, update); !errors.Is(err, model.ErrWatchChanged) {
			t.Fatalf("search version %d: %v", version, err)
		}
	}
	stale, err := db.HistoryByIDs(ctx, u.ID, now, []int64{old[0].ID})
	must(t, err)
	if len(stale) != 0 {
		t.Fatal("stale slots available after edit")
	}
	must(t, db.PurgeUnavailableSlots(ctx, now, now))
	w, err = db.Watch(ctx, id)
	must(t, err)
	update.ConfigVersion = w.ConfigVersion
	update.Enqueue = true
	slots, err := db.SaveSearchHistory(ctx, u, update)
	must(t, err)
	if len(slots) != 1 || slots[0].ID <= old[0].ID {
		t.Fatal("deleted slot ID reused or inventory missing")
	}
	checkDelivery(t, db, f, now.Add(time.Minute))
	checkHandoff(t, db, owner, f.Successor, u, w, slots[0])
}

func checkPartialSearch(t *testing.T, db Backend, f Fixture, u model.User, update store.SearchHistoryUpdate, slot model.AppointmentHistory) {
	t.Helper()
	ctx := t.Context()
	zone, err := time.LoadLocation("Europe/Warsaw")
	must(t, err)
	instant := slot.DateTime.In(zone)
	day := time.Date(instant.Year(), instant.Month(), instant.Day(), 0, 0, 0, 0, zone)
	if f.SetLegacyTime != nil {
		must(t, f.SetLegacyTime(ctx, slot.ID, instant.String()))
		before, err := db.HistoryByIDs(ctx, u.ID, instant.Add(-time.Second), []int64{slot.ID})
		must(t, err)
		after, err := db.HistoryByIDs(ctx, u.ID, instant.Add(time.Second), []int64{slot.ID})
		must(t, err)
		if len(before) != 1 || !before[0].DateTime.Equal(instant) || len(after) != 0 {
			t.Fatal("legacy timestamp changed the slot's instant")
		}
	}
	update.Complete = false
	update.Appointments = []model.Appointment{{Fingerprint: "adjacent", DateTime: day.AddDate(0, 0, 1)}}
	adjacent, err := db.SaveSearchHistory(ctx, u, update)
	must(t, err)
	if len(adjacent) != 1 {
		t.Fatal("missing adjacent slot")
	}
	window := store.SlotWindow{AsOf: update.StartedAt, From: day, Until: day.AddDate(0, 0, 1), Limit: 2}
	page, err := db.ListAvailableSlots(ctx, u.ID, window)
	must(t, err)
	if len(page) != 1 || page[0].ID != slot.ID {
		t.Fatal("date page crossed a calendar boundary")
	}
	window.From, window.Until = time.Time{}, time.Time{}
	window.After = model.AvailableSlot{ID: slot.ID, DateTime: slot.DateTime}
	page, err = db.ListAvailableSlots(ctx, u.ID, window)
	must(t, err)
	if len(page) != 1 || page[0].ID != adjacent[0].ID {
		t.Fatal("slot cursor did not resume after previous row")
	}
	update.Appointments = nil
	update.StartedAt = time.Now().UTC().Add(time.Second)
	update.CompleteDays = []time.Time{day}
	_, err = db.SaveSearchHistory(ctx, u, update)
	must(t, err)
	rows, err := db.HistoryByIDs(ctx, u.ID, update.StartedAt, []int64{slot.ID, adjacent[0].ID})
	must(t, err)
	if len(rows) != 1 || rows[0].ID != adjacent[0].ID {
		t.Fatal("partial result did not preserve exactly the unchecked day")
	}
}

func checkDelivery(t *testing.T, db Backend, f Fixture, now time.Time) {
	t.Helper()
	ctx := t.Context()
	type reservation struct {
		claim delivery.Claim
		ok    bool
		err   error
	}
	claims := make(chan reservation, 2)
	for range 2 {
		go func() {
			c, ok, err := db.ClaimDelivery(ctx, f.Route, now)
			claims <- reservation{c, ok, err}
		}()
	}
	a, b := <-claims, <-claims
	must(t, a.err)
	must(t, b.err)
	if a.ok == b.ok {
		t.Fatalf("concurrent delivery claims: %t / %t", a.ok, b.ok)
	}
	if !a.ok {
		a = b
	}
	if err := db.SetSubscription(ctx, f.OtherUser.ID, a.claim.DestinationID, delivery.SlotsFound, false); err == nil {
		t.Fatal("foreign subscription write accepted")
	}
	to, msg, send, err := db.BeginDelivery(ctx, a.claim, now)
	must(t, err)
	if !send || to.UserID != f.User.ID || to.ID != a.claim.DestinationID || len(msg.Slots) != 1 {
		t.Fatal("delivery did not reach the intended recipient")
	}
	must(t, db.FinishDelivery(ctx, a.claim, delivery.Result{Outcome: delivery.Accepted}, now))
	window := store.SlotWindow{AsOf: now, EventID: a.claim.EventID, Limit: 2}
	own, err := db.ListAvailableSlots(ctx, f.User.ID, window)
	must(t, err)
	foreign, err := db.ListAvailableSlots(ctx, f.OtherUser.ID, window)
	must(t, err)
	if len(own) != 1 || own[0].ID != msg.Slots[0].ID || len(foreign) != 0 {
		t.Fatal("event batch not scoped to the recipient")
	}
	window.AsOf = now.Add(25 * time.Hour)
	expired, err := db.ListAvailableSlots(ctx, f.User.ID, window)
	must(t, err)
	if len(expired) != 0 {
		t.Fatal("expired event still visible")
	}
}

func checkHandoff(t *testing.T, db Backend, owner store.Owner, successor Backend, u model.User, w model.Watch, slot model.AppointmentHistory) {
	t.Helper()
	ctx := t.Context()
	booking, err := db.ClaimBooking(ctx, u, w, slot, false)
	must(t, err)
	if booking.AttemptKey == "" {
		t.Fatal("missing booking attempt key")
	}
	if _, err := db.ClaimBooking(ctx, u, w, slot, false); err == nil {
		t.Fatal("duplicate booking")
	}
	must(t, owner.Release(ctx))
	if _, err := db.AcquireOwner(ctx); !errors.Is(err, store.ErrOwnerBusy) {
		t.Fatalf("rebound a handle that still has delayed operations: %v", err)
	}
	next, err := successor.AcquireOwner(ctx)
	must(t, err)
	if err := db.UpdateWatch(ctx, w); !errors.Is(err, store.ErrOwnerLost) {
		t.Fatalf("stale engine wrote a search: %v", err)
	}
	wrong := booking
	wrong.AttemptKey += "x"
	now := time.Now().UTC()
	if err := db.FinishBooking(ctx, wrong, w, "provider", now); err == nil {
		t.Fatal("accepted another attempt's confirmation")
	}
	must(t, db.FinishBooking(ctx, booking, w, "provider", now))
	must(t, db.FinishBooking(ctx, booking, w, "provider", now))
	if err := db.RejectBooking(ctx, booking, store.BookingSlotTaken); err == nil {
		t.Fatal("late rejection reversed a confirmation")
	}
	confirmed, err := successor.BookingBySlot(ctx, u.ID, slot.ID)
	must(t, err)
	if confirmed.Status != "confirmed" {
		t.Fatalf("late booking result: %q", confirmed.Status)
	}
	must(t, next.Release(ctx))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
