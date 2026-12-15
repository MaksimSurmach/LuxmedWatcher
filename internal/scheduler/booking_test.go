package scheduler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
)

type bookingTestClient struct {
	fakeLuxMed
	book func(domain.Appointment) (string, error)
}

func (c *bookingTestClient) BookAppointment(_ context.Context, slot domain.Appointment) (string, error) {
	return c.book(slot)
}

func TestAutoBooksFirstSlotThatCanBeConfirmed(t *testing.T) {
	runner, db, watch := testRunner(t, nil)
	ctx := t.Context()
	if _, err := db.UpdateRatings(ctx, watch.UserID, domain.RatingChanges{Enabled: new(true)}); err != nil {
		t.Fatal(err)
	}
	var observed int
	runner.ObserveDoctors = func(items []domain.Appointment) { observed = len(items) }
	watch.NextDays = 14
	if err := db.UpdateWatch(ctx, watch); err != nil {
		t.Fatal(err)
	}
	if err := db.SetWatchAutoBook(ctx, watch.UserID, watch.ID, watch.ConfigVersion+1, true); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	early := domain.Appointment{Fingerprint: "early", BookingDetails: []byte("{}"), DateTime: now.Add(28 * time.Hour)}
	middle := domain.Appointment{Fingerprint: "middle", BookingDetails: []byte("{}"), DateTime: now.Add(29 * time.Hour)}
	late := domain.Appointment{Fingerprint: "late", BookingDetails: []byte("{}"), DateTime: now.Add(30 * time.Hour)}
	var tried []string
	runner.newClient = func(bool) luxmed.Client {
		return &bookingTestClient{
			fakeLuxMed: fakeLuxMed{search: func(context.Context) ([]domain.Appointment, error) {
				return []domain.Appointment{late, middle, early}, nil
			}},
			book: func(slot domain.Appointment) (string, error) {
				tried = append(tried, slot.Fingerprint)
				if slot.Fingerprint == "early" {
					return "", luxmed.ErrSlotTaken
				}
				return "provider-confirmed", nil
			},
		}
	}
	if err := runner.CheckWatch(ctx, watch); err != nil {
		t.Fatal(err)
	}
	if observed != 3 {
		t.Fatalf("auto-booking observed %d of 3 slots", observed)
	}
	if !slices.Equal(tried, []string{"early", "middle"}) {
		t.Fatalf("booking order = %v", tried)
	}
	watch, err := db.Watch(ctx, watch.ID)
	if err != nil || watch.Status != domain.WatchStatusPaused || watch.AutoBook {
		t.Fatalf("watch after booking = %+v, %v", watch, err)
	}
}

func TestManualBookingIsIdempotentAndKeepsWatchRunning(t *testing.T) {
	runner, db, watch := testRunner(t, nil)
	ctx := t.Context()
	app := domain.Appointment{Fingerprint: "manual", BookingDetails: []byte("{}"), DateTime: time.Now().Add(26 * time.Hour)}
	slot, _, err := db.UpsertAppointmentHistory(ctx, watch.ID, app)
	if err != nil {
		t.Fatal(err)
	}
	user, err := db.UserByID(ctx, watch.UserID)
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	runner.newClient = func(bool) luxmed.Client {
		return &bookingTestClient{
			fakeLuxMed: fakeLuxMed{search: func(context.Context) ([]domain.Appointment, error) {
				return []domain.Appointment{app}, nil
			}},
			book: func(domain.Appointment) (string, error) {
				calls++
				return "provider-confirmed", nil
			},
		}
	}
	for attempt := range 2 {
		visit, existing, err := runner.BookSlot(ctx, user, slot.ID)
		if err != nil || visit.Status != "confirmed" || visit.Reminders || visit.Automatic || existing != (attempt == 1) {
			t.Fatalf("manual visit = %+v, %v", visit, err)
		}
	}
	watch, err = db.Watch(ctx, watch.ID)
	if err != nil || watch.Status != domain.WatchStatusActive || calls != 1 {
		t.Fatalf("watch status %s, booking calls %d, err %v", watch.Status, calls, err)
	}
}

