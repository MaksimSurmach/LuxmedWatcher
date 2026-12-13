package storage

import (
	"context"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func TestConcurrentFirstLogin(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		// Widen the gap between looking up a subject and creating its first
		// user. Without the advisory lock, concurrent PostgreSQL requests
		// would both see an absent subject and hit a unique-key violation.
		if db.postgres {
			if _, err := db.sql.ExecContext(ctx, `
CREATE FUNCTION delay_user_insert() RETURNS trigger AS $$
BEGIN PERFORM pg_sleep(0.05); RETURN NEW; END $$ LANGUAGE plpgsql;
CREATE TRIGGER delay_first_login BEFORE INSERT ON users
FOR EACH ROW EXECUTE FUNCTION delay_user_insert()`); err != nil {
				t.Fatal(err)
			}
		}
		type login struct {
			user model.User
			err  error
		}
		results := make(chan login, 8)
		for range cap(results) {
			go func() {
				user, err := db.ProvisionIdentity(ctx, "site", "subject", 42, "pl")
				results <- login{user, err}
			}()
		}
		var userID int64
		for range cap(results) {
			r := <-results
			if r.err != nil || r.user.ID == 0 || r.user.ProfileKey != 42 || (userID != 0 && userID != r.user.ID) {
				t.Errorf("first login returned user %d, profile %d, error %v", r.user.ID, r.user.ProfileKey, r.err)
			}
			userID = r.user.ID
		}
		for _, profile := range []int64{0, 43} {
			if _, err := db.ProvisionIdentity(ctx, "site", "subject", profile, "pl"); err == nil {
				t.Fatal("profile reassignment accepted")
			}
		}
		current, err := db.ResolveIdentity(ctx, "site", "subject")
		if err != nil || current.ID != userID || current.ProfileKey != 42 {
			t.Fatalf("profile changed: user %d, profile %d, error %v", current.ID, current.ProfileKey, err)
		}
	})
}

func TestReconcileWebhooks(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		first, err := db.ProvisionIdentity(ctx, "site", "first", 0, "pl")
		must(err)
		second, err := db.ProvisionIdentity(ctx, "site", "second", 0, "pl")
		must(err)
		must(db.SetWebhook(ctx, first.ID, "one"))
		must(db.SetWebhook(ctx, second.ID, "two"))
		now := time.Now().UTC()
		_, err = db.sql.ExecContext(ctx, `INSERT INTO destinations(user_id,channel,instance,address,verified_at)
		 VALUES($1,'webhook','default','independent',$2)`, first.ID, now)
		must(err)
		check := func(address string, enabled bool, revision int64) {
			t.Helper()
			var active bool
			var version int64
			must(db.sql.QueryRowContext(ctx, "SELECT enabled,revision FROM destinations WHERE address=$1", address).Scan(&active, &version))
			if active != enabled || version != revision {
				t.Fatalf("destination %s enabled=%v revision=%d", address, active, version)
			}
		}
		if err := db.ReconcileWebhooks(ctx, map[int64]string{first.ID: "two"}); err == nil {
			t.Fatal("adopted another user's destination")
		}
		if err := db.ReconcileWebhooks(ctx, map[int64]string{first.ID: "independent"}); err == nil {
			t.Fatal("adopted an unmanaged destination")
		}
		check("one", true, 1)
		check("two", true, 1)
		must(db.ReconcileWebhooks(ctx, map[int64]string{first.ID: "one"}))
		check("one", true, 1)
		check("two", false, 2)
		must(db.ReconcileWebhooks(ctx, map[int64]string{first.ID: "replacement", second.ID: ""}))
		check("one", false, 2)
		check("two", false, 2)
		check("replacement", true, 1)
		must(db.ReconcileWebhooks(ctx, nil))
		check("replacement", false, 2)
		check("independent", true, 1)
	})
}

func TestReenabledWebhookCannotReceiveOldDelivery(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		user, err := db.ProvisionIdentity(ctx, "site", "subject", 0, "pl")
		must(err)
		must(db.SetWebhook(ctx, user.ID, "one"))
		id, err := db.CreateWatch(ctx, model.Watch{UserID: user.ID})
		must(err)
		now := time.Now().UTC()
		_, err = db.SaveSearchHistory(ctx, user, SearchHistoryUpdate{
			Enqueue: true, WatchID: id, ConfigVersion: 1, StartedAt: now, Complete: true,
			Appointments: []model.Appointment{{Fingerprint: "first", DateTime: now.Add(time.Hour)}},
		})
		must(err)
		now = now.Add(time.Second)
		claim, ok, err := db.ClaimDelivery(ctx, delivery.Route{Channel: "webhook", Instance: "default"}, now)
		must(err)
		if !ok {
			t.Fatal("missing initial delivery")
		}
		must(db.ReconcileWebhooks(ctx, nil))
		must(db.ReconcileWebhooks(ctx, map[int64]string{user.ID: "one"}))
		_, _, send, err := db.BeginDelivery(ctx, claim, now)
		must(err)
		if send {
			t.Fatal("re-enabled webhook received an old snapshot")
		}
	})
}

func TestReconnectWatchUsersDoesNotRequireBrowser(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		user, err := db.ProvisionIdentity(ctx, "site", "subject", 0, "pl")
		must(err)
		id, err := db.CreateWatch(ctx, model.Watch{UserID: user.ID})
		must(err)
		must(db.SetWatchStatus(ctx, id, model.WatchStatusPaused))
		must(db.SavePendingLuxMedAccount(ctx, model.LuxMedAccount{UserID: user.ID, Status: model.AccountStatusActive, UseSavedLogin: true}))
		must(db.SetLuxMedAccessStatus(ctx, user.ID, LuxMedAccessPending, true))
		for _, assigned := range [][]int64{nil, {42}} {
			users, err := db.ReconnectWatchUsers(ctx, assigned)
			must(err)
			if len(users) != 1 || users[0].ID != user.ID || users[0].ProfileKey != 0 {
				t.Fatal("password account missing from reconnect queue")
			}
		}
		must(db.SetLuxMedAccessStatus(ctx, user.ID, LuxMedAccessConnected, false))
		users, err := db.ReconnectWatchUsers(ctx, nil)
		must(err)
		if len(users) != 0 {
			t.Fatal("connected account remained queued")
		}
	})
}
