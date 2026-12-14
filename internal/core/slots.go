package core

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

var ErrSlotNotFound = errors.New("slot unavailable")

// Slot contains only fields intended for display or follow-up commands.
// A provider payload, booking token or tracking identifier is never returned.
type Slot struct {
	Rating                                   *model.DoctorRating `json:",omitempty"`
	ID, WatchID                              int64
	DateTime                                 time.Time
	CityID, ServiceID, DoctorID, FacilityID  int
	City, Service, Doctor, Facility, Address string
}

// DisplaySlot exposes only display fields and action identifiers.
func DisplaySlot(h model.AppointmentHistory) Slot {
	return Slot{
		Rating: h.Rating, ID: h.ID, WatchID: h.WatchID, DateTime: h.DateTime,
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
	s.h.Ratings.Enrich(ctx, user, items)
	for _, item := range items {
		page.Slots = append(page.Slots, DisplaySlot(item))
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
	history := History{Source: s.h.DB, UserID: user.ID, AsOf: time.Now()}
	item, err := history.Slot(ctx, id)
	if err != nil {
		return Slot{}, err
	}
	items := []model.AppointmentHistory{item}
	s.h.Ratings.Enrich(ctx, user, items)
	return DisplaySlot(items[0]), nil
}

// SlotQuery accepts an optional Warsaw calendar date (YYYY-MM-DD) and a
// cursor returned for the same query. Limit must be between 1 and 100.
type SlotQuery struct {
	Date, Cursor string
	Limit        int
	SkipRatings  bool // Address-only views do not need a public profile lookup.
}

// SlotList has an empty NextCursor at the end of the current inventory.
type SlotList struct {
	Slots      []Slot
	NextCursor string
}

// ListSlots pages through upcoming slots by time and ID. Removing an earlier
// slot does not shift the next page.
func (s *Session) ListSlots(ctx context.Context, query SlotQuery) (SlotList, error) {
	return s.listSlots(ctx, 0, query)
}

// ForDelivery shows the still-available slots of one original notification
// event. A foreign or unavailable event yields the same empty list.
func (s *Session) ForDelivery(ctx context.Context, eventID int64, query SlotQuery) (SlotList, error) {
	if eventID <= 0 {
		return SlotList{}, watches.ErrInvalid
	}
	return s.listSlots(ctx, eventID, query)
}

func (s *Session) listSlots(ctx context.Context, eventID int64, q SlotQuery) (SlotList, error) {
	ctx, user, done, err := s.begin(ctx)
	if err != nil {
		return SlotList{}, err
	}
	defer done()
	if !validPage(q.Limit, 0) || len(q.Cursor) > 64 {
		return SlotList{}, watches.ErrInvalid
	}
	window := store.SlotWindow{AsOf: time.Now(), EventID: eventID, Limit: q.Limit + 1}
	if q.Date != "" {
		window.From, err = time.ParseInLocation(time.DateOnly, q.Date, model.Location())
		if err != nil || window.From.Year() == 0 {
			return SlotList{}, watches.ErrInvalid
		}
		window.Until = window.From.AddDate(0, 0, 1)
	}
	if q.Cursor != "" {
		stamp, key, ok := strings.Cut(q.Cursor, "_")
		instant, stampErr := time.Parse(time.RFC3339Nano, stamp)
		id, idErr := strconv.ParseInt(key, 10, 64)
		if !ok || stampErr != nil || instant.Year() == 0 || idErr != nil || id <= 0 {
			return SlotList{}, watches.ErrInvalid
		}
		window.After = model.AvailableSlot{ID: id, DateTime: instant}
	}
	rows, err := s.h.DB.ListAvailableSlots(ctx, user.ID, window)
	if err != nil {
		return SlotList{}, err
	}
	var page SlotList
	if len(rows) > q.Limit {
		rows = rows[:q.Limit]
		last := rows[len(rows)-1]
		page.NextCursor = last.DateTime.UTC().Format(time.RFC3339Nano) + "_" + strconv.FormatInt(last.ID, 10)
	}
	if !q.SkipRatings {
		s.h.Ratings.Enrich(ctx, user, rows)
	}
	for _, row := range rows {
		page.Slots = append(page.Slots, DisplaySlot(row))
	}
	return page, nil
}

// Place returns map links for an owned, visible appointment without contacting external services.
func (s *Session) Place(ctx context.Context, id int64) (model.Place, error) {
	ctx, user, done, err := s.begin(ctx)
	if err != nil {
		return model.Place{}, err
	}
	defer done()
	history := History{Source: s.h.DB, UserID: user.ID, AsOf: time.Now()}
	item, err := history.Slot(ctx, id)
	if err != nil {
		return model.Place{}, err
	}
	return item.Place(nil), nil
}
