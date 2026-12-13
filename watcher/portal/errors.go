package portal

import (
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Clients may wrap these errors with context. Never include credentials,
// patient data, URLs containing queries or raw provider replies.
var (
	ErrNoAccount      = errors.New("LuxMed account is not connected")
	ErrUnsupported    = errors.New("portal capability unavailable")
	ErrAuthentication = errors.New("luxmed authentication required or rejected")
	// ErrCredentialsRejected specifically indicates invalid saved credentials.
	ErrCredentialsRejected = fmt.Errorf("luxmed login rejected: %w", ErrAuthentication)
	ErrUnavailable         = errors.New("luxmed temporarily unavailable")
	ErrBrowserBusy         = errors.New("luxmed browser is busy")
	ErrResponse            = errors.New("unexpected luxmed response")

	// ErrPartialResults means returned appointments were verified but some
	// requested days were not. Return only fully verified CompleteDays.
	ErrPartialResults = errors.New("luxmed search has incomplete coverage")

	// ErrSlotTaken and ErrBookingInPortal signal definitive refusals.
	// ErrPortalOnlySlot also excludes that slot from future automated attempts.
	ErrSlotTaken       = errors.New("luxmed slot is no longer available")
	ErrBookingInPortal = errors.New("luxmed requires the patient portal")
	ErrPortalOnlySlot  = fmt.Errorf("luxmed slot requires a portal-only step: %w", ErrBookingInPortal)
	// ErrBookingNotSent permits retry only when the adapter knows that a
	// confirmation could not have reached the provider.
	ErrBookingNotSent = errors.New("booking confirmation was not sent")
	ErrBookingUnknown = errors.New("luxmed booking outcome is unknown")
)

// HTTPError carries only the provider status and requested retry delay.
// 429 and server failures also match ErrUnavailable.
type HTTPError struct {
	StatusCode int
	RetryAfter time.Duration
}

func (e *HTTPError) Error() string { return fmt.Sprintf("portal HTTP %d", e.StatusCode) }

func (e *HTTPError) Is(target error) bool {
	return target == ErrUnavailable && (e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= http.StatusInternalServerError)
}

// RetryAfter returns the longest requested delay in a wrapped or joined error.
func RetryAfter(err error) time.Duration {
	switch value := err.(type) {
	case *HTTPError:
		return max(0, value.RetryAfter)
	case interface{ Unwrap() []error }:
		var delay time.Duration
		for _, cause := range value.Unwrap() {
			delay = max(delay, RetryAfter(cause))
		}
		return delay
	default:
		if cause := errors.Unwrap(err); cause != nil {
			return RetryAfter(cause)
		}
		return 0
	}
}
