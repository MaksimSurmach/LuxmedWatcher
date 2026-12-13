package storage

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
)

func TestDoctorProfilesAndPreferences(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		u, err := db.UpsertTelegramUser(ctx, domain.User{TelegramUserID: 1})
		if err != nil || u.Ratings.Enabled || !u.Ratings.ZnanyLekarz {
			t.Fatalf("defaults: %+v %v", u.Ratings, err)
		}
		prefs := domain.RatingSettings{Enabled: true}
		if err = db.SavePreferences(ctx, u.ID, "pl", domain.City{}, domain.RatingChanges{Enabled: &prefs.Enabled, ZnanyLekarz: &prefs.ZnanyLekarz}); err != nil {
			t.Fatal(err)
		}
		if err = db.SetUserPreferences(ctx, u.ID, "ru", domain.City{}); err != nil {
			t.Fatal(err)
		}
		got, err := db.UserByID(ctx, u.ID)
		if err != nil || got.Locale != "ru" || got.Ratings != prefs {
			t.Fatalf("settings lost: %+v %v", got.Ratings, err)
		}
		// Telegram turns the feature off while an older Mini App form is open.
		saved, err := db.UpdateRatings(ctx, u.ID, domain.RatingChanges{Enabled: new(false)})
		if err != nil || saved.Enabled || saved.ZnanyLekarz {
			t.Fatalf("toggle changed source: %+v %v", saved, err)
		}
		if err = db.SavePreferences(ctx, u.ID, "pl", domain.City{}, domain.RatingChanges{ZnanyLekarz: new(true)}); err != nil {
			t.Fatal(err)
		}
		got, err = db.UserByID(ctx, u.ID)
		if err != nil || got.Ratings.Enabled || !got.Ratings.ZnanyLekarz {
			t.Fatalf("stale form enabled ratings: %+v %v", got.Ratings, err)
		}
		now := time.Now()
		for _, raw := range []string{"{}", "updated"} {
			if err := db.SaveDoctorProfile(ctx, "one", "test-name", raw, now.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
		if v, err := db.DoctorProfile(ctx, "one", "test-name", now); err != nil || v != "updated" {
			t.Fatalf("cached %q: %v", v, err)
		}
		if _, err := db.DoctorProfile(ctx, "two", "test-name", now); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("source collision: %v", err)
		}
		if _, err := db.DoctorProfile(ctx, "one", "test-name", now.Add(2*time.Hour)); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("expired: %v", err)
		}
	})
}
