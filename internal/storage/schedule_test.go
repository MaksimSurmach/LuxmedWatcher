package storage

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
)

func TestScheduleIndexScopesOwnerAndExcludesBookings(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		now := time.Now().UTC().Truncate(time.Second)
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		user := func(id int64) domain.User {
			t.Helper()
			u, err := db.UpsertTelegramUser(ctx, domain.User{TelegramUserID: id, TelegramChatID: id, Status: domain.UserStatusActive, Role: domain.UserRoleUser})
			must(err)
			return u
		}
		owner, other := user(81), user(82)
		watch := func(u domain.User) int64 {
			t.Helper()
			id, err := db.CreateWatch(ctx, domain.Watch{UserID: u.ID, CityID: 1, ServiceID: 2})
			must(err)
			return id
		}
		first, overlap, paused, foreign := watch(owner), watch(owner), watch(owner), watch(other)
		put := func(w int64, fp string, at time.Duration) domain.AppointmentHistory {
			t.Helper()
			row, _, err := db.UpsertAppointmentHistory(ctx, w, domain.Appointment{
				Fingerprint: fp, DateTime: now.Add(at), DoctorID: 7, DoctorName: "Doctor", FacilityID: 9, FacilityName: "Clinic", Address: "Street 1",
			})
			must(err)
			return row
		}
		shared := put(first, "shared", 2*time.Hour)
		alias := put(overlap, "shared", 2*time.Hour)
		booked := put(first, "booked", 3*time.Hour)
		put(first, "past", -time.Hour)
		put(paused, "paused", time.Hour)
		foreignRow := put(foreign, "foreign", time.Hour)
		must(db.SetUserWatchStatus(ctx, owner.ID, paused, domain.WatchStatusPaused))

		w, err := db.Watch(ctx, first)
		must(err)
		if _, err := db.ClaimBooking(ctx, owner, w, booked, false); err != nil {
			t.Fatal(err)
		}

		owned, index, err := db.ScheduleIndex(ctx, owner.ID, now)
		must(err)
		var ids []int64
		for _, row := range index {
			ids = append(ids, row.ID)
			if row.RawPayload != "" || row.BookingURL != "" || row.ExternalID != "" {
				t.Fatalf("index carries provider data: %+v", row)
			}
		}
		if !slices.Equal(ids, []int64{shared.ID, alias.ID}) {
			t.Fatalf("index = %v, want both overlapping rows %v", ids, []int64{shared.ID, alias.ID})
		}
		got := index[1]
		if got.WatchID != overlap || got.Fingerprint != "shared" || got.DoctorID != 7 || got.DoctorName != "Doctor" ||
			got.FacilityID != 9 || got.FacilityName != "Clinic" || got.Address != "Street 1" || !got.DateTime.Equal(alias.DateTime) {
			t.Fatalf("index row = %+v", got)
		}

		if len(owned) != 3 {
			t.Fatalf("snapshot should also include the paused watch, got %d watches", len(owned))
		}
		if err := db.SetUserWatchStatus(ctx, owner.ID, overlap, domain.WatchStatusPaused); err != nil {
			t.Fatal(err)
		}
		if _, fresh, err := db.ScheduleIndex(ctx, owner.ID, now); err != nil || len(fresh) != 1 || fresh[0].ID != shared.ID {
			t.Fatalf("paused search retained in fresh snapshot: %v", err)
		}
		// A claim hides the slot from live views without erasing watch history.
		current, err := db.HistoryByIDs(ctx, owner.ID, now, []int64{booked.ID, shared.ID})
		if err != nil || len(current) != 1 || current[0].ID != shared.ID {
			t.Fatalf("available history = %+v, %v", current, err)
		}
		history, err := db.WatchHistory(ctx, owner.ID, first, 10, 0)
		if err != nil || !slices.ContainsFunc(history, func(row domain.AppointmentHistory) bool { return row.ID == booked.ID }) {
			t.Fatalf("missing booked slot in watch history: %v", err)
		}
		if _, index, err := db.ScheduleIndex(ctx, other.ID, now); err != nil || len(index) != 1 || index[0].ID != foreignRow.ID {
			t.Fatalf("other owner index = %+v, %v", index, err)
		}
	})
}
