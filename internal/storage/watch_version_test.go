package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

func TestWatchVersionProtectsConsentAndResume(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		user, err := db.UpsertTelegramUser(ctx, model.User{
			TelegramUserID: 11, TelegramChatID: 22, Locale: "en", Status: model.UserStatusActive, Role: model.UserRoleUser,
		})
		if err != nil {
			t.Fatal(err)
		}
		s := watches.Service{Store: db}
		initial := model.Watch{CityID: 1, ServiceID: 2, NextDays: 14, CheckIntervalSeconds: 300}
		id, err := s.Create(ctx, user, initial)
		if err != nil {
			t.Fatal(err)
		}
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		check := func(version int64, armed bool, status model.WatchStatus) model.Watch {
			t.Helper()
			w, err := s.Get(ctx, user, id)
			must(err)
			if w.ConfigVersion != version || w.AutoBook != armed || w.Status != status {
				t.Fatalf("unexpected state v%d, armed=%v, status=%s", w.ConfigVersion, w.AutoBook, w.Status)
			}
			return w
		}
		other := user
		other.ID++
		if err := s.SetAutoBook(ctx, other, id, 1, true); !errors.Is(err, watches.ErrNotFound) {
			t.Fatalf("foreign consent: %v", err)
		}
		must(db.MarkWatchChecked(ctx, id, true, ""))
		stale := check(1, false, model.WatchStatusActive)
		must(s.SetAutoBook(ctx, user, id, 1, true))
		if err := db.UpdateWatch(ctx, stale); !errors.Is(err, watches.ErrStale) {
			t.Fatalf("concurrent edit: %v", err)
		}
		edit := check(2, true, model.WatchStatusActive)
		edit.AutoBook, edit.NextDays = false, 7
		must(s.UpdateFilters(ctx, user, edit))
		check(3, false, model.WatchStatusActive)
		must(s.SetStatus(ctx, user, id, 3, model.WatchStatusPaused))
		s.CheckAccount = func(ctx context.Context, _ model.User) error {
			// A second channel authorizes booking while the external check runs.
			return s.SetAutoBook(ctx, user, id, 4, true)
		}
		if err := s.SetStatus(ctx, user, id, 4, model.WatchStatusActive); !errors.Is(err, watches.ErrStale) {
			t.Fatalf("concurrent resume: %v", err)
		}
		check(5, true, model.WatchStatusPaused)
		s.CheckAccount = nil
		must(s.SetStatus(ctx, user, id, 5, model.WatchStatusDeleted))
		if _, err := s.Get(ctx, user, id); !errors.Is(err, watches.ErrNotFound) {
			t.Fatalf("deleted watch visible: %v", err)
		}
	})
}