func TestManualBookingHonorsRetryAfterAndWithdrawsMissingSlot(t *testing.T) {
	for _, tc := range []struct {
		name      string
		throttled bool
	}{{"missing", false}, {"throttled", true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			runner, db, watch := testRunner(t, nil)
			slot, _, err := db.UpsertAppointmentHistory(ctx, watch.ID, domain.Appointment{
				Fingerprint: "found", DateTime: time.Now().Add(26 * time.Hour),
			})
			if err != nil {
				t.Fatal(err)
			}
			user, err := db.UserByID(ctx, watch.UserID)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			runner.newClient = func(bool) luxmed.Client {
				return &fakeLuxMed{search: func(context.Context) ([]domain.Appointment, error) {
					calls++
					if tc.throttled {
						return nil, &luxmed.HTTPError{StatusCode: http.StatusTooManyRequests, RetryAfter: time.Hour}
					}
					return nil, nil
				}}
			}
			for range 2 {
				_, _, err := runner.BookSlot(ctx, user, slot.ID)
				if tc.throttled && !errors.Is(err, luxmed.ErrUnavailable) || !tc.throttled && !errors.Is(err, luxmed.ErrSlotTaken) {
					t.Fatalf("unexpected booking error: %v", err)
				}
			}
			if calls != 1 {
				t.Fatalf("second click made another upstream search, calls = %d", calls)
			}
		})
	}
}

func TestAutoBookingBoundsAttemptsAndSkipsRejectedSlots(t *testing.T) {
	runner, db, watch := testRunner(t, nil)
	ctx := t.Context()
	watch.NextDays = 14
	if err := db.UpdateWatch(ctx, watch); err != nil {
		t.Fatal(err)
	}
	if err := db.SetWatchAutoBook(ctx, watch.UserID, watch.ID, watch.ConfigVersion+1, true); err != nil {
		t.Fatal(err)
	}
	var slots []domain.Appointment
	for i := range 4 {
		slots = append(slots, domain.Appointment{
			Fingerprint: fmt.Sprint(i), BookingDetails: []byte("{}"), DateTime: time.Now().Add(time.Duration(30+i) * time.Hour),
		})
	}
	var tried []string
	runner.newClient = func(bool) luxmed.Client {
		return &bookingTestClient{
			fakeLuxMed: fakeLuxMed{search: func(context.Context) ([]domain.Appointment, error) { return slots, nil }},
			book: func(slot domain.Appointment) (string, error) {
				tried = append(tried, slot.Fingerprint)
				switch slot.Fingerprint {
				case "0":
					return "", luxmed.ErrPortalOnlySlot
				case "1", "2":
					return "", luxmed.ErrSlotTaken
				}
				return "provider-confirmed", nil
			},
		}
	}
	if err := runner.CheckWatch(ctx, watch); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tried, []string{"0", "1", "2"}) {
		t.Fatalf("first pass tried %v", tried)
	}
	if err := runner.CheckWatch(ctx, watch); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tried, []string{"0", "1", "2", "3"}) {
		t.Fatalf("second pass retried excluded slots: %v", tried)
	}
}

func TestAutoBookingDoesNotReleaseHeldBatchOnPartialSearch(t *testing.T) {
	runner, db, watch := testRunner(t, nil)
	ctx := t.Context()
	if err := db.SetWatchAutoBook(ctx, watch.UserID, watch.ID, watch.ConfigVersion, true); err != nil {
		t.Fatal(err)
	}
	slot := domain.Appointment{Fingerprint: "partial", BookingDetails: []byte("{}"), DateTime: time.Now().Add(28 * time.Hour)}
	var partial = true
	runner.newClient = func(bool) luxmed.Client {
		return &bookingTestClient{
			fakeLuxMed: fakeLuxMed{search: func(context.Context) ([]domain.Appointment, error) {
				if partial {
					return []domain.Appointment{slot}, luxmed.ErrPartialResults
				}
				slot.BookingDetails = nil
				return []domain.Appointment{slot}, nil
			}},
			book: func(domain.Appointment) (string, error) {
				t.Error("attempted to reserve a slot before checking all days")
				return "unexpected", nil
			},
		}
	}
	if err := runner.CheckWatch(ctx, watch); !errors.Is(err, luxmed.ErrPartialResults) {
		t.Fatalf("partial search: %v", err)
	}
	if _, items := claimSlots(t, db, time.Now(), delivery.Accepted); len(items) > 0 {
		t.Fatal("released incomplete batch")
	}
	partial = false
	if err := runner.CheckWatch(ctx, watch); err != nil {
		t.Fatal(err)
	}
	if _, items := claimSlots(t, db, time.Now(), delivery.Accepted); len(items) != 1 {
		t.Fatal("lost batch after complete search")
	}
}

