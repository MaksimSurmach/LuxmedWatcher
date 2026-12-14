package miniapp

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
	"github.com/maksimsurmach/luxmed-watcher/internal/webauth"
)

func TestLinkedTelegramViewerUsesOwnerProfileUntilRevocation(t *testing.T) {
	const origin = "https://app.example"
	const botID = 33
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "viewer.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	d := &dashboard{
		db: db, key: pub, sessions: newSessions(),
		cfg:      DashboardConfig{Origin: origin, BotID: botID, ProfileKey: func(u domain.User) int64 { return u.ProfileKey }},
		browsers: viewer.Profiles{80: &luxmed.Browser{}, 81: &luxmed.Browser{}},
	}
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"Authorization", "Cookie", "X-Telegram-Init-Data", webBindingHeader} {
			if r.Header.Get(name) != "" {
				t.Errorf("worker received %s", name)
			}
		}
		switch r.URL.Path {
		case "/viewer":
			fmt.Fprintf(w, `{"ticket":%q}`, strings.Repeat("a", 64))
		case "/vnc":
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"localhost:18769"}, Subprotocols: []string{"binary"}})
			if err != nil {
				return
			}
			defer c.CloseNow()
			if err := c.Write(r.Context(), websocket.MessageBinary, []byte("ready")); err == nil {
				_, _, _ = c.Read(r.Context())
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer worker.Close()
	route := luxmed.BrowserRoute{API: worker.URL, Viewer: worker.URL + "/vnc"}
	a, err := gateway(Config{
		Origin: origin, ViewerOrigin: "http://localhost:18769", BotID: botID, WebAuth: true,
		Workers: map[int64]luxmed.BrowserRoute{80: route, 81: route},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.local = d.handler().(*dashboardRoutes)
	a.key = pub
	a.viewerRecheck = 20 * time.Millisecond
	gateway := httptest.NewServer(a.public(fstest.MapFS{}, fstest.MapFS{}))
	defer gateway.Close()
	endpoint := "ws" + strings.TrimPrefix(gateway.URL, "http") + "/vnc"
	for _, tc := range []struct {
		when          string
		chat, profile int64
	}{{"before upgrade", 12, 80}, {"during stream", 13, 81}} {
		t.Run(tc.when, func(t *testing.T) {
			sub := fmt.Sprint(tc.chat)
			owner, err := db.ProvisionIdentity(ctx, "web", sub, tc.profile, "en")
			if err != nil {
				t.Fatal(err)
			}
			if err := db.StartLink(ctx, owner.ID, "web", sub, "telegram", sub, "digest"); err != nil {
				t.Fatal(err)
			}
			if err := db.AcceptLink(ctx, "telegram", sub, "digest"); err != nil {
				t.Fatal(err)
			}
			revoke := func() {
				t.Helper()
				if err := db.RevokeLink(ctx, owner.ID, "web", sub, "telegram", sub); err != nil {
					t.Fatal(err)
				}
			}
			launch := newTicket(time.Minute)
			a.workers[tc.profile].launch = launch
			redeem := func(bearer int64, status int) string {
				t.Helper()
				body, _ := json.Marshal(map[string]string{"ticket": launch.token, "initData": signTelegram(tc.chat, botID, time.Now(), priv)})
				req := httptest.NewRequest(http.MethodPost, "/api/session", strings.NewReader(string(body)))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Origin", origin)
				req.Header.Set("Authorization", "Bearer "+d.sessions.issue(bearer, time.Now()))
				res := httptest.NewRecorder()
				a.session(res, req)
				if res.Code != status {
					t.Fatalf("exchange returned %d, want %d", res.Code, status)
				}
				var view struct{ ViewerToken string }
				if status == http.StatusOK && (json.Unmarshal(res.Body.Bytes(), &view) != nil || len(view.ViewerToken) != 64) {
					t.Fatal("missing viewer token")
				}
				return view.ViewerToken
			}
			redeem(999, http.StatusForbidden)
			token := redeem(tc.chat, http.StatusOK)
			if tc.when == "before upgrade" {
				revoke()
			}
			timeout, stop := context.WithTimeout(t.Context(), 3*time.Second)
			defer stop()
			c, res, err := websocket.Dial(timeout, endpoint, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {origin}}, Subprotocols: []string{"binary", "viewer-" + token}})
			if c != nil {
				defer c.CloseNow()
			}
			if tc.when == "before upgrade" {
				if err == nil || res == nil || res.StatusCode != http.StatusForbidden {
					t.Fatalf("viewer accepted revoked login: %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if _, msg, err := c.Read(timeout); err != nil || string(msg) != "ready" {
					t.Fatalf("worker not connected: %v", err)
				}
				revoke()
				if _, _, err := c.Read(timeout); err == nil || timeout.Err() != nil {
					t.Fatalf("unlink failed to close running viewer: %v", err)
				}
			}
			redeem(tc.chat, http.StatusForbidden)
		})
	}
}

func TestMixedGatewayRequiresExplicitTelegramProfile(t *testing.T) {
	for _, tc := range []struct {
		name  string
		grant viewerGrant
		want  int
	}{
		{"missing profile", viewerGrant{Telegram: 12}, http.StatusServiceUnavailable},
		{"web only", viewerGrant{Profile: 80}, http.StatusForbidden},
		{"different login", viewerGrant{Profile: 80, Telegram: 13}, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &app{local: &dashboardRoutes{viewerProfile: func(*http.Request) (viewerGrant, int) {
				return tc.grant, http.StatusOK
			}}}
			profile, status := a.access(t.Context(), "", viewerProof{telegramID: 12, initData: "signed"})
			if profile != 0 || status != tc.want {
				t.Fatalf("profile %d, status %d", profile, status)
			}
		})
	}
}

