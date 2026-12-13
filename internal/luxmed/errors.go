package luxmed

import (
	"fmt"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
)

var (
	ErrAuthentication      = portal.ErrAuthentication
	ErrCredentialsRejected = portal.ErrCredentialsRejected
	ErrUnavailable         = portal.ErrUnavailable
	ErrBrowserBusy         = portal.ErrBrowserBusy
	ErrResponse            = portal.ErrResponse
	ErrPartialResults      = portal.ErrPartialResults
	ErrSlotTaken           = portal.ErrSlotTaken
	ErrBookingInPortal     = portal.ErrBookingInPortal
	ErrBookingUnknown      = portal.ErrBookingUnknown
	ErrPortalOnlySlot      = portal.ErrPortalOnlySlot
	ErrBookingNotSent      = portal.ErrBookingNotSent
)

type HTTPError = portal.HTTPError

func RetryAfter(err error) time.Duration { return portal.RetryAfter(err) }

// Login redirects and browser forwarding evidence belong only to this client.
type responseError struct {
	*HTTPError
	path           string
	login          bool
	bookingNotSent bool
}

func (e *responseError) Error() string {
	return fmt.Sprintf("luxmed %s: HTTP %d", e.path, e.StatusCode)
}
func (e *responseError) Unwrap() error { return e.HTTPError }