func TestHiddenDuringManualRecheckNeverReachesBooking(t *testing.T) {
	runner, db, watch := testRunner(t, nil)
	ctx := t.Context()
	app := domain.Appointment{Fingerprint: "slot", BookingDetails: []byte("{}"), DateTime: time.Now().Add(24 * time.Hour)}
	slot, _, err := db.UpsertAppointmentHistory(ctx, watch.ID, app)
	if err != nil {
		t.Fatal(err)
	}
	user, err := db.UserByID(ctx, watch.UserID)
	if err != nil {
		t.Fatal(err)
	}
	hidden := false
	runner.newClient = func(bool) luxmed.Client {
		return &bookingTestClient{
			fakeLuxMed: fakeLuxMed{search: func(ctx context.Context) ([]domain.Appointment, error) {
				if err := db.HideAppointmentHistory(ctx, user.ID, slot.ID); err != nil {
					t.Fatal(err)
				}
				hidden = true
				return []domain.Appointment{app}, nil
			}},
			book: func(domain.Appointment) (string, error) {
				t.Fatal("sent a booking for a hidden slot")
				return "", nil
			},
		}
	}
	if _, _, err := runner.BookSlot(ctx, user, slot.ID); err == nil || !hidden {
		t.Fatalf("expected rejected claim after hiding slot: hidden=%v err=%v", hidden, err)
	}
}

func TestBookingMatchesLegacyFingerprintOnlyAtSameAddress(t *testing.T) {
	slot := domain.AppointmentHistory{Appointment: domain.Appointment{Fingerprint: "old", Address: "Street 12"}}
	fresh := domain.Appointment{Fingerprint: "new", LegacyFingerprint: "old", Address: "Street 13"}
	if matchesBookingSlot(slot, fresh) {
		t.Fatal("different clinic matched a legacy slot")
	}
	fresh.Address = " Street   12 "
	if !matchesBookingSlot(slot, fresh) {
		t.Fatal("same clinic did not match a legacy slot")
	}
}

func TestManualCheckLeavesBookingDecisionToScheduledCheck(t *testing.T) {
	for _, timeout := range []time.Duration{20 * time.Second, 3 * time.Minute} {
		t.Run(timeout.String(), func(t *testing.T) {
			runner, db, watch := testRunner(t, nil)
			ctx := t.Context()
			watch.NextDays, watch.CheckIntervalSeconds = 7, 3600
			requireNoError(t, db.UpdateWatch(ctx, watch))
			watch = refreshedWatch(t, db, watch.ID)
			requireNoError(t, db.SetWatchAutoBook(ctx, watch.UserID, watch.ID, watch.ConfigVersion, true))
			watch = refreshedWatch(t, db, watch.ID)
			slot := domain.Appointment{Fingerprint: "manual", BookingDetails: []byte("{}"), DateTime: time.Now().Add(28 * time.Hour)}
			bookings := 0
			refreshErr := errors.New("refresh failed")
			runner.newClient = func(bool) luxmed.Client {
				return &bookingTestClient{
					fakeLuxMed: fakeLuxMed{search: func(context.Context) ([]domain.Appointment, error) {
						if refreshErr != nil {
							return nil, refreshErr
						}
						return []domain.Appointment{slot}, nil
					}},
					book: func(domain.Appointment) (string, error) {
						bookings++
						return "confirmed", nil
					},
				}
			}
			manual, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			if _, err := runner.ManualCheck(manual, watch); !errors.Is(err, refreshErr) {
				t.Fatalf("manual error lost: %v", err)
			}
			if current := refreshedWatch(t, db, watch.ID); current.LastCheckedAt != nil || current.LastError != "" {
				t.Fatal("manual failure replaced the scheduled status")
			}
			refreshErr = nil
			if count, err := runner.ManualCheck(manual, watch); err != nil || count != 1 || bookings != 0 {
				t.Fatalf("manual check: count=%d bookings=%d err=%v", count, bookings, err)
			}
			if _, items := claimSlots(t, db, time.Now(), delivery.Accepted); len(items) != 0 {
				t.Fatal("manual check released slots before the booking decision")
			}
			if current := refreshedWatch(t, db, watch.ID); !current.AutoBook || current.ConfigVersion != watch.ConfigVersion {
				t.Fatal("manual check changed consent")
			}
			if err := runner.CheckWatch(ctx, watch); err != nil || bookings != 1 {
				t.Fatalf("scheduled check: bookings=%d err=%v", bookings, err)
			}
		})
	}
}