func TestEmbeddedViewer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const origin = "https://app.example"
		const profile = 89
		var revoked atomic.Bool
		d := &dashboard{
			cfg: DashboardConfig{
				Origin: origin, WebAuth: fakeWeb{},
				ProfileKey: func(u domain.User) int64 { return u.ProfileKey },
				ResolveIdentity: func(_ context.Context, issuer, subject string) (domain.User, error) {
					if issuer != webIssuer || subject != "owner" || revoked.Load() {
						return domain.User{}, ErrUnknownIdentity
					}
					return domain.User{ID: 5, ProfileKey: profile, Role: domain.UserRoleUser, Status: domain.UserStatusActive}, nil
				},
			},
			browsers: viewer.Profiles{profile: &luxmed.Browser{}},
		}
		view := func(w http.ResponseWriter, r *http.Request, id int64) {
			if id != profile || r.Header.Get("Sec-WebSocket-Protocol") != "binary" || r.Header.Get("Origin") != origin {
				t.Fatal("wrong viewer profile or protocol")
			}
			for _, name := range []string{"Cookie", "Authorization", webBindingHeader, "X-Telegram-Init-Data", "X-Other"} {
				if r.Header.Get(name) != "" {
					t.Errorf("unexpected viewer header %s", name)
				}
			}
			revoked.Store(true)
			select {
			case <-r.Context().Done():
				w.WriteHeader(http.StatusSwitchingProtocols)
			case <-time.After(15 * time.Second):
				t.Fatal("viewer remained active after revocation")
			}
		}
		client, wrap, err := NewEmbedded(Config{
			Origin: origin, WebAuth: true, Workers: map[int64]viewer.Route{profile: {}, 90: {}},
		}, fstest.MapFS{}, fstest.MapFS{}, view)
		if err != nil {
			t.Fatal(err)
		}
		handler := wrap(d.handler())
		send := func(req *http.Request, subject string, status int) *httptest.ResponseRecorder {
			t.Helper()
			req.Header.Set("Origin", origin)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Cookie", "unrelated=secret; "+webauth.SessionCookie+"="+subject)
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != status {
				t.Fatalf("%s status=%d, want %d", req.URL.Path, res.Code, status)
			}
			return res
		}
		for _, path := range []string{"/ticket/89", "/v1/workspace", dashboardPrefix + "viewer-access"} {
			send(httptest.NewRequest("POST", path, nil), "owner", http.StatusNotFound)
		}
		login := send(httptest.NewRequest("POST", dashboardPrefix+"web/session", nil), "owner", http.StatusOK)
		var session struct{ Binding string }
		if json.Unmarshal(login.Body.Bytes(), &session) != nil || len(session.Binding) != 64 {
			t.Fatal("missing web binding")
		}
		link, err := client.Link(t.Context(), profile)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		exchange := func(subject string, status int) string {
			req := httptest.NewRequest("POST", "/api/session", strings.NewReader(`{"ticket":"`+u.Query().Get("ticket")+`"}`))
			req.Header.Set(webBindingHeader, session.Binding)
			res := send(req, subject, status)
			var result struct{ ViewerToken, Transport string }
			if status == http.StatusOK && (json.Unmarshal(res.Body.Bytes(), &result) != nil || result.Transport != "cdp" || len(result.ViewerToken) != 64) {
				t.Fatal("missing single-use CDP token")
			}
			return result.ViewerToken
		}
		exchange("other", http.StatusUnauthorized)
		token := exchange("owner", http.StatusOK)
		exchange("owner", http.StatusUnauthorized)
		ws := httptest.NewRequest("GET", "/vnc", nil)
		ws.Header.Set("Upgrade", "websocket")
		ws.Header.Set("Sec-WebSocket-Protocol", "binary, viewer-"+token)
		for _, name := range []string{"Authorization", webBindingHeader, "X-Telegram-Init-Data", "X-Other"} {
			ws.Header.Set(name, "private")
		}
		send(ws, "owner", http.StatusSwitchingProtocols)
		send(ws, "owner", http.StatusForbidden)
	})
}
