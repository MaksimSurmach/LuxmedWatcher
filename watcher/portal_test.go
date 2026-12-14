package watcher_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// Only public imports are needed to implement a portal with partial results
// and distinguish uncertain confirmations from requests that were never sent.
type externalPortal struct {
	fakePortal
	covered    time.Time
	failure    error
	receipt    string
	lastSearch model.Watch
}

func (p *externalPortal) SearchAppointments(_ context.Context, w model.Watch) (portal.SearchResult, error) {
	p.lastSearch = w
	return portal.SearchResult{
		Checked: true, CompleteDays: []time.Time{p.covered}, Appointments: []model.Appointment{p.slot},
	}, fmt.Errorf("incomplete search: %w", portal.ErrPartialResults)
}

func (p *externalPortal) BookAppointment(context.Context, model.Appointment) (string, error) {
	p.bookings.Add(1)
	return p.receipt, p.failure
}

func TestExternalPortalCoverageAndBooking(t *testing.T) {
	for _, tc := range []struct {
		name      string
		receipt   string
		failure   error
		safeRetry bool
	}{
		{"timeout", "", context.DeadlineExceeded, false},
		{"explicit uncertainty", "", fmt.Errorf("interrupted: %w", portal.ErrBookingUnknown), false},
		{"conflicting result", "receipt", portal.ErrSlotTaken, false},
		{"conflicting classification", "", errors.Join(portal.ErrBookingUnknown, portal.ErrBookingNotSent), false},
		{"pre-send cancellation", "", errors.Join(portal.ErrBookingNotSent, context.Canceled), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "provider.sqlite"))
			must(err)
			defer db.Close()
			_, err = db.ProvisionIdentity(ctx, "site", "owner", 901, "en")
			must(err)
			today, _ := model.SearchDateBounds(time.Now())
			p := &externalPortal{covered: today.AddDate(0, 0, 1), receipt: tc.receipt, failure: tc.failure}
			p.slot = model.Appointment{DateTime: p.covered.Add(10 * time.Hour), Fingerprint: "new", DoctorID: 5, FacilityID: 7, BookingDetails: []byte("{}")}
			e, err := watcher.Open(ctx, db, watcher.Config{MasterKey: make([]byte, 32), MinimumInterval: time.Minute, Factory: func(bool) portal.Client { return p }})
			must(err)
			defer e.Close()
			s, err := e.Session(ctx, "site", "owner")
			must(err)
			must(s.SignIn(ctx, portal.Credentials{Login: "synthetic", Password: "fixture"}))
			id, err := s.CreateWatch(ctx, model.Watch{CityID: 1, ServiceID: 2, NextDays: 4, CheckIntervalSeconds: 300})
			must(err)
			_, _, err = db.UpsertAppointmentHistory(ctx, id, model.Appointment{DateTime: p.covered.Add(time.Hour), Fingerprint: "withdrawn"})
			must(err)
			held, _, err := db.UpsertAppointmentHistory(ctx, id, model.Appointment{DateTime: p.covered.AddDate(0, 0, 1), Fingerprint: "unverified"})
			must(err)
			n, err := s.CheckNow(ctx, id)
			if n != 1 || !errors.Is(err, portal.ErrPartialResults) {
				t.Fatalf("partial check: %d %v", n, err)
			}
			if _, err := s.CheckNow(ctx, id); !errors.Is(err, watcher.ErrRateLimited) {
				t.Fatalf("rate limit: %v", err)
			}
			page, err := s.AvailableSlots(ctx, 10, 0)
			must(err)
			if len(page.Slots) != 2 || !page.Slots[0].DateTime.Equal(p.slot.DateTime) || page.Slots[1].ID != held.ID {
				t.Fatalf("partial coverage expired the wrong day: %+v", page)
			}
			slot := page.Slots[0].ID
			visit, err := s.BookSlot(ctx, slot)
			q := p.lastSearch
			if !watches.ValidFilters(q, time.Minute, today) || q.DoctorMode != model.DoctorModeExact ||
				q.FacilityMode != model.FacilityModeSelected || q.DateFrom == nil || !q.DateFrom.Equal(*q.DateTo) {
				t.Fatal("manual recheck did not select one day, doctor and facility consistently")
			}
			if tc.safeRetry {
				if !errors.Is(err, portal.ErrBookingNotSent) {
					t.Fatalf("expected a safe rejection: %v", err)
				}
				p.receipt, p.failure = "confirmed", nil
			} else if err != nil || visit.Status != "unknown" {
				t.Fatalf("ambiguous response: %+v %v", visit, err)
			}
			visit, err = s.BookSlot(ctx, slot)
			must(err)
			if tc.safeRetry {
				if visit.Status != "confirmed" || p.bookings.Load() != 2 {
					t.Fatal("proven pre-send failure blocked retry")
				}
			} else if visit.Status != "unknown" || p.bookings.Load() != 1 {
				t.Fatal("resubmitted an ambiguous booking")
			}
		})
	}
}

func TestExternalPortalRetryAdvice(t *testing.T) {
	wrapped := fmt.Errorf("upstream: %w", &portal.HTTPError{StatusCode: http.StatusTooManyRequests, RetryAfter: time.Minute})
	err := errors.Join(&portal.HTTPError{StatusCode: http.StatusBadGateway, RetryAfter: time.Second}, wrapped)
	if !errors.Is(err, portal.ErrUnavailable) || portal.RetryAfter(err) != time.Minute {
		t.Fatalf("lost retry advice: %v", err)
	}
	if !errors.Is(portal.ErrCredentialsRejected, portal.ErrAuthentication) || !errors.Is(portal.ErrPortalOnlySlot, portal.ErrBookingInPortal) {
		t.Fatal("missing error classification")
	}
}
