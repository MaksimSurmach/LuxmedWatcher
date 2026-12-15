package webauth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testClientID = "luxmed-web"
	testSecret   = "s3cret/+&"
	testOrigin   = "https://luxmed.example"
	testCode     = "auth-code-123"
)

var (
	keysOnce         sync.Once
	rsaKey, otherRSA *rsa.PrivateKey
	ecKey            *ecdsa.PrivateKey
)

var testSessionSecret = []byte("0123456789abcdef0123456789abcdef")

func testKeys(t *testing.T) {
	t.Helper()
	keysOnce.Do(func() {
		var err error
		if rsaKey, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		if otherRSA, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		if ecKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			panic(err)
		}
	})
}

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeIdP is a minimal OpenID provider: discovery, JWKS and token endpoint.
type fakeIdP struct {
	t     *testing.T
	srv   *httptest.Server
	clock *testClock

	mu        sync.Mutex
	published map[string]crypto.PublicKey
	signKID   string
	signKey   crypto.Signer
	// secret is the expected client secret; empty means a public client.
	secret     string
	challenge  string
	nonce      string
	mutate     func(map[string]any)
	jwksHits   int
	tokenCalls int
}

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	testKeys(t)
	f := &fakeIdP{
		t:         t,
		clock:     &testClock{t: time.Unix(1_800_000_000, 0)},
		published: map[string]crypto.PublicKey{"rsa1": &rsaKey.PublicKey, "ec1": &ecKey.PublicKey},
		signKID:   "rsa1",
		signKey:   rsaKey,
		secret:    testSecret,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		u := f.srv.URL
		fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":%q,"token_endpoint":%q,"jwks_uri":%q,"code_challenge_methods_supported":["S256"]}`,
			u, u+"/authorize?tenant=x", u+"/token", u+"/jwks")
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.jwksHits++
		var keys []map[string]string
		for kid, pub := range f.published {
			switch k := pub.(type) {
			case *rsa.PublicKey:
				keys = append(keys, map[string]string{"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256",
					"n": b64(k.N.Bytes()), "e": b64(big.NewInt(int64(k.E)).Bytes())})
			case *ecdsa.PublicKey:
				point, err := k.ECDH()
				if err != nil {
					t.Error(err)
					return
				}
				raw := point.Bytes()
				keys = append(keys, map[string]string{"kty": "EC", "kid": kid, "crv": "P-256",
					"x": b64(raw[1:33]), "y": b64(raw[33:])})
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	})
	mux.HandleFunc("POST /token", f.token)
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIdP) token(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokenCalls++
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	user, pass, basic := r.BasicAuth()
	if f.secret != "" {
		u, _ := url.QueryUnescape(user)
		p, _ := url.QueryUnescape(pass)
		if !basic || u != testClientID || p != f.secret {
			http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}
	} else if basic || r.PostForm.Get("client_id") != testClientID || r.PostForm.Has("client_secret") {
		http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
		return
	}
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("code") != testCode ||
		r.PostForm.Get("redirect_uri") != testOrigin+callbackPath || b64(sum[:]) != f.challenge {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	now := f.clock.Now()
	claims := map[string]any{
		"iss": f.srv.URL, "sub": "user-42", "aud": testClientID,
		"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "nonce": f.nonce,
	}
	if f.mutate != nil {
		f.mutate(claims)
	}
	json.NewEncoder(w).Encode(map[string]any{
		"access_token": "at", "refresh_token": "rt", "token_type": "Bearer",
		"id_token": signJWT(f.t, f.signKID, f.signKey, claims),
	})
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func signJWT(t *testing.T, kid string, key crypto.Signer, claims map[string]any) string {
	alg := "RS256"
	if _, ok := key.(*ecdsa.PrivateKey); ok {
		alg = "ES256"
	}
	header, _ := json.Marshal(map[string]string{"alg": alg, "kid": kid, "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	input := b64(header) + "." + b64(payload)
	digest := sha256.Sum256([]byte(input))
	var sig []byte
	switch k := key.(type) {
	case *rsa.PrivateKey:
		var err error
		if sig, err = rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, digest[:]); err != nil {
			t.Error(err)
		}
	case *ecdsa.PrivateKey:
		r, s, err := ecdsa.Sign(rand.Reader, k, digest[:])
		if err != nil {
			t.Error(err)
		}
		sig = make([]byte, 64)
		r.FillBytes(sig[:32])
		s.FillBytes(sig[32:])
	}
	return input + "." + b64(sig)
}

func (f *fakeIdP) service(t *testing.T, mod func(*Config)) *Service {
	t.Helper()
	cfg := Config{
		Issuer: f.srv.URL, ClientID: testClientID, ClientSecret: f.secret,
		Origin: testOrigin, SessionKey: testSessionSecret,
		HTTPClient: f.srv.Client(), Now: f.clock.Now,
	}
	if mod != nil {
		mod(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// login runs Login and registers the PKCE challenge and nonce with the IdP.
func (f *fakeIdP) login(t *testing.T, s *Service) (state string, cookie *http.Cookie) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Login(rec, httptest.NewRequest(http.MethodGet, testOrigin+"/api/dashboard/web/login", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("login status %d", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := loc.Query()
	f.mu.Lock()
	f.challenge, f.nonce = q.Get("code_challenge"), q.Get("nonce")
	f.mu.Unlock()
	cookie = findCookie(rec.Result(), stateCookie)
	if cookie == nil {
		t.Fatal("no state cookie")
	}
	return q.Get("state"), cookie
}

func callback(s *Service, query string, cookies ...*http.Cookie) *http.Response {
	req := httptest.NewRequest(http.MethodGet, testOrigin+callbackPath+"?"+query, nil)
	for _, c := range cookies {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	rec := httptest.NewRecorder()
	s.Callback(rec, req)
	return rec.Result()
}

func findCookie(res *http.Response, name string) *http.Cookie {
	for _, c := range res.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func okQuery(state string) string {
	return url.Values{"code": {testCode}, "state": {state}}.Encode()
}

func requestWith(c *http.Cookie) *http.Request {
	req := httptest.NewRequest(http.MethodGet, testOrigin+"/api/dashboard", nil)
	if c != nil {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	return req
}

func TestDisablingWebInvalidatesPendingSignIn(t *testing.T) {
	f := newFakeIdP(t)
	s := f.service(t, nil)
	state, cookie := f.login(t, s)
	s.RevokeAll()
	if res := callback(s, okQuery(state), cookie); res.StatusCode != http.StatusBadRequest || findCookie(res, SessionCookie) != nil {
		t.Fatalf("pre-disable login survived, status %d", res.StatusCode)
	}
}

func TestHappyPath(t *testing.T) {
	for _, tc := range []struct {
		name string
		kid  string
		key  func() crypto.Signer
	}{
		{"RS256", "rsa1", func() crypto.Signer { return rsaKey }},
		{"ES256", "ec1", func() crypto.Signer { return ecKey }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeIdP(t)
			f.signKID, f.signKey = tc.kid, tc.key()
			s := f.service(t, nil)

			rec := httptest.NewRecorder()
			s.Login(rec, httptest.NewRequest(http.MethodGet, testOrigin+"/login", nil))
			loc, _ := url.Parse(rec.Header().Get("Location"))
			q := loc.Query()
			for key, want := range map[string]string{
				"response_type": "code", "client_id": testClientID, "redirect_uri": testOrigin + callbackPath,
				"scope": "openid", "code_challenge_method": "S256", "tenant": "x",
			} {
				if got := q.Get(key); got != want {
					t.Errorf("authorize %s = %q, want %q", key, got, want)
				}
			}
			if q.Get("state") == "" || q.Get("nonce") == "" || len(q.Get("code_challenge")) != 43 {
				t.Errorf("authorize URL lacks state/nonce/challenge: %v", q)
			}
			sc := findCookie(rec.Result(), stateCookie)
			if sc == nil || !sc.HttpOnly || !sc.Secure || sc.Path != "/" || sc.SameSite != http.SameSiteLaxMode || sc.MaxAge != 600 {
				t.Fatalf("state cookie attributes: %+v", sc)
			}

			state, cookie := f.login(t, s)
			res := callback(s, okQuery(state), cookie)
			if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/app" {
				t.Fatalf("callback = %d %q", res.StatusCode, res.Header.Get("Location"))
			}
			if res.Header.Get("Referrer-Policy") != "no-referrer" || res.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("missing protective headers: %v", res.Header)
			}
			session := findCookie(res, SessionCookie)
			if session == nil || !session.HttpOnly || !session.Secure || session.Path != "/" ||
				session.SameSite != http.SameSiteStrictMode || session.MaxAge != 12*60*60 {
				t.Fatalf("session cookie attributes: %+v", session)
			}
			if len(session.Value) > 4000 || strings.Contains(session.Value, "user-42") {
				t.Errorf("session cookie not sealed or too large: %d", len(session.Value))
			}
			if cleared := findCookie(res, stateCookie); cleared == nil || cleared.MaxAge >= 0 {
				t.Errorf("state cookie not cleared: %+v", cleared)
			}
			id, ok := s.Identity(requestWith(session))
			if !ok || id.Subject != "user-42" || id.Issuer != f.srv.URL || !id.Expires.Equal(f.clock.Now().Add(12*time.Hour)) {
				t.Fatalf("Identity = %+v, %v", id, ok)
			}
		})
	}
}

func TestPublicClientAndCustomConfig(t *testing.T) {
	f := newFakeIdP(t)
	f.secret = ""
	s := f.service(t, func(c *Config) {
		c.Scopes = []string{"openid", "profile"}
		c.AfterLogin = "/dashboard?x=1"
		c.SessionTTL = time.Hour
	})
	state, cookie := f.login(t, s)
	res := callback(s, okQuery(state), cookie)
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/dashboard?x=1" {
		t.Fatalf("callback = %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	if c := findCookie(res, SessionCookie); c == nil || c.MaxAge != 3600 {
		t.Fatalf("session cookie %+v", c)
	}
}

func TestCallbackRejections(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(f *fakeIdP)
		query  func(state string) string
		cookie bool
		status int
		token  bool // whether the token endpoint is expected to be called
	}{
		{name: "missing state cookie", status: 400},
		{name: "wrong state", cookie: true, status: 400, query: func(string) string { return okQuery("nope") }},
		{name: "missing state param", cookie: true, status: 400, query: func(string) string { return "code=" + testCode }},
		{name: "idp error", cookie: true, status: 403, query: func(s string) string { return "error=access_denied&state=" + s }},
		{name: "missing code", cookie: true, status: 400, query: func(s string) string { return "state=" + s }},
		{name: "nonce mismatch", cookie: true, status: 403, token: true, setup: func(f *fakeIdP) {
			f.mutate = func(c map[string]any) { c["nonce"] = "other" }
		}},
		{name: "wrong audience", cookie: true, status: 403, token: true, setup: func(f *fakeIdP) {
			f.mutate = func(c map[string]any) { c["aud"] = "someone-else" }
		}},
		{name: "multiple audiences without azp", cookie: true, status: 403, token: true, setup: func(f *fakeIdP) {
			f.mutate = func(c map[string]any) { c["aud"] = []string{testClientID, "other"} }
		}},
		{name: "wrong issuer", cookie: true, status: 403, token: true, setup: func(f *fakeIdP) {
			f.mutate = func(c map[string]any) { c["iss"] = "https://evil.example" }
		}},
		{name: "expired", cookie: true, status: 403, token: true, setup: func(f *fakeIdP) {
			f.mutate = func(c map[string]any) { c["exp"] = f.clock.Now().Add(-2 * time.Minute).Unix() }
		}},
		{name: "not yet valid", cookie: true, status: 403, token: true, setup: func(f *fakeIdP) {
			f.mutate = func(c map[string]any) { c["nbf"] = f.clock.Now().Add(5 * time.Minute).Unix() }
		}},
		{name: "bad signature", cookie: true, status: 403, token: true, setup: func(f *fakeIdP) {
			f.signKey = otherRSA // same kid "rsa1", different key
		}},
		{name: "token endpoint rejects client", cookie: true, status: 502, token: true, setup: func(f *fakeIdP) {
			f.secret = "different"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeIdP(t)
			s := f.service(t, nil)
			if tc.setup != nil {
				tc.setup(f)
			}
			state, cookie := f.login(t, s)
			query := okQuery(state)
			if tc.query != nil {
				query = tc.query(state)
			}
			var cookies []*http.Cookie
			if tc.cookie {
				cookies = append(cookies, cookie)
			}
			res := callback(s, query, cookies...)
			if res.StatusCode != tc.status {
				t.Fatalf("status %d, want %d", res.StatusCode, tc.status)
			}
			if findCookie(res, SessionCookie) != nil {
				t.Fatal("session cookie set on failure")
			}
			if res.Header.Get("Referrer-Policy") != "no-referrer" || res.Header.Get("Cache-Control") != "no-store" {
				t.Error("missing protective headers")
			}
			f.mu.Lock()
			calls := f.tokenCalls
			f.mu.Unlock()
			if (calls > 0) != tc.token {
				t.Fatalf("token calls %d, expected call: %v", calls, tc.token)
			}
		})
	}
}

func TestExpiredStateCookie(t *testing.T) {
	f := newFakeIdP(t)
	s := f.service(t, nil)
	state, cookie := f.login(t, s)
	f.clock.Advance(stateLifetime)
	if res := callback(s, okQuery(state), cookie); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d", res.StatusCode)
	}
}

func TestUnknownKeyRefreshesJWKS(t *testing.T) {
	f := newFakeIdP(t)
	s := f.service(t, nil)
	state, cookie := f.login(t, s)
	if res := callback(s, okQuery(state), cookie); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("first callback %d", res.StatusCode)
	}
	// Rotate to a key the service has not seen yet.
	f.mu.Lock()
	f.published["rsa2"] = &otherRSA.PublicKey
	f.signKID, f.signKey = "rsa2", otherRSA
	f.mu.Unlock()
	f.clock.Advance(15 * time.Second)

	state, cookie = f.login(t, s)
	if res := callback(s, okQuery(state), cookie); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback after rotation %d", res.StatusCode)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.jwksHits != 2 {
		t.Fatalf("JWKS fetched %d times, want 2", f.jwksHits)
	}
}

func TestAllowErrorForbids(t *testing.T) {
	f := newFakeIdP(t)
	var gotIss, gotSub string
	s := f.service(t, func(c *Config) {
		c.Allow = func(_ context.Context, iss, sub string) error {
			gotIss, gotSub = iss, sub
			return errors.New("not linked")
		}
	})
	state, cookie := f.login(t, s)
	res := callback(s, okQuery(state), cookie)
	if res.StatusCode != http.StatusForbidden || findCookie(res, SessionCookie) != nil {
		t.Fatalf("status %d, session %v", res.StatusCode, findCookie(res, SessionCookie))
	}
	if gotIss != f.srv.URL || gotSub != "user-42" {
		t.Fatalf("Allow got %q %q", gotIss, gotSub)
	}
}

func TestIdentityRejectsBadSessions(t *testing.T) {
	f := newFakeIdP(t)
	s := f.service(t, nil)
	state, cookie := f.login(t, s)
	session := findCookie(callback(s, okQuery(state), cookie), SessionCookie)
	if session == nil {
		t.Fatal("no session")
	}
	if _, ok := s.Identity(requestWith(nil)); ok {
		t.Error("missing cookie accepted")
	}
	tampered := *session
	b := []byte(tampered.Value)
	b[len(b)/2] ^= 1
	if b[len(b)/2] == '-' || b[len(b)/2] == '_' {
		b[len(b)/2] = 'A'
	}
	tampered.Value = string(b)
	if _, ok := s.Identity(requestWith(&tampered)); ok {
		t.Error("tampered cookie accepted")
	}
	// A state cookie cannot stand in for a session cookie.
	if _, ok := s.Identity(requestWith(&http.Cookie{Name: SessionCookie, Value: cookie.Value})); ok {
		t.Error("state cookie accepted as session")
	}
	// Same key, different issuer.
	other := f.service(t, func(c *Config) { c.Issuer = "https://other.example" })
	if _, ok := other.Identity(requestWith(session)); ok {
		t.Error("session for another issuer accepted")
	}
	if _, ok := s.Identity(requestWith(session)); !ok {
		t.Fatal("valid session rejected")
	}
	f.clock.Advance(12*time.Hour + time.Second)
	if _, ok := s.Identity(requestWith(session)); ok {
		t.Error("expired session accepted")
	}
}

func TestLogout(t *testing.T) {
	f := newFakeIdP(t)
	s := f.service(t, nil)
	for _, tc := range []struct {
		method, origin string
		status         int
	}{
		{http.MethodGet, testOrigin, http.StatusMethodNotAllowed},
		{http.MethodPost, "", http.StatusForbidden},
		{http.MethodPost, "https://evil.example", http.StatusForbidden},
		{http.MethodPost, testOrigin, http.StatusNoContent},
	} {
		req := httptest.NewRequest(tc.method, testOrigin+"/api/dashboard/web/logout", nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		rec := httptest.NewRecorder()
		s.Logout(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("%s origin=%q: status %d, want %d", tc.method, tc.origin, rec.Code, tc.status)
		}
		c := findCookie(rec.Result(), SessionCookie)
		if tc.status == http.StatusNoContent {
			if c == nil || c.MaxAge >= 0 || !c.Secure || c.Path != "/" {
				t.Fatalf("session not expired: %+v", c)
			}
		} else if c != nil {
			t.Fatalf("cookie touched on rejected logout")
		}
	}
	if s.Origin() != testOrigin {
		t.Fatalf("Origin() = %q", s.Origin())
	}
}

func TestNewValidation(t *testing.T) {
	base := Config{Issuer: "https://idp.example", ClientID: "c", Origin: testOrigin, SessionKey: testSessionSecret}
	if _, err := New(base); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if _, err := New(Config{Issuer: "http://127.0.0.1:8080", ClientID: "c", Origin: "http://localhost:8080", SessionKey: testSessionSecret}); err != nil {
		t.Fatalf("loopback http rejected: %v", err)
	}
	for _, tc := range []struct {
		name string
		mod  func(*Config)
	}{
		{"http issuer", func(c *Config) { c.Issuer = "http://idp.example" }},
		{"no client", func(c *Config) { c.ClientID = "" }},
		{"short key", func(c *Config) { c.SessionKey = c.SessionKey[:31] }},
		{"no openid", func(c *Config) { c.Scopes = []string{"profile"} }},
		{"origin with path", func(c *Config) { c.Origin = testOrigin + "/app" }},
		{"http origin", func(c *Config) { c.Origin = "http://luxmed.example" }},
		{"absolute after", func(c *Config) { c.AfterLogin = "https://evil.example/" }},
		{"protocol relative", func(c *Config) { c.AfterLogin = "//evil.example/" }},
		{"backslash", func(c *Config) { c.AfterLogin = "/\\evil.example/" }},
		{"negative ttl", func(c *Config) { c.SessionTTL = -time.Hour }},
	} {
		cfg := base
		tc.mod(&cfg)
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: accepted", tc.name)
		}
	}
}

func clearEnv(t *testing.T) {
	for _, k := range []string{
		"LUXMED_WEB_OIDC_ISSUER", "LUXMED_WEB_OIDC_CLIENT_ID", "LUXMED_WEB_OIDC_CLIENT_SECRET",
		"LUXMED_WEB_OIDC_CLIENT_SECRET_FILE", "LUXMED_WEB_OIDC_SCOPES", "LUXMED_WEB_SESSION_KEY", "LUXMED_WEB_SESSION_TTL",
	} {
		t.Setenv(k, "")
	}
}

func TestFromEnv(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(testSessionSecret)

	t.Run("disabled", func(t *testing.T) {
		clearEnv(t)
		if EnabledFromEnv() {
			t.Fatal("enabled without issuer")
		}
		s, err := FromEnv(testOrigin)
		if s != nil || err != nil {
			t.Fatalf("FromEnv = %v, %v", s, err)
		}
	})
	t.Run("partial", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("LUXMED_WEB_OIDC_ISSUER", "https://idp.example")
		if !EnabledFromEnv() {
			t.Fatal("not enabled")
		}
		if _, err := FromEnv(testOrigin); err == nil {
			t.Fatal("issuer only accepted")
		}
		t.Setenv("LUXMED_WEB_OIDC_CLIENT_ID", "c")
		if _, err := FromEnv(testOrigin); err == nil {
			t.Fatal("missing session key accepted")
		}
	})
	t.Run("short key", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("LUXMED_WEB_OIDC_ISSUER", "https://idp.example")
		t.Setenv("LUXMED_WEB_OIDC_CLIENT_ID", "c")
		t.Setenv("LUXMED_WEB_SESSION_KEY", base64.StdEncoding.EncodeToString(make([]byte, 31)))
		if _, err := FromEnv(testOrigin); err == nil {
			t.Fatal("short key accepted")
		}
		t.Setenv("LUXMED_WEB_SESSION_KEY", "not base64 or hex!")
		if _, err := FromEnv(testOrigin); err == nil {
			t.Fatal("garbage key accepted")
		}
	})
	t.Run("full with secret file", func(t *testing.T) {
		clearEnv(t)
		file := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(file, []byte("file-secret\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("LUXMED_WEB_OIDC_ISSUER", "https://idp.example")
		t.Setenv("LUXMED_WEB_OIDC_CLIENT_ID", "c")
		t.Setenv("LUXMED_WEB_OIDC_CLIENT_SECRET_FILE", file)
		t.Setenv("LUXMED_WEB_OIDC_SCOPES", "openid, email profile")
		t.Setenv("LUXMED_WEB_SESSION_KEY", key)
		t.Setenv("LUXMED_WEB_SESSION_TTL", "2h")
		s, err := FromEnv(testOrigin)
		if err != nil {
			t.Fatal(err)
		}
		if s.clientSecret != "file-secret" || s.scope != "openid email profile" || s.ttl != 2*time.Hour ||
			s.redirectURI != testOrigin+callbackPath {
			t.Fatalf("parsed %q %q %v %q", s.clientSecret, s.scope, s.ttl, s.redirectURI)
		}
		t.Setenv("LUXMED_WEB_OIDC_CLIENT_SECRET", "inline")
		if _, err := FromEnv(testOrigin); err == nil {
			t.Fatal("both secret and secret file accepted")
		}
	})
	t.Run("public client hex key", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("LUXMED_WEB_OIDC_ISSUER", "https://idp.example")
		t.Setenv("LUXMED_WEB_OIDC_CLIENT_ID", "c")
		t.Setenv("LUXMED_WEB_SESSION_KEY", strings.Repeat("ab", 32))
		s, err := FromEnv(testOrigin)
		if err != nil || s.clientSecret != "" || s.scope != "openid" || s.ttl != 12*time.Hour {
			t.Fatalf("FromEnv = %+v, %v", s, err)
		}
		t.Setenv("LUXMED_WEB_SESSION_TTL", "soon")
		if _, err := FromEnv(testOrigin); err == nil {
			t.Fatal("bad TTL accepted")
		}
	})
}

func TestExpiredKeysFailClosedDuringRefreshFailure(t *testing.T) {
	f := newFakeIdP(t)
	s := f.service(t, nil)
	state, cookie := f.login(t, s)
	if res := callback(s, okQuery(state), cookie); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("initial callback: %d", res.StatusCode)
	}
	f.mu.Lock()
	clear(f.published)
	f.mu.Unlock()
	f.clock.Advance(keySetLifetime + time.Minute)
	state, cookie = f.login(t, s)
	res := callback(s, okQuery(state), cookie)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("expired keys accepted after refresh failure: %d", res.StatusCode)
	}
}

func TestLogoutRevokesCookieOnServer(t *testing.T) {
	f := newFakeIdP(t)
	s := f.service(t, nil)
	state, cookie := f.login(t, s)
	session := findCookie(callback(s, okQuery(state), cookie), SessionCookie)
	if _, ok := s.Identity(requestWith(session)); !ok {
		t.Fatal("missing initial session")
	}
	req := httptest.NewRequest(http.MethodPost, testOrigin+"/api/dashboard/web/logout", nil)
	req.AddCookie(session)
	req.Header.Set("Origin", testOrigin)
	s.Logout(httptest.NewRecorder(), req)
	if _, ok := s.Identity(requestWith(session)); ok {
		t.Fatal("logout allowed replay")
	}
}
