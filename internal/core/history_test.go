package core

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

type liveHistory map[int64]bool

func (live liveHistory) HistoryByIDs(_ context.Context, userID int64, asOf time.Time, ids []int64) ([]model.AppointmentHistory, error) {
	if userID != 42 || asOf.IsZero() {
		return nil, errors.New("missing patient or timestamp")
	}
	var rows []model.AppointmentHistory
	for _, id := range ids {
		if live[id] {
			rows = append(rows, model.AppointmentHistory{ID: id, Appointment: model.Appointment{RawPayload: "secret", BookingURL: "secret", BookingDetails: []byte("secret")}})
		}
	}
	return rows, nil
}

func TestHistoryRechecksAvailabilityAcrossWarsawDays(t *testing.T) {
	ctx := t.Context()
	at := time.Date(2030, 7, 5, 21, 30, 0, 0, time.UTC)
	var slots []model.AvailableSlot
	for i := range 5 {
		slots = append(slots, model.AvailableSlot{ID: int64(i + 1), DateTime: at.Add(time.Duration(i) * time.Hour)})
	}
	first, days, day := GroupHistory(slots, "first")
	if !slices.Equal(first, []int64{1}) || len(days) != 2 || days[1].Count != 4 || day != "2030-07-05" {
		t.Fatalf("first: %v %v %s", first, days, day)
	}
	ids, _, day := GroupHistory(slots, "2030-07-06")
	if !slices.Equal(ids, []int64{2, 3, 4, 5}) || day != "2030-07-06" {
		t.Fatalf("second: %v %s", ids, day)
	}
	live := liveHistory{2: true, 4: true, 5: true}
	h := History{Source: live, UserID: 42, AsOf: at}
	rows, next, err := h.VisiblePage(ctx, ids, 2, 0)
	if err != nil || len(rows) != 2 || rows[0].ID != 2 || rows[1].ID != 4 || next != 3 {
		t.Fatalf("page: %v %d %v", rows, next, err)
	}
	for _, item := range rows {
		if item.RawPayload != "" || item.BookingURL != "" || item.BookingDetails != nil {
			t.Fatal("history carried private provider fields")
		}
	}
	delete(live, 4)
	available, err := h.Bookable(ctx, rows)
	if err != nil || !available[2] || available[4] {
		t.Fatal("stale bookable action")
	}
	if _, err := h.Slot(ctx, 4); !errors.Is(err, ErrSlotNotFound) {
		t.Fatalf("hidden slot: %v", err)
	}
	rows, next, err = h.VisiblePage(ctx, ids, 2, next)
	if err != nil || len(rows) != 1 || rows[0].ID != 5 || next != 4 {
		t.Fatalf("next page: %v %d %v", rows, next, err)
	}
}
