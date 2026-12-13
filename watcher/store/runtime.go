// Package store defines the persistence contracts for one Watcher engine.
// Implementations keep transactions local to each operation. In particular,
// a claim commits before a portal call. A transaction never spans that call.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

var (
	ErrOwnerBusy = errors.New("another engine owns this database")
	ErrOwnerLost = errors.New("engine ownership lost")
)

// Owner is bound to the database handle that acquired it. Run maintains
// ownership until cancellation. Stop application work before Release. A
// released handle must remain fenced. Open a new handle for the next epoch.
type Owner interface {
	Run(context.Context) error
	Release(context.Context) error
}

type Runtime interface {
	AcquireOwner(context.Context) (Owner, error)
	RecoverOwner(ctx context.Context, expiredEpoch int64) error
	Ping(context.Context) error
	Close() error
}

// BookingRejection classifies an unambiguous refusal. An unknown outcome is
// recorded using FinishBooking with an empty provider ID, never as a refusal.
type BookingRejection int

const (
	BookingRetryable BookingRejection = iota
	BookingSlotTaken
	BookingRequiresPortal
)

// Bookings persists a reservation and its outcome. An attempt key belongs to
// exactly one claim and must survive concurrent cancellations and restarts.
type Bookings interface {
	ClaimBooking(context.Context, model.User, model.Watch, model.AppointmentHistory, bool) (model.Booking, error)
	RejectBooking(context.Context, model.Booking, BookingRejection) error
	FinishBooking(context.Context, model.Booking, model.Watch, string, time.Time) error
	BookingByFingerprint(context.Context, int64, string) (model.Booking, error)
	BookingBySlot(context.Context, int64, int64) (model.Booking, error)
	SetBookingReminders(context.Context, int64, int64, bool, time.Time) (model.Booking, error)
	UserBookings(context.Context, int64, time.Time) ([]model.Booking, error)
}

// Search applies a completed or partial inventory against the watch revision
// and credential mode that initiated it.
type Search interface {
	DueWatches(context.Context, int) ([]model.Watch, error)
	ReserveLuxMedSearch(context.Context, int64, time.Time, time.Duration) (bool, error)
	ReleaseLuxMedSearch(context.Context, int64, time.Time) error
	SaveSearchHistory(context.Context, model.User, SearchHistoryUpdate) ([]model.AppointmentHistory, error)
}

// Backend is the contract exercised by storetest. Consumers can depend on
// just one of these ports and do not need access to SQL or a driver.
type Backend interface {
	Runtime
	Search
	Bookings
}
