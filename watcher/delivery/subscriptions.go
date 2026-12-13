package delivery

import "errors"

const (
	BookingConfirmed = "confirmed"
	BookingWatchKept = "confirmed_watch_kept"
	BookingUnknown   = "unknown"
	ReminderDay      = "day"
	ReminderTwoHours = "two_hours"
)

// EventKinds lists all subscribable events. New destinations receive each kind
// by default, subject to the sender's eligibility and verification checks.
func EventKinds() []string {
	return []string{SlotsFound, BookingConfirmed, BookingWatchKept, BookingUnknown, ReminderDay, ReminderTwoHours, ReconnectRequired}
}

var (
	ErrInvalidKind        = errors.New("unknown event kind")
	ErrInvalidDestination = errors.New("invalid or reserved destination")
)

// Subscription is a session-safe view. The host keeps private addressing data
// and verifies ownership before registering a destination.
type Subscription struct {
	ID int64
	Route
	Enabled map[string]bool
}
