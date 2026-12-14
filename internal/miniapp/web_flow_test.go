package miniapp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/internal/core"
	"github.com/maksimsurmach/luxmed-watcher/internal/engine"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/ratings"
	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
	"github.com/maksimsurmach/luxmed-watcher/internal/webauth"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
)

type webFlowPortal struct {
	portal.Client
	bookings atomic.Int32
}

func (p *webFlowPortal) GetCities(context.Context) ([]model.City, error) {
	return []model.City{{ID: 1, Name: "Warszawa"}}, nil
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
		DoctorID: 7, DoctorName: "Anna Żuk", CityID: 1, CityName: "Warszawa", ServiceID: 2, ServiceName: "Konsultacja kardiologa",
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
// SQLite database. The identity and medical providers both run locally.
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
	issuer, auth, loginThroughGateway := webFlowIdentity(t, origin)
	owner, err := db.ProvisionIdentity(ctx, issuer, "owner", profile, "en")
	must(err)
	if owner.TelegramUserID != 0 {
		t.Fatal("web owner already has Telegram")
	}
	city := model.City{ID: 1, Name: "Warszawa"}
	must(db.UpsertCities(ctx, []model.City{city}))
	must(db.UpsertProcedures(ctx, city, []model.Procedure{{ID: 2, Name: "Konsultacja kardiologa"}}))
	crypt, err := security.NewCryptor(make([]byte, 32))
	must(err)
	must(db.SaveDoctorProfile(ctx, "ZnanyLekarz", "anna-zuk", `{"Name":"anna żuk","City":"warszawa","Specialty":"kardiolog","Score":4.8,"Reviews":57}`, time.Now().Add(time.Hour)))
	provider := &webFlowPortal{}
	opts := engine.Options{Ratings: ratings.New(ctx, db, nil), Config: engine.Config{MinimumInterval: time.Minute, Factory: func(bool) portal.Client { return provider }}}
	host, err := engine.Open(ctx, db, crypt, opts)
	must(err)
	defer host.Close()
	e := core.Attach(host, opts.Browsers, nil)
	pub, priv, err := ed25519.GenerateKey(nil)
	must(err)
	d := &dashboard{
		db: db, personal: db, key: pub, sessions: newSessions(), runner: host.Runner,
		saveLogin: host.Runner.SaveCredentialsForAttempt, checkAccount: host.Runner.CheckBrowserSession,
		browsers: viewer.Profiles{profile: &luxmed.Browser{}},
		cfg: DashboardConfig{Ratings: host.Ratings, Origin: origin, BotID: botID, WebAuth: auth, MinimumInterval: time.Minute, DefaultInterval: 5 * time.Minute,
			Engine: e, IsPrimary: db.IsPrimaryIdentity, ResolveIdentity: db.ResolveIdentity,
			ProfileKey: func(u model.User) int64 { return u.ProfileKey }},
	}
	_, wrap, err := NewEmbedded(Config{Origin: origin, BotID: botID, WebAuth: true,
		Workers: map[int64]viewer.Route{profile: {}}}, os.DirFS("../../tools/miniapp/web"), fstest.MapFS{},
		func(http.ResponseWriter, *http.Request, int64) { t.Error("unexpected viewer") })
	must(err)
	gateway := httptest.NewServer(wrap(d.handler()))
	defer gateway.Close()
	sessionCookie := loginThroughGateway(gateway.URL)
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
			req.AddCookie(sessionCookie)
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
	if history.Slots[0].Rating != nil {
		t.Fatal("rating shown before opt-in")
	}
	post(true, "settings", map[string]any{"Locale": "en", "CityID": 1, "Ratings": map[string]bool{"Enabled": true, "ZnanyLekarz": true}}, http.StatusNoContent, nil)
	web("history", nil, &history)
	if len(history.Slots) != 1 || history.Slots[0].Rating == nil || history.Slots[0].Rating.Score != 4.8 {
		t.Fatal("web session missing cached doctor rating")
	}
	session, err := e.Session(ctx, issuer, "owner")
	must(err)
	detail, err := session.SlotDetails(ctx, history.Slots[0].ID)
	must(err)
	if detail.Rating == nil || *detail.Rating != *history.Slots[0].Rating {
		t.Fatal("web and embedded session disagree on rating")
	}
	var schedule scheduleResponse
	web("schedule", nil, &schedule)
	if schedule.SelectedWatchID != watch.ID || schedule.TotalUnique != 1 || len(schedule.Slots) != 1 ||
		schedule.Slots[0].ID != history.Slots[0].ID || schedule.Slots[0].Rating == nil || *schedule.Slots[0].Rating != *detail.Rating {
		t.Fatal("schedule disagrees with legacy history or consented slot details")
	}
	if os.Getenv("WATCHER_BROWSER_TEST") == "1" {
		// Browser sees the configured HTTPS origin. All requests stay on this test server.
		cmd := exec.CommandContext(ctx, "node", "../../tools/miniapp/go-dashboard.mjs", gateway.URL, origin)
		cmd.Stdin = bytes.NewBufferString(sessionCookie.String())
		cmd.Stderr = os.Stderr
		must(cmd.Run())
	}
	var visit model.Booking
	web("book", map[string]int64{"ID": history.Slots[0].ID}, &visit)
	var recovered model.Booking
	web("booking-status", map[string]int64{"ID": history.Slots[0].ID}, &recovered)
	if recovered.ID != visit.ID || recovered.Status != "confirmed" {
		t.Fatal("failed to reconcile committed visit")
	}
	if visit.Status != "confirmed" || visit.WatchID != watch.ID || visit.ID <= 0 {
		t.Fatal("missing confirmed booking")
	}
	web("schedule", nil, &schedule)
	if schedule.TotalUnique != 0 || len(schedule.Slots) != 0 {
		t.Fatal("booked time remains available in schedule")
	}
	var linkedAfterBooking struct{ Linked *dashboardHistory }
	web("history", map[string]any{"Day": detail.DateTime.In(model.Location()).Format(time.DateOnly), "SlotID": detail.ID}, &linkedAfterBooking)
	if linkedAfterBooking.Linked != nil {
		t.Fatal("notification still offers a booked time")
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
	var linked struct{ Ratings model.RatingSettings }
	post(false, "load", nil, http.StatusOK, &linked)
	if !linked.Ratings.UsesZnanyLekarz() {
		t.Fatal("linked client lost rating consent")
	}
	post(false, "settings", map[string]any{"Locale": "en", "CityID": 1, "Ratings": map[string]bool{"ZnanyLekarz": false}}, http.StatusNoContent, nil)
	prefs, err := session.GetPreferences(ctx)
	must(err)
	if !prefs.Ratings.Enabled || prefs.Ratings.ZnanyLekarz {
		t.Fatal("linked switch did not propagate")
	}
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

// webFlowIdentity runs discovery, JWKS and a PKCE token exchange on loopback.
// The browser follows the login and callback through the real gateway.
func webFlowIdentity(t *testing.T, origin string) (string, *webauth.Service, func(string) *http.Cookie) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	challenge := make(chan url.Values, 1)
	mux := http.NewServeMux()
	idp := httptest.NewTLSServer(mux)
	t.Cleanup(idp.Close)
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":%q,"token_endpoint":%q,"jwks_uri":%q,"code_challenge_methods_supported":["S256"]}`,
			idp.URL, idp.URL+"/authorize", idp.URL+"/token", idp.URL+"/jwks")
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"keys":[{"kid":"k","kty":"RSA","alg":"RS256","use":"sig","n":%q,"e":%q}]}`, b64(key.N.Bytes()), b64(big.NewInt(int64(key.E)).Bytes()))
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		var params url.Values
		select {
		case params = <-challenge:
		default:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		hash := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		if r.PostFormValue("code") != "fixture" || r.PostFormValue("client_id") != "test" || params.Get("code_challenge") != b64(hash[:]) || params.Get("nonce") == "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		now := time.Now()
		claims, _ := json.Marshal(map[string]any{"iss": idp.URL, "sub": "owner", "aud": "test", "iat": now.Unix(), "exp": now.Add(time.Minute).Unix(), "nonce": params.Get("nonce")})
		body := b64([]byte(`{"alg":"RS256","kid":"k"}`)) + "." + b64(claims)
		sum := sha256.Sum256([]byte(body))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"id_token": body + "." + b64(sig), "token_type": "Bearer", "access_token": "fixture"})
	})
	auth, err := webauth.New(webauth.Config{Issuer: idp.URL, ClientID: "test", Origin: origin, SessionKey: []byte(rand.Text() + rand.Text()), HTTPClient: idp.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return idp.URL, auth, func(gateway string) *http.Cookie {
		t.Helper()
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		redirect := func(path string, status int, cookies []*http.Cookie) *http.Response {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, gateway+dashboardPrefix+"web/"+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, cookie := range cookies {
				req.AddCookie(cookie)
			}
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != status {
				t.Fatalf("OIDC redirect status %d, want %d", res.StatusCode, status)
			}
			return res
		}
		start := redirect("login", http.StatusFound, nil)
		loc, err := start.Location()
		if err != nil {
			t.Fatal(err)
		}
		challenge <- loc.Query()
		done := redirect("callback?code=fixture&state="+url.QueryEscape(loc.Query().Get("state")), http.StatusSeeOther, start.Cookies())
		for _, c := range done.Cookies() {
			if c.Name == webauth.SessionCookie && c.Value != "" {
				return c
			}
		}
		t.Fatal("no session after OIDC callback")
		return nil
	}
}
