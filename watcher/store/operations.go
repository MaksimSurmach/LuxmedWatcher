package store

import (
	"context"
	"errors"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/access"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

var ErrReconnectJournalUnreadable = errors.New("reconnect journal unreadable")
var ErrCredentialAttemptBusy = access.ErrCredentialAttemptBusy
var ErrCredentialsChanged = access.ErrCredentialsChanged

type CredentialAttempt = access.CredentialAttempt
type LuxMedAccessStatus string

const (
	LuxMedAccessUnchecked  LuxMedAccessStatus = "unchecked"
	LuxMedAccessConnected  LuxMedAccessStatus = "connected"
	LuxMedAccessPending    LuxMedAccessStatus = "verification_pending"
	LuxMedAccessRejected   LuxMedAccessStatus = "needs_login"
	LuxMedAccessPaused     LuxMedAccessStatus = "search_paused"
	LuxMedAccessNoSearches LuxMedAccessStatus = "no_saved_searches"
)

type LuxMedAccessSnapshot struct {
	ConfirmedUnix          *int64
	Status                 LuxMedAccessStatus
	EpisodeID              string
	SavedLogin             bool
	HasCredentials         bool
	CredentialRevision     int64
	CredentialSaveRevision int64
}

type LuxMedVerification struct {
	EpisodeID       string
	RequiresTerms   bool
	HasSavedWatches bool
}
type ReconnectDeliveryClaim struct {
	ID      string
	Attempt int
}
type Access interface {
	BeginLuxMedReconnectForMode(ctx context.Context, owner model.User) error
	ClaimLuxMedReconnectDeliveryForMode(ctx context.Context, owner model.User, now time.Time) (ReconnectDeliveryClaim, error)
	JournalReconnectRejection(
		ctx context.Context,
		userID int64,
		claim ReconnectDeliveryClaim,
		retryAt time.Time,
		forbiddenLimit int,
	) error
	JournalUnsentReconnectReservation(ctx context.Context, userID int64, claim ReconnectDeliveryClaim, retryAt time.Time) error
	LoginAccount(ctx context.Context, userID int64, browserConfigured bool) (model.LuxMedAccount, error)
	LuxMedReconnectEpisode(ctx context.Context, userID int64) (string, error)
	LuxMedReconnectVerification(ctx context.Context, userID int64) (LuxMedVerification, error)
	PrepareCredentialAttempt(
		ctx context.Context, key *access.Cryptor, owner model.User, creds access.Credentials, attempt *access.CredentialAttempt,
	) error
	ReplayReconnectRejection(ctx context.Context, userID int64) error
	ResolveLuxMedReconnectForMode(ctx context.Context, owner model.User, requeue bool) error
	ResumeLuxMedReconnectDelivery(ctx context.Context, userID int64, now time.Time) error
	SaveCredentialAttempt(ctx context.Context, attempt *access.CredentialAttempt) (string, error)
	SavePendingLuxMedAccount(ctx context.Context, account model.LuxMedAccount) error
	SaveVerifiedLuxMedAccount(ctx context.Context, account model.LuxMedAccount) error
	SetLuxMedAccessForMode(ctx context.Context, owner model.User, status LuxMedAccessStatus, requiresTerms bool) error
	StartCredentialAttempt(ctx context.Context, user model.User, id string) (*access.CredentialAttempt, error)
	UpdateLuxMedAccountAuth(ctx context.Context, account model.LuxMedAccount) error
	UserByID(ctx context.Context, id int64) (model.User, error)
	UserByProfileKey(ctx context.Context, key int64) (model.User, error)
}

type Inventory interface {
	ActiveBrowserWatchProfileKeys(ctx context.Context) ([]int64, error)
	AutoBookingHeld(ctx context.Context, watchID int64, now time.Time) (bool, error)
	BookableWatchSlot(ctx context.Context, watchID int64, slot model.Appointment, now time.Time) (model.AppointmentHistory, error)
	BookingNeedsPortal(ctx context.Context, userID int64, fingerprint string) (bool, error)
	HistoryByIDs(ctx context.Context, userID int64, asOf time.Time, ids []int64) ([]model.AppointmentHistory, error)
	MarkWatchCheckedForMode(ctx context.Context, owner model.User, watch model.Watch, success bool, errText string) error
	PurgeHistory(ctx context.Context, before time.Time) error
	PurgeUnavailableSlots(ctx context.Context, now, renotifyBefore time.Time) error
	ReconnectWatchUsers(ctx context.Context, browserIDs []int64) ([]model.User, error)
	Watch(ctx context.Context, id int64) (model.Watch, error)
	WatchesByUser(ctx context.Context, userID int64) ([]model.Watch, error)
	WithdrawSlot(ctx context.Context, user model.User, watch model.Watch, slot model.AppointmentHistory, searchedAt time.Time) error
}

type Notifications interface {
	MarkLuxMedReconnectNotified(ctx context.Context, userID int64) error
	MarkNotifications(ctx context.Context, histories []model.AppointmentHistory, messageID int, status model.NotificationStatus, errText string) error
	PurgeBookingMessages(ctx context.Context, now time.Time) error
	PurgeOutbox(ctx context.Context, now time.Time) error
	ResolveSlotEvents(ctx context.Context, watch model.Watch, confirmed bool) error
}

// Operations supplies the independent ports used by the scheduler.
type Operations interface {
	Backend
	Access
	Inventory
	Notifications
	delivery.Queue
}
