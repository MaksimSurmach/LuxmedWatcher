package store

import (
	"context"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/access"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// EngineBackend supplies all operations required by a running engine and its
// authenticated sessions. The host retains responsibility for closing the store.
type EngineBackend interface {
	Operations
	Membership
	Links
	Destinations
	Catalog
	watches.Store
	BrowserLoginMode(context.Context, int64) (model.CredentialRevisions, bool, bool, error)
	SelectBrowserLogin(int64, string, model.CredentialRevisions, bool) *access.ChromeChoice
	ChooseBrowserLogin(context.Context, model.User, *access.ChromeChoice) error
	ResolveIdentity(context.Context, string, string) (model.User, error)
	CancelActiveCredentialAttempt(int64)
	DeleteLuxMedAccount(context.Context, int64) error
	ForgetCredentials(context.Context, model.User) error
	RecentHistory(context.Context, int64, int, int) ([]model.AppointmentHistory, error)
	HideAppointmentHistory(context.Context, int64, int64) error
	SavePreferences(context.Context, int64, string, model.City, model.RatingChanges) error
	City(context.Context, int) (model.City, error)
}

// Membership activates existing pending identities. Redemption and consuming
// the invitation must commit in a single transaction.
type Membership interface {
	CreateInvite(context.Context, string, int64, int, *time.Time) error
	RedeemInviteForUser(context.Context, string, int64) (bool, error)
}

// RatingPreferences atomically patches only switches with non-nil values.
// It is optional for backends that only support combined preference saves.
type RatingPreferences interface {
	UpdateRatings(context.Context, int64, model.RatingChanges) (model.RatingSettings, error)
}
