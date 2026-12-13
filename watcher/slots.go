package watcher

import (
	"context"
	"errors"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

var ErrSlotNotFound = errors.New("slot unavailable")

// Slot contains only fields intended for display or follow-up commands.
// A provider payload, booking token or tracking identifier is never returned.
type Slot struct {
	ID, WatchID                              int64
	DateTime                                 time.Time
	CityID, ServiceID, DoctorID, FacilityID  int
	City, Service, Doctor, Facility, Address string
}

func displaySlot(h model.AppointmentHistory) Slot {
	return Slot{
		ID: h.ID, WatchID: h.WatchID, DateTime: h.DateTime,
		CityID: h.CityID, City: h.CityName, ServiceID: h.ServiceID, Service: h.ServiceName,
		DoctorID: h.DoctorID, Doctor: h.DoctorName, FacilityID: h.FacilityID, Facility: h.FacilityName, Address: h.Address,
	}
}

type SlotPage struct {
	Slots []Slot
	Total int
	More  bool
}

func validPage(limit, offset int) bool {
	return limit > 0 && limit <= 100 && offset >= 0
}

// AvailableSlots deduplicates overlapping searches and returns upcoming slots
// in chronological order. Slots withdrawn during pagination are omitted.
func (s *Session) AvailableSlots(ctx context.Context, limit, offset int) (SlotPage, error) {
	ctx, user, done, err := s.begin(ctx)
	if err != nil {
		return SlotPage{}, err
	}
	defer done()
	if !validPage(limit, offset) {
		return SlotPage{}, watches.ErrInvalid
	}
	now := time.Now()
	index, err := s.h.DB.AvailableHistoryIndex(ctx, user.ID, now)
	if err != nil {
		return SlotPage{}, err
	}
	page := SlotPage{Total: len(index)}
	if offset >= page.Total {
		return page, nil
	}
	end := offset + min(limit, page.Total-offset)
	page.More = end < page.Total
	ids := make([]int64, 0, end-offset)
	for _, item := range index[offset:end] {
		ids = append(ids, item.ID)
	}
	items, err := s.h.DB.HistoryByIDs(ctx, user.ID, now, ids)
	if err != nil {
		return SlotPage{}, err
	}
	for _, item := range items {
		page.Slots = append(page.Slots, displaySlot(item))
	}
	return page, nil
}

// SlotDetails uses the same visibility predicate for stale, hidden and
// foreign slots so a client cannot distinguish them by probing IDs.
func (s *Session) SlotDetails(ctx context.Context, id int64) (Slot, error) {
	ctx, user, done, err := s.begin(ctx)
	if err != nil {
		return Slot{}, err
	}
	defer done()
	if id <= 0 {
		return Slot{}, ErrSlotNotFound
	}
	items, err := s.h.DB.HistoryByIDs(ctx, user.ID, time.Now(), []int64{id})
	if err != nil {
		return Slot{}, err
	}
	if len(items) != 1 {
		return Slot{}, ErrSlotNotFound
	}
	return displaySlot(items[0]), nil
}
