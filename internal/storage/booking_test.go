package storage

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
)

func TestBookingPersistenceAndReminders(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		now := time.Now().UTC().Truncate(time.Second)
		user, err := db.UpsertTelegramUser(ctx, domain.User{
			TelegramUserID: 72, TelegramChatID: 72, Locale: "en", Status: domain.UserStatusActive, Role: domain.UserRoleUser,
		})
		if err != nil {
			t.Fatal(err)
		}
		id, err := db.CreateWatch(ctx, domain.Watch{UserID: user.ID, AutoBook: true})
		if err != nil {
			t.Fatal(err)
		}
		watch, err := db.Watch(ctx, id)
		if err != nil || !watch.AutoBook {
			t.Fatalf("autobook = %v, %v", watch.AutoBook, err)
		}
		slot, _, err := db.UpsertAppointmentHistory(ctx, id, domain.Appointment{
			Fingerprint: "same-across-watches", DateTime: now.Add(30 * time.Hour), DoctorName: "Doctor", Address: "Street",
		})
		if err != nil {
			t.Fatal(err)
		}
		booked, err := db.ClaimBooking(ctx, user, watch, slot, true)
		if err != nil || booked.Status != "pending" {
			t.Fatalf("claim = %+v, %v", booked, err)
		}
		if _, err = db.ClaimBooking(ctx, user, watch, slot, true); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("duplicate claim = %v", err)
		}
		// Late provider results must use the persisted attempt, even if a
		// caller no longer has the original time or automation flag.
		booked.DateTime = time.Time{}
		watch.AutoBook = false
		if err = db.FinishBooking(ctx, booked, watch, "confirmed-by-provider", now); err != nil {
			t.Fatal(err)
		}
		after, err := db.Watch(ctx, id)
		if err != nil || after.Status != domain.WatchStatusPaused || after.AutoBook {
			t.Fatalf("watch after booking = %+v, %v", after, err)
		}
		visits, err := db.UserBookings(ctx, user.ID, now)
		if err != nil || len(visits) != 1 || !visits[0].Reminders || visits[0].Status != "confirmed" {
			t.Fatalf("visits = %+v, %v", visits, err)
		}
		next := func(at time.Time, kind string) {
			t.Helper()
			message, err := db.ClaimBookingMessage(ctx, at)
			if err != nil || message.Kind != kind {
				t.Fatalf("message at %s = %+v, %v, want %s", at, message, err, kind)
			}
			if err := db.MarkBookingMessageSent(ctx, message); err != nil {
				t.Fatal(err)
			}
		}
		nothingDue := func(at time.Time) {
			t.Helper()
			if msg, err := db.ClaimBookingMessage(ctx, at); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("unexpected due message %+v, err %v", msg, err)
			}
		}

		next(now, "confirmed")
		nothingDue(now.Add(6*time.Hour - time.Second))
		next(now.Add(6*time.Hour), "day")
		if _, err = db.SetBookingReminders(ctx, user.ID+1, booked.ID, false, now); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("cross-user reminder update = %v", err)
		}
		if _, err = db.SetBookingReminders(ctx, user.ID, booked.ID, false, now.Add(7*time.Hour)); err != nil {
			t.Fatal(err)
		}
		nothingDue(now.Add(28 * time.Hour))
		if _, err = db.SetBookingReminders(ctx, user.ID, booked.ID, true, now.Add(7*time.Hour)); err != nil {
			t.Fatal(err)
		}
		nothingDue(now.Add(7 * time.Hour))
		next(now.Add(28*time.Hour), "two_hours")
		nothingDue(now.Add(29 * time.Hour))
	})
}

func TestBookingWithEditedSearchAndMissedReminder(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		now := time.Now().UTC()
		user, err := db.UpsertTelegramUser(ctx, domain.User{
			TelegramUserID: 72, TelegramChatID: 72, Locale: "en", Status: domain.UserStatusActive, Role: domain.UserRoleUser,
		})
		must(err)
		watchID, err := db.CreateWatch(ctx, domain.Watch{UserID: user.ID, AutoBook: true})
		must(err)
		watch, err := db.Watch(ctx, watchID)
		must(err)
		appointment, _, err := db.UpsertAppointmentHistory(ctx, watchID, domain.Appointment{
			Fingerprint: "first", DateTime: now.Add(30 * time.Hour),
		})
		must(err)
		booking, err := db.ClaimBooking(ctx, user, watch, appointment, true)
		must(err)
		// Simulate a pending attempt persisted before fallback notices existed.
		_, err = db.sql.ExecContext(ctx, `DELETE FROM booking_messages WHERE booking_id=$1`, booking.ID)
		must(err)
		must(db.Migrate(ctx))

		if _, err := db.ClaimBookingMessage(ctx, now.Add(time.Minute)); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("notice while confirmation can still be in flight: %v", err)
		}
		notice, err := db.ClaimBookingMessage(ctx, now.Add(3*time.Minute))
		must(err)
		if notice.Kind != "unknown" {
			t.Fatalf("pending attempt missing restart feedback: %+v", notice)
		}
		must(db.MarkBookingMessageSent(ctx, notice))
		purgeAt := now.Add(25 * time.Hour)
		must(db.PurgeBookingMessages(ctx, purgeAt))
		must(db.Migrate(ctx))
		if _, err := db.ClaimBookingMessage(ctx, purgeAt.Add(3*time.Minute)); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("restart requeued an already sent fallback: %v", err)
		}
		held, err := db.AutoBookingHeld(ctx, watchID, appointment.DateTime.Add(time.Second))
		must(err)
		if held {
			t.Fatal("a past attempt must not block future slots")
		}

		original := watch
		watch.Name = "Updated search"
		must(db.UpdateWatch(ctx, watch))
		must(db.FinishBooking(ctx, booking, original, "confirmed", now.Add(4*time.Minute)))
		current, err := db.Watch(ctx, watchID)
		must(err)
		if current.Status != domain.WatchStatusActive || current.AutoBook {
			t.Fatalf("a late confirmation changed an edited watch or restored its old consent: %+v", current)
		}
		notice, err = db.ClaimBookingMessage(ctx, now.Add(4*time.Minute))
		must(err)
		if notice.Kind != "confirmed_watch_kept" {
			t.Fatalf("incorrect search-stopped notice: %+v", notice)
		}
		must(db.MarkBookingMessageSent(ctx, notice))

		_, err = db.SetBookingReminders(ctx, user.ID, booking.ID, false, now.Add(time.Hour))
		must(err)
		_, err = db.SetBookingReminders(ctx, user.ID, booking.ID, true, now.Add(7*time.Hour))
		must(err)
		if _, err := db.ClaimBookingMessage(ctx, now.Add(7*time.Hour)); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("re-enabling reminders resurrected an elapsed deadline: %v", err)
		}
		notice, err = db.ClaimBookingMessage(ctx, now.Add(28*time.Hour))
		must(err)
		if notice.Kind != "two_hours" {
			t.Fatalf("missing future reminder after re-enabling: %+v", notice)
		}
	})
}

