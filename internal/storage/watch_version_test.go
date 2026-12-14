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
		for _, inaccessible := range []int64{id, id + 1} { // foreign and missing
			if err := s.SetAutoBook(ctx, other, inaccessible, 1, true); !errors.Is(err, watches.ErrNotFound) {
				t.Fatalf("consent for inaccessible watch %d: %v", inaccessible, err)
			}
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

func TestInvalidStoredFiltersDoNotWidenOrBlockOtherWatches(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		user, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 11, TelegramChatID: 22, Status: model.UserStatusActive, Role: model.UserRoleUser})
		if err != nil {
			t.Fatal(err)
		}
		create := func() int64 {
			t.Helper()
			id, err := db.CreateWatch(ctx, model.Watch{UserID: user.ID, CityID: 1, ServiceID: 2, NextDays: 14, CheckIntervalSeconds: 300})
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		bad, good := create(), create()
		if err := db.SetWatchAutoBook(ctx, user.ID, bad, 1, true); err != nil {
			t.Fatal(err)
		}
		for _, badJSON := range [][2]string{{"[1,", "[]"}, {"[]", "[1]"}} {
			if _, err := db.sql.ExecContext(ctx, "UPDATE watches SET facility_ids=$1, time_windows=$2 WHERE id=$3", badJSON[0], badJSON[1], bad); err != nil {
				t.Fatal(err)
			}
			service := watches.Service{Store: db}
			if watch, err := service.Get(ctx, user, bad); !errors.Is(err, watches.ErrNotFound) || watch.AutoBook {
				t.Fatal("returned an armed watch with unreadable filters")
			}
			due, err := db.DueWatches(ctx, 1)
			if err != nil || len(due) != 1 || due[0].ID != good {
				t.Fatalf("healthy watch blocked by broken filters: %v", err)
			}
		}
	})
}

func TestUnreadableFiltersQuarantinedAtStartupAndDeletableByOwner(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		user, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 31, TelegramChatID: 32, Status: model.UserStatusActive, Role: model.UserRoleUser})
		must(err)
		other, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 41, TelegramChatID: 42, Status: model.UserStatusActive, Role: model.UserRoleUser})
		must(err)
		bad, err := db.CreateWatch(ctx, model.Watch{UserID: user.ID, Name: "Broken", CityID: 1, ServiceID: 2, NextDays: 14, CheckIntervalSeconds: 300})
		must(err)
		must(db.SetWatchAutoBook(ctx, user.ID, bad, 1, true))
		const corrupt = "[1,"
		_, err = db.sql.ExecContext(ctx, "UPDATE watches SET facility_ids=$1 WHERE id=$2", corrupt, bad)
		must(err)
		raw := func() (status string, armed bool, lastError string, version int64, filters string) {
			t.Helper()
			must(db.sql.QueryRowContext(ctx, "SELECT status, auto_book, last_error, config_version, facility_ids FROM watches WHERE id=$1", bad).
				Scan(&status, &armed, &lastError, &version, &filters))
			return
		}
		listed := func() []model.Watch {
			t.Helper()
			list, err := db.WatchesByUser(ctx, user.ID)
			must(err)
			return list
		}

		// The owner list shows a disarmed, paused placeholder without changing the row.
		list := listed()
		if len(list) != 1 || list[0].ID != bad || list[0].Status != model.WatchStatusPaused || list[0].AutoBook ||
			list[0].LastError != model.WatchErrorInvalidFilters || list[0].CityID != 0 || list[0].ServiceID != 0 || list[0].ConfigVersion != 2 {
			t.Fatalf("owner list = %+v", list)
		}
		if status, armed, _, _, _ := raw(); status != string(model.WatchStatusActive) || !armed {
			t.Fatal("a read path changed the stored watch")
		}
		keys, err := db.ActiveBrowserWatchProfileKeys(ctx)
		must(err)
		if len(keys) != 1 || keys[0] != user.TelegramUserID {
			t.Fatalf("profile keys before quarantine = %v", keys)
		}

		must(db.Migrate(ctx))
		must(db.Migrate(ctx)) // idempotent: an already quarantined row is not changed again
		status, armed, lastError, version, filters := raw()
		if status != string(model.WatchStatusPaused) || armed || lastError != model.WatchErrorInvalidFilters || version != 3 || filters != corrupt {
			t.Fatalf("quarantined row = %s armed=%v error=%q v%d filters=%q", status, armed, lastError, version, filters)
		}
		keys, err = db.ActiveBrowserWatchProfileKeys(ctx)
		must(err)
		if len(keys) != 0 {
			t.Fatalf("quarantined watch scheduled browser renewal: %v", keys)
		}
		verification, err := db.LuxMedReconnectVerification(ctx, user.ID)
		must(err)
		if verification.HasSavedWatches {
			t.Fatal("quarantined watch counted for reconnect")
		}
		if due, err := db.DueWatches(ctx, 5); err != nil || len(due) != 0 {
			t.Fatalf("quarantined watch due: %+v, %v", due, err)
		}

		// Unsafe actions stay unavailable, including direct store writes.
		s := watches.Service{Store: db, CheckAccount: func(context.Context, model.User) error { return nil }}
		if _, err := s.Get(ctx, user, bad); !errors.Is(err, watches.ErrNotFound) {
			t.Fatalf("get quarantined watch: %v", err)
		}
		if err := s.SetStatus(ctx, user, bad, 3, model.WatchStatusActive); !errors.Is(err, watches.ErrNotFound) {
			t.Fatalf("resume through service: %v", err)
		}
		if err := db.ChangeWatchStatus(ctx, user, bad, 3, model.WatchStatusActive); err == nil {
			t.Fatal("store resumed a quarantined watch")
		}
		if err := db.SetWatchAutoBook(ctx, user.ID, bad, 3, true); err == nil {
			t.Fatal("store armed a quarantined watch")
		}
		if err := db.SetUserWatchStatus(ctx, user.ID, bad, model.WatchStatusActive); err == nil {
			t.Fatal("store resumed a quarantined watch without a version")
		}
		if status, armed, _, version, _ := raw(); status != string(model.WatchStatusPaused) || armed || version != 3 {
			t.Fatal("rejected writes changed the quarantined watch")
		}

		// Only the owner with the current version can delete it.
		limited := s
		limited.Limited = true
		for _, attempt := range []struct {
			service watches.Service
			user    model.User
			version int64
		}{{s, other, 3}, {s, user, 2}, {s, user, 0}, {limited, user, 3}} {
			if err := attempt.service.SetStatus(ctx, attempt.user, bad, attempt.version, model.WatchStatusDeleted); err == nil {
				t.Fatalf("unauthorized delete succeeded: user=%d v%d limited=%v", attempt.user.ID, attempt.version, attempt.service.Limited)
			}
		}
		must(s.SetStatus(ctx, user, bad, 3, model.WatchStatusDeleted))
		if list := listed(); len(list) != 0 {
			t.Fatalf("deleted watch still listed: %+v", list)
		}
		if status, armed, _, _, _ := raw(); status != string(model.WatchStatusDeleted) || armed {
			t.Fatal("delete did not remove the quarantined watch")
		}
	})
}
