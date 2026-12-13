package miniapp

import (
	"context"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/procedures"
	"github.com/maksimsurmach/luxmed-watcher/watcher/access"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// The private control API and Mini App share a workspace and catalog. Only
// the interactive Mini App needs slot, reminder and sign-in operations.
type workspace interface {
	UserByTelegramID(context.Context, int64) (model.User, error)
	WatchesWithReconnectState(context.Context, int64) ([]model.Watch, store.LuxMedAccessSnapshot, error)
	AvailableHistoryCount(ctx context.Context, userID int64, asOf time.Time) (int, error)
	UserBookings(ctx context.Context, userID int64, asOf time.Time) ([]model.Booking, error)
	SavePreferences(ctx context.Context, userID int64, locale string, city model.City, ratings model.RatingChanges) error
}

type catalog interface {
	procedures.Catalog
	City(context.Context, int) (model.City, error)
	Cities(ctx context.Context, limit int) ([]model.City, error)
	ReplaceCityCatalog(context.Context, []model.City) error
	UpsertProcedures(context.Context, model.City, []model.Procedure) error
	Procedure(ctx context.Context, cityID, serviceID int) (model.Procedure, error)
	SavedWatchServiceName(ctx context.Context, userID int64, cityID, serviceID int) (string, error)
}

// ControlStore supports the restricted search configuration routes. The
// watches service enforces limited access to search mutations.
type ControlStore interface {
	workspace
	catalog
	watches.Store
}

type dashboardActions interface {
	WatchesByUser(context.Context, int64) ([]model.Watch, error)
	AvailableHistoryIndex(ctx context.Context, userID int64, asOf time.Time) ([]model.AvailableSlot, error)
	HistoryByIDs(ctx context.Context, userID int64, asOf time.Time, ids []int64) ([]model.AppointmentHistory, error)
	SetBookingReminders(ctx context.Context, userID, id int64, enabled bool, now time.Time) (model.Booking, error)
	SelectBrowserLogin(userID int64, id string, revisions model.CredentialRevisions, switchMode bool) *access.ChromeChoice
	ChooseBrowserLogin(context.Context, model.User, *access.ChromeChoice) error
	ForgetCredentials(context.Context, model.User) error
	BrowserLoginMode(ctx context.Context, userID int64) (revisions model.CredentialRevisions, saved, stored bool, err error)
}

// DashboardStore supplies the full interactive Mini App.
type DashboardStore interface {
	ControlStore
	dashboardActions
}
