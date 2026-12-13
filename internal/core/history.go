package core

import (
	"context"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// HistorySource checks current visibility, including ownership, even for
// IDs obtained from a previous page or an old notification.
type HistorySource interface {
	HistoryByIDs(ctx context.Context, userID int64, asOf time.Time, ids []int64) ([]model.AppointmentHistory, error)
}

type History struct {
	Source HistorySource
	UserID int64
	AsOf   time.Time
}

type HistoryDay struct {
	Date  string
	Count int
}

// GroupHistory returns an ordered, immutable selection for follow-up pages.
// An empty day means all slots. A missing day falls back to the earliest.
func GroupHistory(index []model.AvailableSlot, day string) ([]int64, []HistoryDay, string) {
	var days []HistoryDay
	ids := make([]int64, 0, len(index))
	start, end := 0, 0
	for _, slot := range index {
		date := slot.DateTime.In(model.Location()).Format(time.DateOnly)
		if len(days) == 0 || days[len(days)-1].Date != date {
			days = append(days, HistoryDay{Date: date})
			if day == date {
				start = len(ids)
			}
		}
		days[len(days)-1].Count++
		ids = append(ids, slot.ID)
		if day == date {
			end = len(ids)
		}
	}
	if day == "" || len(days) == 0 {
		return ids, days, ""
	}
	if end == 0 {
		return ids[:days[0].Count], days, days[0].Date
	}
	return ids[start:end], days, day
}

// VisiblePage fills a page from the original order but rechecks each batch.
// The next offset advances by examined IDs, including vanished slots.
func (h History) VisiblePage(ctx context.Context, ids []int64, limit, offset int) ([]model.AppointmentHistory, int, error) {
	if !validPage(limit, offset) {
		return nil, offset, watches.ErrInvalid
	}
	visible := make([]model.AppointmentHistory, 0, limit)
	for len(visible) < limit && offset < len(ids) {
		end := offset + min(limit-len(visible), len(ids)-offset)
		items, err := h.Source.HistoryByIDs(ctx, h.UserID, h.AsOf, ids[offset:end])
		if err != nil {
			return nil, offset, err
		}
		redactHistory(items)
		visible = append(visible, items...)
		offset = end
	}
	return visible, offset, nil
}

// Slot returns the original watch row even if it is deduplicated in the
// chronological list. It never grants access based on a guessed ID.
func (h History) Slot(ctx context.Context, id int64) (model.AppointmentHistory, error) {
	if id <= 0 {
		return model.AppointmentHistory{}, ErrSlotNotFound
	}
	rows, _, err := h.VisiblePage(ctx, []int64{id}, 1, 0)
	if err != nil {
		return model.AppointmentHistory{}, err
	}
	if len(rows) != 1 {
		return model.AppointmentHistory{}, ErrSlotNotFound
	}
	return rows[0], nil
}

// Bookable intersects a historical page with the current patient's live slots.
func (h History) Bookable(ctx context.Context, items []model.AppointmentHistory) (map[int64]bool, error) {
	ids := make([]int64, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	current, err := h.Source.HistoryByIDs(ctx, h.UserID, h.AsOf, ids)
	if err != nil {
		return nil, err
	}
	result := make(map[int64]bool, len(current))
	for _, item := range current {
		result[item.ID] = true
	}
	return result, nil
}

func redactHistory(items []model.AppointmentHistory) {
	for i := range items {
		items[i].Rating = nil
		items[i].BookingDetails = nil
		items[i].RawPayload = ""
		items[i].BookingURL = ""
		items[i].ExternalID = ""
		items[i].Fingerprint = ""
		items[i].LegacyFingerprint = ""
	}
}
