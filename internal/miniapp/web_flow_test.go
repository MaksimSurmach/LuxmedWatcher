package miniapp

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/internal/core"
	"github.com/maksimsurmach/luxmed-watcher/internal/engine"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/internal/webauth"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
)

type webFlowPortal struct {
	portal.Client
	bookings atomic.Int32
}

func (p *webFlowPortal) Authenticate(ctx context.Context, c portal.Credentials) error {
	if c.Login != "fixture" || c.Password != "fixture_password" {
		return portal.ErrAuthentication
	}
	return nil
}

func (p *webFlowPortal) SearchAppointments(ctx context.Context, w model.Watch) (portal.SearchResult, error) {
	if w.CityID != 1 || w.ServiceID != 2 {
		return portal.SearchResult{}, fmt.Errorf("wrong search")
	}
	return portal.SearchResult{Checked: true, Appointments: []model.Appointment{{
		Fingerprint: "fixture_slot", DateTime: time.Now().Add(48 * time.Hour),
		BookingDetails: []byte(`{"private":"fixture_private"}`), RawPayload: "fixture_raw",
	}}}, nil
}

func (p *webFlowPortal) BookAppointment(ctx context.Context, slot model.Appointment) (string, error) {
	p.bookings.Add(1)
	if slot.Fingerprint != "fixture_slot" {
		return "", fmt.Errorf("wrong slot")
	}
	return "fixture_confirmation", nil
}

