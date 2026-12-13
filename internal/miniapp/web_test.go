package miniapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
	"github.com/maksimsurmach/luxmed-watcher/internal/webauth"
)

const webIssuer = "https://idp.example"

// fakeWeb trusts the session cookie value as the subject.
type fakeWeb struct{}

func (fakeWeb) Login(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, webIssuer+"/authorize", http.StatusFound)
}
func (fakeWeb) Callback(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusSeeOther) }
func (fakeWeb) Logout(w http.ResponseWriter, _ *http.Request)   { w.WriteHeader(http.StatusNoContent) }
func (fakeWeb) Identity(r *http.Request) (webauth.Identity, bool) {
	cookie, err := r.Cookie(webauth.SessionCookie)
	if err != nil {
		return webauth.Identity{}, false
	}
	return webauth.Identity{Issuer: webIssuer, Subject: cookie.Value, Expires: time.Now().Add(time.Hour)}, true
}

func TestDashboardWebSessionUsesResolvedIdentityAndProfile(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "database.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	owner, err := db.UpsertTelegramUser(ctx, domain.User{
		TelegramUserID: 24, TelegramChatID: 24, Status: domain.UserStatusActive, Role: domain.UserRoleAdmin, Locale: "en",
	})
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://app.example"
	const profile = 777
	ticket := strings.Repeat("ab", 32)
	var connected []int64
	d := &dashboard{db: db, personal: db, sessions: newSessions(), browsers: viewer.Profiles{profile: &luxmed.Browser{}},
		cfg: DashboardConfig{
			Origin: origin, MinimumInterval: 2 * time.Minute, WebAuth: fakeWeb{},
			ResolveIdentity: func(_ context.Context, issuer, subject string) (domain.User, error) {
				switch {
				case issuer != webIssuer:
					t.Errorf("issuer = %q", issuer)
				case subject == "owner" || subject == "second-login":
					return owner, nil
				case subject == "broken":
					return domain.User{}, errors.New("database down")
				}
				return domain.User{}, fmt.Errorf("lookup: %w", ErrUnknownIdentity)
			},
			ProfileKey: func(domain.User) int64 { return profile },
		}}
	d.connect = func(_ context.Context, id int64) (string, error) {
		connected = append(connected, id)
		return origin + "/?ticket=" + ticket, nil
	}
	handler := d.handler()
	var binding string
	request := func(method, action, subject string, want int, edit func(*http.Request)) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, dashboardPrefix+action, strings.NewReader("{}"))
		req.Header.Set("Origin", origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Content-Type", "application/json")
		if subject != "" {
			req.AddCookie(&http.Cookie{Name: webauth.SessionCookie, Value: subject})
		}
		if binding != "" && action != "web/session" && subject != "" {
			req.Header.Set(webBindingHeader, binding)
		}
		if edit != nil {
			edit(req)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s %s status = %d, want %d. Body %s", method, action, res.Code, want, res.Body)
		}
		return res
	}

	getBinding := func(res *httptest.ResponseRecorder) string {
		t.Helper()
		var result struct{ Binding string }
		if json.Unmarshal(res.Body.Bytes(), &result) != nil || len(result.Binding) != 64 {
			t.Fatalf("missing binding: %s", res.Body)
		}
		return result.Binding
	}
	request(http.MethodPost, "load", "owner", http.StatusUnauthorized, nil)
	binding = getBinding(request(http.MethodPost, "web/session", "owner", http.StatusOK, nil))
	for _, action := range []string{"load", "credentials", "connect", "watch", "web/logout", "viewer-access"} {
		request(http.MethodPost, action, "second-login", http.StatusUnauthorized, nil)
	}
	request(http.MethodPost, "web/session", "second-login", http.StatusUnauthorized, func(r *http.Request) { r.Header.Set(webBindingHeader, binding) })
	owner.ID++
	request(http.MethodPost, "credentials", "owner", http.StatusUnauthorized, nil)
	owner.ID--

	request(http.MethodPost, "web/session", "", http.StatusUnauthorized, nil)
	denied := getBinding(request(http.MethodPost, "web/session", "stranger", http.StatusForbidden, nil))
	request(http.MethodPost, "web/logout", "stranger", http.StatusUnauthorized, nil)
	request(http.MethodPost, "web/logout", "stranger", http.StatusNoContent, func(r *http.Request) { r.Header.Set(webBindingHeader, denied) })
	request(http.MethodPost, "web/session", "broken", http.StatusServiceUnavailable, nil)
	request(http.MethodPost, "load", "owner", http.StatusUnauthorized, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") })
	request(http.MethodPost, "load", "owner", http.StatusUnauthorized, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") })
	request(http.MethodPost, "load", "owner", http.StatusOK, nil)
	request(http.MethodGet, "web/login", "", http.StatusFound, nil)
	request(http.MethodPost, "web/logout", "owner", http.StatusNoContent, nil)

	res := request(http.MethodPost, "viewer-access", "owner", http.StatusOK, nil)
	var access struct{ Profile int64 }
	if json.Unmarshal(res.Body.Bytes(), &access) != nil || access.Profile != profile {
		t.Fatalf("viewer-access = %s", res.Body)
	}

	res = request(http.MethodPost, "resume-viewer", "owner", http.StatusOK, nil)
	var link map[string]string
	if json.Unmarshal(res.Body.Bytes(), &link) != nil || link["ticket"] != ticket || strings.Contains(link["url"], ticket) {
		t.Fatalf("resume-viewer = %s", res.Body)
	}
	if len(connected) != 1 || connected[0] != profile {
		t.Fatalf("viewer links were issued for %v, want profile %d", connected, profile)
	}

	// The Telegram bearer path keeps working and also uses the profile key.
	token := d.sessions.issue(owner.TelegramUserID, time.Now())
	request(http.MethodPost, "load", "", http.StatusOK, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) })
	d.cfg.ProfileKey = func(domain.User) int64 { return 1 }
	request(http.MethodPost, "load", "", http.StatusForbidden, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) })
	request(http.MethodPost, "load", "owner", http.StatusUnauthorized, nil)
	request(http.MethodPost, "web/session", "owner", http.StatusForbidden, nil)
}

