package store

import (
	"context"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

// Catalog serves shared provider metadata and user-scoped dashboard queries.
// User-specific recommendations must never be copied into a shared catalog.
type Catalog interface {
	UpsertCities(context.Context, []model.City) error
	UpsertFacilities(context.Context, model.City, int, []model.Facility) error
	SaveFavoriteFacility(ctx context.Context, userID int64, cityID, serviceID int, facility model.Facility) error
	FavoriteFacilitiesPage(ctx context.Context, userID int64, cityID, serviceID, limit, offset int) ([]model.Facility, error)
	AvailableHistoryIndex(ctx context.Context, userID int64, asOf time.Time) ([]model.AvailableSlot, error)
	WatchesWithReconnectState(context.Context, int64) ([]model.Watch, LuxMedAccessSnapshot, error)
}