func TestClaimBookingRechecksSlotAfterPortalLookup(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		user, err := db.ProvisionIdentity(ctx, "site", "subject", 0, "en")
		must(err)
		watchFor := func() domain.Watch {
			id, err := db.CreateWatch(ctx, domain.Watch{UserID: user.ID, AutoBook: true})
			must(err)
			w, err := db.Watch(ctx, id)
			must(err)
			return w
		}
		w := watchFor()
		other := watchFor()
		add := func(fp string, delta time.Duration) domain.AppointmentHistory {
			slot, _, err := db.UpsertAppointmentHistory(ctx, w.ID, domain.Appointment{Fingerprint: fp, DateTime: time.Now().UTC().Add(delta)})
			must(err)
			return slot
		}
		unavailable := func(watch domain.Watch, slot domain.AppointmentHistory) {
			t.Helper()
			for _, auto := range []bool{false, true} {
				if _, err := db.ClaimBooking(ctx, user, watch, slot, auto); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("claimed unavailable slot %d for watch %d (auto=%t): %v", slot.ID, watch.ID, auto, err)
				}
			}
		}
		slot := add("current", time.Hour)
		unavailable(other, slot)
		stale := slot
		stale.Fingerprint = "changed"
		unavailable(w, stale)
		must(db.HideAppointmentHistory(ctx, user.ID, slot.ID))
		unavailable(w, slot)
		unavailable(w, add("past", -time.Hour))
		legacy := add("legacy", time.Hour)
		legacy.LegacyFingerprint, legacy.Fingerprint = legacy.Fingerprint, "canonical"
		booking, err := db.ClaimBooking(ctx, user, w, legacy, false)
		must(err)
		if !booking.DateTime.Equal(legacy.DateTime) {
			t.Fatal("booking changed slot time")
		}
		legacy.Fingerprint = "legacy"
		unavailable(w, legacy)
	})
}

func TestBookingHidesSlotFromAllAvailabilityViews(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		user, watch, update := outboxFixture(t, ctx, db, false)
		now := time.Now().UTC()
		slot, err := db.BookableWatchSlot(ctx, watch.ID, update.Appointments[0], now)
		if err != nil {
			t.Fatal(err)
		}
		// The booking uses the new fingerprint, even when history still holds a legacy row.
		slot.LegacyFingerprint, slot.Fingerprint = slot.Fingerprint, "current"
		other, err := db.CreateWatch(ctx, domain.Watch{UserID: user.ID})
		if err != nil {
			t.Fatal(err)
		}
		overlap, _, err := db.UpsertAppointmentHistory(ctx, other, domain.Appointment{Fingerprint: slot.Fingerprint, DateTime: slot.DateTime})
		if err != nil {
			t.Fatal(err)
		}
		booking, err := db.ClaimBooking(ctx, user, watch, slot, false)
		if err != nil {
			t.Fatal(err)
		}
		check := func(status string) {
			t.Helper()
			if n, err := db.AvailableHistoryCount(ctx, user.ID, now); err != nil || n != 0 {
				t.Errorf("%s count=%d err=%v", status, n, err)
			}
			if rows, err := db.AvailableHistoryIndex(ctx, user.ID, now); err != nil || len(rows) != 0 {
				t.Errorf("%s index=%d err=%v", status, len(rows), err)
			}
			if rows, err := db.HistoryByIDs(ctx, user.ID, now, []int64{slot.ID, overlap.ID}); err != nil || len(rows) != 0 {
				t.Errorf("%s visible=%d err=%v", status, len(rows), err)
			}
			if _, err := db.ScheduleSlot(ctx, user.ID, slot.ID, now); !errors.Is(err, sql.ErrNoRows) {
				t.Errorf("%s schedule: %v", status, err)
			}
		}
		check("pending")
		if err := db.FinishBooking(ctx, booking, watch, "", now); err != nil {
			t.Fatal(err)
		}
		check("unknown")
		if err := db.FinishBooking(ctx, booking, watch, "confirmed", now); err != nil {
			t.Fatal(err)
		}
		check("confirmed")
	})
}
