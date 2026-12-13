package store

import (
	"context"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

// Catalog serves shared provider metadata and user-scoped dashboard queries.
// User-specific recommendations must never be copied into a shared catalog.
type Catalog interface {
	SlotReader
	UpsertCities(context.Context, []model.City) error
	UpsertFacilities(context.Context, model.City, int, []model.Facility) error
	SaveFavoriteFacility(ctx context.Context, userID int64, cityID, serviceID int, facility model.Facility) error
	FavoriteFacilitiesPage(ctx context.Context, userID int64, cityID, serviceID, limit, offset int) ([]model.Facility, error)
	AvailableHistoryIndex(ctx context.Context, userID int64, asOf time.Time) ([]model.AvailableSlot, error)
	WatchesWithReconnectState(context.Context, int64) ([]model.Watch, LuxMedAccessSnapshot, error)
}

// SlotWindow restricts a chronological read to [From, Until) and strictly
// after the (DateTime, ID) cursor. Zero values omit those filters. A nonzero
// EventID intersects the owner's current inventory with the original batch.
type SlotWindow struct {
	AsOf, From, Until time.Time
	After             model.AvailableSlot
	EventID           int64
	Limit             int
}

// SlotReader returns at most Limit available, deduplicated rows in
// (DateTime, ID) order. Unknown or foreign events return no rows.
type SlotReader interface {
	ListAvailableSlots(ctx context.Context, userID int64, window SlotWindow) ([]model.AppointmentHistory, error)
}
