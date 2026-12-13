// Package portal defines the patient portal capabilities used by Watcher.
package portal

import (
	"context"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/access"
	domain "github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

type Credentials = access.Credentials

type SearchResult struct {
	// CompleteDays are Warsaw midnights whose entire inventory was verified, even on a partial search.
	CompleteDays []time.Time
	Appointments []domain.Appointment
	// Checked records a validated date window or verified slots in a partial response.
	// A subsequent ErrAuthentication still invalidates the session.
	Checked bool
	// Authenticated records a successful password authentication during the search.
	Authenticated bool
}

type Client interface {
	Authenticate(ctx context.Context, creds Credentials) error
	CheckTermsAccess(ctx context.Context, watch domain.Watch) error
	SearchAppointments(ctx context.Context, watch domain.Watch) (SearchResult, error)
	GetCities(ctx context.Context) ([]domain.City, error)
	GetServices(ctx context.Context) ([]domain.Service, error)
	GetRecentProcedures(ctx context.Context) ([]domain.Procedure, error)
	GetPopularProcedures(ctx context.Context) ([]domain.Procedure, error)
	GetDoctorsAndFacilities(ctx context.Context, cityID int, serviceID int) (domain.DoctorsAndFacilities, error)
}

// Booker is an optional capability. Return a nonempty provider ID and nil
// on confirmation. For a definitive refusal return ErrSlotTaken or
// ErrBookingInPortal. Wrap ErrBookingNotSent only for proven pre-send failures.
// Any other failure, an empty success ID, or conflicting evidence will hold
// the attempt as unknown and prevent automatic resubmission.
type Booker interface {
	BookAppointment(context.Context, domain.Appointment) (string, error)
}
type Factory func(rawPayloads bool) Client
