package storage

import (
	"context"
	"errors"

	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"testing"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func TestUpgradeKeepsExistingSearchAndConsent(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		user, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 71, TelegramChatID: 71, Status: model.UserStatusActive, Role: model.UserRoleUser})
		if err != nil {
			t.Fatal(err)
		}
		id, err := db.CreateWatch(ctx, model.Watch{UserID: user.ID, CityID: 2, ServiceID: 3, NextDays: 10, AutoBook: true})
		if err != nil {
			t.Fatal(err)
		}
		// Reconstruct the previous schema inside this disposable database.
		for _, stmt := range []string{"DROP TABLE browser_push", "DROP TABLE interface_settings", "ALTER TABLE watches DROP COLUMN doctor_rules", "UPDATE watcher_schema SET version=3"} {
			if _, err := db.sql.ExecContext(ctx, stmt); err != nil {
				t.Fatal(err)
			}
		}
		// Expiry alone must never let a migration seize the previous owner's DB.
		if _, err := db.sql.DB.ExecContext(ctx, "UPDATE engine_owner SET owner_id='previous',epoch=1,expires_at=0"); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(ctx); !errors.Is(err, store.ErrOwnerLost) {
			t.Fatalf("expected upgrade fence, got %v", err)
		}
		if err := db.RecoverOwner(ctx, 1); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		watch, err := db.Watch(ctx, id)
		if err != nil || !watch.AutoBook || watch.NextDays != 10 || watch.DoctorRules.Active() || watch.ConfigVersion != 1 {
			t.Fatalf("watch was changed during migration: %+v %v", watch, err)
		}
		watch.DoctorRules = model.DoctorRules{Favorites: []int{2}, Excluded: []int{5}, OnlyFavorites: true}
		if err := db.UpdateWatch(ctx, watch); err != nil {
			t.Fatal(err)
		}
		current, err := db.Watch(ctx, id)
		if err != nil || current.AutoBook || current.ConfigVersion != 2 || !current.DoctorRules.Equal(watch.DoctorRules) {
			t.Fatalf("filter update did not persist and disarm: %+v %v", current, err)
		}
	})
}
