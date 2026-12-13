package scheduler

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
)

func TestRecoverPasswordWithoutBrowserProfile(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	runner, db, _ := testRunner(t, nil)
	// A browser route for an unrelated user must not prevent this account
	// from recovering with its own password through a paused search.
	runner.UseBrowsers(map[int64]*luxmed.Browser{42: {}})
	user, err := db.ProvisionIdentity(ctx, "site", "owner", 0, "en")
	must(err)
	id, err := db.CreateWatch(ctx, domain.Watch{UserID: user.ID, CityID: 1, ServiceID: 12, NextDays: 2})
	must(err)
	must(db.SetWatchStatus(ctx, id, domain.WatchStatusPaused))
	must(db.BeginLuxMedReconnect(ctx, user.ID))
	calls := 0
	client := &termsProbeClient{probe: func(ctx context.Context, w domain.Watch) error {
		calls++
		if w.ServiceID != 12 {
			t.Fatalf("unexpected verification filter: %d", w.ServiceID)
		}
		return nil
	}}
	runner.newClient = func(bool) luxmed.Client { return client }
	must(runner.SaveCredentials(ctx, user, luxmed.Credentials{Login: "fixture", Password: "synthetic"}))
	s := New(db, runner, time.Second, 0, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for range 2 {
		if keys := s.maintainReconnectSessions(ctx); len(keys) != 0 {
			t.Fatalf("a password-only user reserved browser routes %v", keys)
		}
	}
	required, err := db.LuxMedReconnectRequired(ctx, user.ID)
	must(err)
	after, err := db.Watch(ctx, id)
	must(err)
	if required || calls != 1 || after.Status != domain.WatchStatusPaused {
		t.Fatalf("reconnect=%t, probes=%d, watch status=%s", required, calls, after.Status)
	}
}
