package scheduler

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func TestDoctorRulesFilterBeforeVisibilityAndBooking(t *testing.T) {
	for _, tc := range []struct {
		name string
		only bool
		want int
	}{
		{"exclude blocked and unknown", false, 2}, {"only favorites", true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner, db, watch := testRunner(t, nil)
			ctx := t.Context()
			watch.NextDays = 14
			watch.DoctorRules = model.DoctorRules{Favorites: []int{3}, Excluded: []int{1}, OnlyFavorites: tc.only}
			if err := db.UpdateWatch(ctx, watch); err != nil {
				t.Fatal(err)
			}
			if err := db.SetWatchAutoBook(ctx, watch.UserID, watch.ID, watch.ConfigVersion+1, true); err != nil {
				t.Fatal(err)
			}
			var booked int
			runner.newClient = func(bool) luxmed.Client {
				return &bookingTestClient{fakeLuxMed: fakeLuxMed{search: func(context.Context) ([]domain.Appointment, error) {
					var slots []domain.Appointment
					for i := range 4 {
						slots = append(slots, domain.Appointment{DoctorID: i, Fingerprint: fmt.Sprint(i), BookingDetails: []byte("{}"), DateTime: time.Now().Add(time.Duration(28+i) * time.Hour)})
					}
					return slots, nil
				}}, book: func(slot domain.Appointment) (string, error) { booked = slot.DoctorID; return "confirmed", nil }}
			}
			if err := runner.CheckWatch(ctx, watch); err != nil {
				t.Fatal(err)
			}
			history, err := db.RecentHistory(ctx, watch.UserID, 10, 0)
			if err != nil || len(history) != 4-tc.want || booked != tc.want {
				t.Fatalf("stored %d appointments, booked %d, error %v", len(history), booked, err)
			}
			for _, slot := range history {
				if slot.DoctorID < tc.want {
					t.Fatal("excluded doctor visible")
				}
			}
		})
	}
}
