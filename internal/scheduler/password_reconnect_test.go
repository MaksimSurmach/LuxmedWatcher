package scheduler

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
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
	runner.UseBrowsers(portal.Profiles(map[int64]*luxmed.Browser{42: {}}))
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

type passwordPortal struct {
	catalogClient
	bookings int
}

func (p *passwordPortal) BookAppointment(context.Context, domain.Appointment) (string, error) {
	p.bookings++
	return "verified", nil
}

func TestMixedProfilesUsePasswordAcrossAccountOperations(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	runner, db, _ := testRunner(t, nil)
	runner.UseBrowsers(portal.Profiles(map[int64]*luxmed.Browser{42: {}}))
	user, err := db.ProvisionIdentity(ctx, "app", "password-only", 0, "en")
	must(err)
	id, err := db.CreateWatch(ctx, domain.Watch{UserID: user.ID, CityID: 2, ServiceID: 3, NextDays: 4})
	must(err)
	// Explicitly exercise the password-only login format. It must not depend
	// on whether another account can choose Chrome.
	encrypted, err := runner.cryptor.Encrypt("synthetic")
	must(err)
	must(db.SaveVerifiedLuxMedAccount(ctx, domain.LuxMedAccount{UserID: user.ID, Login: "fixture", EncryptedPassword: encrypted}))
	must(db.EncryptLegacyLogins(ctx, runner.cryptor))
	user, err = db.UserByID(ctx, user.ID)
	must(err)
	client := &passwordPortal{}
	client.cities = func(context.Context) error { return nil }
	client.search = func(context.Context) ([]domain.Appointment, error) {
		return []domain.Appointment{{Fingerprint: "slot", DateTime: time.Now().Add(48 * time.Hour), BookingDetails: []byte("{}")}}, nil
	}
	runner.newClient = func(bool) luxmed.Client { return client }
	must(runner.CheckWatchAccount(ctx, user))
	_, err = runner.CheckBrowserSession(ctx, user)
	must(err)
	must(runner.WithLuxMedClient(ctx, user, func(c luxmed.Client) error {
		if c != client {
			t.Fatal("catalog used another account's browser")
		}
		_, err := c.GetCities(ctx)
		return err
	}))
	w, err := db.Watch(ctx, id)
	must(err)
	count, err := runner.ManualCheck(ctx, w)
	must(err)
	slots, err := db.RecentHistory(ctx, user.ID, 10, 0)
	must(err)
	if count != 1 || len(slots) != 1 {
		t.Fatal("missing password-mode result")
	}
	visit, existing, err := runner.BookSlot(ctx, user, slots[0].ID)
	must(err)
	if existing || visit.Status != "confirmed" || client.bookings != 1 {
		t.Fatalf("booking status=%v existing=%v calls=%d", visit.Status, existing, client.bookings)
	}
}