func TestDashboardWithoutWebAuthIgnoresCookies(t *testing.T) {
	d := &dashboard{sessions: newSessions(), cfg: DashboardConfig{Origin: "https://app.example"}}
	handler := d.handler()
	for _, path := range []string{"web/session", "load"} {
		req := httptest.NewRequest(http.MethodPost, dashboardPrefix+path, strings.NewReader("{}"))
		req.Header.Set("Origin", "https://app.example")
		req.AddCookie(&http.Cookie{Name: webauth.SessionCookie, Value: "owner"})
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code == http.StatusOK {
			t.Fatalf("%s accepted a cookie without web sign-in", path)
		}
	}
	var typed *webauth.Service
	cfg := DashboardConfig{WebAuth: typed}
	normalizeWebAuth(&cfg)
	if cfg.WebAuth != nil {
		t.Fatal("typed nil web authenticator was kept")
	}
}

func TestGatewayWebSessionExchangesTicketWithoutTelegram(t *testing.T) {
	const origin = "https://app.example"
	worker := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(worker.Close)
	route := luxmed.BrowserRoute{API: worker.URL, Viewer: worker.URL + "/vnc"}
	binding := strings.Repeat("cd", 32)
	var seenCookies []string
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenCookies = append(seenCookies, r.Method+" "+r.URL.Path+" "+r.Header.Get("Cookie"))
		switch {
		case r.URL.Path == dashboardPrefix+"viewer-access" && r.Header.Get("Origin") == origin &&
			r.Header.Get("Cookie") == webauth.SessionCookie+"=owner" && r.Header.Get(webBindingHeader) == binding:
			fmt.Fprint(w, `{"profile":12}`)
		case r.URL.Path == dashboardPrefix+"web/login":
			http.SetCookie(w, &http.Cookie{Name: "__Host-luxmed_oidc", Value: "state", Path: "/", Secure: true})
			http.Redirect(w, r, "https://idp.example/authorize", http.StatusFound)
		case r.URL.Path == dashboardPrefix+"load":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	t.Cleanup(core.Close)
	if _, err := newApp(Config{Origin: origin, ViewerOrigin: "http://localhost:18769", DashboardAPI: core.URL,
		Workers: map[int64]luxmed.BrowserRoute{12: route}}); err == nil {
		t.Fatal("gateway without a bot ID or web sign-in was accepted")
	}
	a, err := newApp(Config{Origin: origin, ViewerOrigin: "http://localhost:18769", DashboardAPI: core.URL, WebAuth: true,
		Workers: map[int64]luxmed.BrowserRoute{12: route}})
	if err != nil {
		t.Fatal(err)
	}
	public := a.public(fstest.MapFS{}, fstest.MapFS{})
	issue := httptest.NewRequest(http.MethodPost, "/ticket", nil)
	issue.SetPathValue("profile", "12")
	issued := httptest.NewRecorder()
	a.issue(issued, issue)
	var launch struct{ Ticket string }
	if issued.Code != http.StatusOK || json.Unmarshal(issued.Body.Bytes(), &launch) != nil {
		t.Fatalf("issue = %d %s", issued.Code, issued.Body)
	}
	exchange := func(cookie string, want int, proofs ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/session", strings.NewReader(`{"ticket":"`+launch.Ticket+`"}`))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		if len(proofs) > 0 {
			req.Header.Set(webBindingHeader, proofs[0])
		} else {
			req.Header.Set(webBindingHeader, binding)
		}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		res := httptest.NewRecorder()
		public.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("session status = %d, want %d", res.Code, want)
		}
		return res
	}
	exchange("", http.StatusUnauthorized)
	exchange(webauth.SessionCookie+"=owner", http.StatusUnauthorized, "")
	exchange(webauth.SessionCookie+"=owner", http.StatusForbidden, strings.Repeat("ab", 32))
	exchange(webauth.SessionCookie+"=intruder", http.StatusForbidden)
	res := exchange("tracking=1; "+webauth.SessionCookie+"=owner", http.StatusOK)
	var viewer struct{ ViewerToken, Transport string }
	if json.Unmarshal(res.Body.Bytes(), &viewer) != nil || len(viewer.ViewerToken) != 64 {
		t.Fatalf("viewer exchange = %s", res.Body)
	}
	exchange(webauth.SessionCookie+"=owner", http.StatusUnauthorized) // the launch ticket is single-use
	upgrade := httptest.NewRequest(http.MethodGet, "/vnc", nil)
	upgrade.Header.Set("Origin", origin)
	upgrade.Header.Set("Upgrade", "websocket")
	upgrade.Header.Set("Sec-WebSocket-Protocol", "binary, viewer-"+viewer.ViewerToken)
	upgrade.AddCookie(&http.Cookie{Name: webauth.SessionCookie, Value: "intruder"})
	ws := httptest.NewRecorder()
	public.ServeHTTP(ws, upgrade)
	if ws.Code != http.StatusForbidden {
		t.Fatalf("viewer accepted changed login: %d", ws.Code)
	}

	req := httptest.NewRequest(http.MethodPost, dashboardPrefix+"load", strings.NewReader("{}"))
	req.Header.Set("Cookie", "tracking=1; "+webauth.SessionCookie+"=owner")
	public.ServeHTTP(httptest.NewRecorder(), req)
	req = httptest.NewRequest(http.MethodGet, dashboardPrefix+"web/login", nil)
	login := httptest.NewRecorder()
	public.ServeHTTP(login, req)
	if login.Code != http.StatusFound || !strings.HasPrefix(login.Header().Get("Location"), "https://idp.example/") ||
		!strings.Contains(login.Header().Get("Set-Cookie"), "__Host-luxmed_oidc=") {
		t.Fatalf("login proxy = %d %v", login.Code, login.Header())
	}
	for _, seen := range seenCookies {
		if strings.Contains(seen, "tracking") {
			t.Fatalf("gateway forwarded an unrelated cookie: %s", seen)
		}
	}
	if !strings.Contains(strings.Join(seenCookies, "\n"), "POST "+dashboardPrefix+"load "+webauth.SessionCookie+"=owner") {
		t.Fatalf("dashboard proxy did not forward the session cookie: %v", seenCookies)
	}
}

func TestWebViewerStopsOnRevocation(t *testing.T) {
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer core.Close()
	a := &app{client: core.Client(), config: Config{DashboardAPI: core.URL}}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go a.guardViewer(ctx, stop, "session", viewerProof{binding: "proof"}, &worker{}, time.Millisecond)
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("revocation left viewer active")
	}
}
