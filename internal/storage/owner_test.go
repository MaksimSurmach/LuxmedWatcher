package storage

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/storetest"
)

func TestStorageContract(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		u, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 1, TelegramChatID: 1, Role: model.UserRoleUser, Status: model.UserStatusActive})
		if err != nil {
			t.Fatal(err)
		}
		storetest.Run(t, db, u, delivery.Route{Channel: "telegram", Instance: "default"})
	})
}

func TestOwnerHandoffRequiresExpiredEpoch(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		// Independent engine handles sharing the test database and driver pool.
		second := &DB{postgres: db.postgres, sql: &guardedDB{DB: db.sql.DB, postgres: db.postgres}}
		old, err := db.AcquireOwner(ctx)
		must(err)
		must(old.(*engineOwner).renew(ctx))
		if err := second.RecoverOwner(ctx, 1); !errors.Is(err, store.ErrOwnerLost) {
			t.Fatalf("stole live owner: %v", err)
		}
		if _, err := second.CreateWatch(ctx, model.Watch{}); !errors.Is(err, store.ErrOwnerLost) {
			t.Fatalf("unowned write: %v", err)
		}
		_, err = db.sql.DB.ExecContext(ctx, "UPDATE engine_owner SET expires_at=0")
		must(err)
		if _, err := second.AcquireOwner(ctx); !errors.Is(err, store.ErrOwnerBusy) {
			t.Fatalf("implicit takeover: %v", err)
		}
		if err := old.(*engineOwner).renew(ctx); !errors.Is(err, store.ErrOwnerLost) {
			t.Fatalf("renewed expired owner: %v", err)
		}
		if err := second.RecoverOwner(ctx, 2); !errors.Is(err, store.ErrOwnerLost) {
			t.Fatalf("stale recovery: %v", err)
		}
		must(second.RecoverOwner(ctx, 1))
		next, err := second.AcquireOwner(ctx)
		must(err)
		if err := old.Release(ctx); !errors.Is(err, store.ErrOwnerLost) {
			t.Fatalf("stale release: %v", err)
		}
		if err := db.SetUserLocale(ctx, 1, "pl"); !errors.Is(err, store.ErrOwnerLost) {
			t.Fatalf("stale write: %v", err)
		}
		if _, err := db.sql.BeginTx(ctx, nil); !errors.Is(err, store.ErrOwnerLost) {
			t.Fatalf("stale transaction: %v", err)
		}
		must(next.Release(ctx))
	})
}

func TestOpenSecondSQLiteHandleCannotBecomeWriter(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.sqlite")
	first, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	owner, err := first.AcquireOwner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err := second.AcquireOwner(ctx); !errors.Is(err, store.ErrOwnerBusy) {
		t.Fatalf("duplicate writer: %v", err)
	}
	if err := owner.Release(ctx); err != nil {
		t.Fatal(err)
	}
	next, err := second.AcquireOwner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := next.Release(ctx); err != nil {
		t.Fatal(err)
	}
}
