package bot

import (
	"context"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/procedures"
	"github.com/maksimsurmach/luxmed-watcher/watcher/access"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// Store is the set of repository operations used by Telegram handlers.
// The engine owns portal I/O, credential encryption and background processing.
type Store interface {
	identityStore
	credentialStore
	preferenceStore
	catalogStore
	watches.Store
	WatchesByUser(context.Context, int64) ([]model.Watch, error)
	historyStore
}

type identityStore interface {
	UpsertTelegramUser(context.Context, model.User) (model.User, error)
	UserByTelegramID(context.Context, int64) (model.User, error)
	UserByID(context.Context, int64) (model.User, error)
	SetUserActive(context.Context, int64, model.UserRole) error
	CreateInvite(ctx context.Context, code string, createdBy int64, maxUses int, expiresAt *time.Time) error
	RedeemInviteForUser(ctx context.Context, code string, userID int64) (bool, error)
}

type credentialStore interface {
	StartCredentialAttempt(context.Context, model.User, string) (*access.CredentialAttempt, error)
	CancelActiveCredentialAttempt(userID int64)
	SelectBrowserLogin(userID int64, attemptID string, revisions model.CredentialRevisions, switchMode bool) *access.ChromeChoice
	ChooseBrowserLogin(context.Context, model.User, *access.ChromeChoice) error
	BrowserLoginMode(ctx context.Context, userID int64) (revisions model.CredentialRevisions, saved, stored bool, err error)
	ForgetCredentials(context.Context, model.User) error
	DeleteLuxMedAccount(context.Context, int64) error
	LuxMedReconnectRequired(context.Context, int64) (bool, error)
}

type preferenceStore interface {
	SetUserLocale(context.Context, int64, string) error
	SetUserPreferredCity(context.Context, int64, model.City) error
	UpdateRatings(context.Context, int64, model.RatingChanges) (model.RatingSettings, error)
	FavoriteFacilities(ctx context.Context, userID int64, cityID, procedureID, limit int) ([]model.Facility, error)
	FavoriteFacilitiesPage(ctx context.Context, userID int64, cityID, procedureID, limit, offset int) ([]model.Facility, error)
	SaveFavoriteFacility(ctx context.Context, userID int64, cityID, procedureID int, facility model.Facility) error
}

type catalogStore interface {
	procedures.Catalog
	UpsertCities(context.Context, []model.City) error
	City(context.Context, int) (model.City, error)
	Cities(context.Context, int) ([]model.City, error)
	CitiesPage(ctx context.Context, limit, offset int) ([]model.City, error)
	SearchCities(context.Context, string, int) ([]model.City, error)
	UpsertProcedures(context.Context, model.City, []model.Procedure) error
	Procedure(ctx context.Context, cityID, procedureID int) (model.Procedure, error)
	ProcedureLetters(context.Context, int) ([]string, error)
	ProceduresByLetter(ctx context.Context, cityID int, letter string, limit, offset int) ([]model.Procedure, error)
	UpsertFacilities(context.Context, model.City, int, []model.Facility) error
	Facilities(ctx context.Context, cityID, procedureID, limit int) ([]model.Facility, error)
	FacilitiesPage(ctx context.Context, cityID, procedureID, limit, offset int) ([]model.Facility, error)
}

type historyStore interface {
	WatchHistory(ctx context.Context, userID, watchID int64, limit, offset int) ([]model.AppointmentHistory, error)
	HistoryByIDs(ctx context.Context, userID int64, asOf time.Time, ids []int64) ([]model.AppointmentHistory, error)
	HideAppointmentHistory(ctx context.Context, userID, historyID int64) error
	CountHistoryForWatch(ctx context.Context, watchID int64) (int, error)
	AvailableNotificationOptions(ctx context.Context, userID, watchID, messageID int64, now time.Time, limit int, cursor model.NotificationOptionsCursor) ([]model.AppointmentHistory, error)
	SetBookingReminders(ctx context.Context, userID, bookingID int64, enabled bool, now time.Time) (model.Booking, error)
}