// Exercise both clients against the same dashboard, gateway, engine, and
// SQLite database. Only the identity signatures and provider are fixtures.
func TestWebOwnerBooksThenLinksAndRevokesTelegram(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "web.sqlite"))
	must(err)
	defer db.Close()
	const origin = "https://app.example"
	const profile = 901
	const botID = 21
	owner, err := db.ProvisionIdentity(ctx, webIssuer, "owner", profile, "en")
	must(err)
	if owner.TelegramUserID != 0 {
		t.Fatal("web owner already has Telegram")
	}
	city := model.City{ID: 1, Name: "Warszawa"}
	must(db.UpsertCities(ctx, []model.City{city}))
	must(db.UpsertProcedures(ctx, city, []model.Procedure{{ID: 2, Name: "Consultation"}}))
	crypt, err := security.NewCryptor(make([]byte, 32))
	must(err)
	provider := &webFlowPortal{}
	opts := engine.Options{Config: engine.Config{MinimumInterval: time.Minute, Factory: func(bool) portal.Client { return provider }}}
	host, err := engine.Open(ctx, db, crypt, opts)
	must(err)
	defer host.Close()
	e := core.Attach(host, opts.Browsers, nil)
	pub, priv, err := ed25519.GenerateKey(nil)
	must(err)
	d := &dashboard{
		db: db, personal: db, key: pub, sessions: newSessions(), runner: host.Runner,
		saveLogin: host.Runner.SaveCredentialsForAttempt, checkAccount: host.Runner.CheckBrowserSession,
		browsers: map[int64]*luxmed.Browser{profile: {}},
		cfg: DashboardConfig{Origin: origin, BotID: botID, WebAuth: fakeWeb{}, MinimumInterval: time.Minute, DefaultInterval: 5 * time.Minute,
			Engine: e, IsPrimary: db.IsPrimaryIdentity, ResolveIdentity: db.ResolveIdentity,
			ProfileKey: func(u model.User) int64 { return u.ProfileKey }},
	}
	api := httptest.NewServer(d.handler())
	defer api.Close()
	app, err := newApp(Config{Origin: origin, ViewerOrigin: "http://localhost:18769", BotID: botID, DashboardAPI: api.URL, WebAuth: true,
		Workers: map[int64]luxmed.BrowserRoute{profile: {API: api.URL, Viewer: api.URL + "/vnc"}}})
	must(err)
	gateway := httptest.NewServer(app.public(fstest.MapFS{}, fstest.MapFS{}))
	defer gateway.Close()
	var login struct {
		Binding  string
		Telegram bool
	}
	var tg struct{ Token string }
	post := func(web bool, action string, body any, status int, out any) {
		t.Helper()
		if body == nil {
			body = struct{}{}
		}
		raw, err := json.Marshal(body)
		must(err)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, gateway.URL+dashboardPrefix+action, bytes.NewReader(raw))
		must(err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if web {
			req.AddCookie(&http.Cookie{Name: webauth.SessionCookie, Value: "owner"})
			if login.Binding != "" {
				req.Header.Set(webBindingHeader, login.Binding)
			}
		} else if action == "auth" {
			req.Header.Set("X-Telegram-Init-Data", signTelegram(42, botID, time.Now(), priv))
		} else {
			req.Header.Set("Authorization", "Bearer "+tg.Token)
		}
		res, err := gateway.Client().Do(req)
		must(err)
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		must(err)
		if res.StatusCode != status {
			t.Fatalf("%s returned %d, want %d", action, res.StatusCode, status)
		}
		for _, secret := range []string{"fixture_password", "fixture_private", "fixture_raw", "fixture_confirmation"} {
			if bytes.Contains(data, []byte(secret)) {
				t.Fatalf("%s exposed provider data", action)
			}
		}
		if out != nil {
			must(json.Unmarshal(data, out))
		}
	}
	web := func(action string, body, out any) {
		t.Helper()
		post(true, action, body, http.StatusOK, out)
	}
	web("web/session", nil, &login)
	if len(login.Binding) != 64 || login.Telegram {
		t.Fatal("missing web session")
	}
	var initial struct{ CredentialRevision, CredentialSaveRevision int64 }
	web("load", nil, &initial)
	post(true, "credentials", map[string]any{
		"Login": "fixture", "Password": "fixture_password",
		"CredentialRevision": initial.CredentialRevision, "CredentialSaveRevision": initial.CredentialSaveRevision,
	}, http.StatusNoContent, nil)
	var watch struct{ ID, ConfigVersion int64 }
	web("watch", map[string]any{"CityID": 1, "ServiceID": 2, "NextDays": 4, "CheckMinutes": 5, "ReturnVersion": true}, &watch)
	if watch.ID <= 0 || watch.ConfigVersion != 1 {
		t.Fatal("missing watch version")
	}
	var check struct {
		Count   int
		Partial bool
	}
	web("check", watch, &check)
	if check.Count != 1 || check.Partial {
		t.Fatalf("unexpected check: %+v", check)
	}
	var history struct{ Slots []dashboardHistory }
	web("history", nil, &history)
	if len(history.Slots) != 1 || history.Slots[0].WatchID != watch.ID {
		t.Fatal("missing slot")
	}
	var visit model.Booking
	web("book", map[string]int64{"ID": history.Slots[0].ID}, &visit)
	if visit.Status != "confirmed" || visit.WatchID != watch.ID || visit.ID <= 0 {
		t.Fatal("missing confirmed booking")
	}
	for _, enabled := range []bool{false, true} {
		web("reminders", bookingInput{ID: visit.ID, Enabled: enabled}, &visit)
		if visit.Reminders != enabled {
			t.Fatal("reminder not changed")
		}
	}

	type channels struct {
		TelegramID               string
		CanLink, TelegramEnabled bool
		Destinations             []channelView
	}
	readChannels := func() channels {
		t.Helper()
		var c channels
		web("channels", nil, &c)
		return c
	}
	if c := readChannels(); !c.CanLink || !c.TelegramEnabled || c.TelegramID != "" || len(c.Destinations) != 0 {
		t.Fatal("unexpected initial channels")
	}
	address := map[string]string{"telegramID": "42"}
	var link struct{ Proof string }
	web("link-telegram", address, &link)
	if link.Proof == "" {
		t.Fatal("no proof")
	}
	post(false, "auth", nil, http.StatusForbidden, nil)
	must(e.ConfirmLink(ctx, "telegram", "42", link.Proof))
	post(false, "auth", nil, http.StatusOK, &tg)
	if tg.Token == "" {
		t.Fatal("missing Telegram session")
	}
	assertAccount := func(web bool) {
		t.Helper()
		var state struct {
			Watches        []model.Watch
			Bookings       []model.Booking
			HasCredentials bool
		}
		post(web, "load", nil, http.StatusOK, &state)
		if !state.HasCredentials || len(state.Watches) != 1 || state.Watches[0].ID != watch.ID ||
			len(state.Bookings) != 1 || state.Bookings[0].ID != visit.ID || !state.Bookings[0].Reminders {
			t.Fatal("different account data")
		}
	}
	assertAccount(false)
	post(false, "channels", nil, http.StatusUnauthorized, nil)
	c := readChannels()
	if c.TelegramID != "42" || len(c.Destinations) != 1 || c.Destinations[0].Channel != "telegram" {
		t.Fatal("missing verified destination")
	}
	destination := c.Destinations[0]
	for _, kind := range delivery.EventKinds() {
		if !destination.Enabled[kind] {
			t.Fatalf("missing default subscription to %s", kind)
		}
		web("subscription", map[string]any{"id": destination.ID, "kind": kind, "enabled": false}, nil)
	}
	channelsAfter := readChannels()
	if len(channelsAfter.Destinations) != 1 {
		t.Fatal("subscription edit removed destination")
	}
	for _, kind := range delivery.EventKinds() {
		if enabled, ok := channelsAfter.Destinations[0].Enabled[kind]; !ok || enabled {
			t.Fatalf("subscription update failed for %s", kind)
		}
	}
	web("unlink-telegram", address, nil)
	post(false, "load", nil, http.StatusForbidden, nil)
	if c := readChannels(); c.TelegramID != "" || len(c.Destinations) != 0 {
		t.Fatal("destination remains after unlink")
	}
	assertAccount(true)
	if provider.bookings.Load() != 1 {
		t.Fatal("wrong number of provider writes")
	}
}
