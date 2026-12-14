// Package webauth signs browser users in with an OpenID Connect provider
// (authorization code flow with PKCE) and keeps the result in an AES-GCM sealed
// session cookie. Access and refresh tokens are never stored.
package webauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// SessionCookie holds the sealed {iss, sub, iat, exp} of a signed-in user.
	SessionCookie = "__Host-luxmed_web"
	// stateCookie holds the sealed {state, nonce, PKCE verifier} of a login in progress.
	stateCookie = "__Host-luxmed_oidc"

	callbackPath      = "/api/dashboard/web/callback"
	stateLifetime     = 10 * time.Minute
	defaultSessionTTL = 12 * time.Hour
	defaultAfterLogin = "/app"
	maxIssuerLength   = 1024
)

// Identity is the signed-in user carried by a valid session cookie.
type Identity struct {
	Issuer  string
	Subject string
	Expires time.Time
}

// Config configures a Service. See New for defaults and validation.
type Config struct {
	Issuer, ClientID, ClientSecret string
	// Scopes defaults to ["openid"] and must include openid.
	Scopes []string
	// Origin is the public origin, e.g. https://luxmed.example. The redirect URI
	// is Origin + "/api/dashboard/web/callback".
	Origin string
	// SessionKey seals cookies; at least 32 bytes.
	SessionKey []byte
	// SessionTTL defaults to 12h.
	SessionTTL time.Duration
	// AfterLogin is the local path users land on after sign-in; defaults to "/app".
	AfterLogin string
	// Allow optionally authorizes a verified identity; a non-nil error makes the
	// callback answer 403 without creating a session.
	Allow func(ctx context.Context, issuer, subject string) error
	// HTTPClient defaults to a client with a 10s timeout that follows no redirects.
	HTTPClient *http.Client
	// Now overrides the clock in tests.
	Now func() time.Time
}

// Service implements the login, callback and logout endpoints.
type Service struct {
	issuer, clientID, clientSecret string
	scope                          string
	origin, redirectURI            string
	afterLogin                     string
	ttl                            time.Duration
	allow                          func(ctx context.Context, issuer, subject string) error
	client                         *http.Client
	clock                          func() time.Time
	sessions, states               sealer
	keyRefresh                     time.Duration

	mu             sync.Mutex
	provider       *providerMetadata
	retryDiscovery time.Time

	// Single process ownership makes this the authoritative session list.
	// Store only cookie digests and expiry. Restart invalidates old logins.
	sessionsMu sync.Mutex
	generation string
	active     map[[32]byte]int64

	keysMu      sync.Mutex
	keys        []verificationKey
	keysFetched time.Time
}

// New validates cfg and returns a Service. Provider discovery happens lazily on
// the first login.
func New(cfg Config) (*Service, error) {
	if _, ok := baseURL(cfg.Issuer); !ok || len(cfg.Issuer) > maxIssuerLength {
		return nil, errors.New("webauth: issuer must be an https URL (http only for loopback hosts)")
	}
	if cfg.ClientID == "" {
		return nil, errors.New("webauth: client ID is required")
	}
	origin, ok := baseURL(cfg.Origin)
	if !ok || (origin.Path != "" && origin.Path != "/") {
		return nil, errors.New("webauth: origin must be an https origin (http only for loopback hosts)")
	}
	scopes := cfg.Scopes
	if len(scopes) == 0 {
		scopes = []string{"openid"}
	}
	for _, scope := range scopes {
		if scope == "" || strings.ContainsAny(scope, " \t\r\n\"\\") {
			return nil, fmt.Errorf("webauth: invalid scope %q", scope)
		}
	}
	if !slices.Contains(scopes, "openid") {
		return nil, errors.New("webauth: scopes must include openid")
	}
	if len(cfg.SessionKey) < 32 {
		return nil, errors.New("webauth: session key must be at least 32 bytes")
	}
	ttl := cfg.SessionTTL
	if ttl == 0 {
		ttl = defaultSessionTTL
	}
	if ttl < time.Minute {
		return nil, errors.New("webauth: session TTL must be at least one minute")
	}
	after := cfg.AfterLogin
	if after == "" {
		after = defaultAfterLogin
	}
	if !localPath(after) {
		return nil, errors.New("webauth: AfterLogin must be a local path")
	}
	sessions, err := newSealer(cfg.SessionKey, "session")
	if err != nil {
		return nil, err
	}
	states, err := newSealer(cfg.SessionKey, "oidc-state")
	if err != nil {
		return nil, err
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	clock := cfg.Now
	if clock == nil {
		clock = time.Now
	}
	originText := strings.ToLower(origin.Scheme + "://" + origin.Host)
	return &Service{
		generation:   randomToken(),
		issuer:       cfg.Issuer,
		clientID:     cfg.ClientID,
		clientSecret: cfg.ClientSecret,
		scope:        strings.Join(scopes, " "),
		origin:       originText,
		redirectURI:  originText + callbackPath,
		afterLogin:   after,
		ttl:          ttl,
		allow:        cfg.Allow,
		client:       client,
		clock:        clock,
		sessions:     sessions,
		states:       states,
		keyRefresh:   defaultKeyRefresh,
	}, nil
}

// EnabledFromEnv reports whether web sign-in is configured, without reading secrets.
func EnabledFromEnv() bool {
	return strings.TrimSpace(os.Getenv("LUXMED_WEB_OIDC_ISSUER")) != ""
}

// FromEnv builds a Service from LUXMED_WEB_* variables. It returns nil, nil
// when LUXMED_WEB_OIDC_ISSUER is empty and an error for partial configuration.
func FromEnv(origin string) (*Service, error) {
	issuer := strings.TrimSpace(os.Getenv("LUXMED_WEB_OIDC_ISSUER"))
	if issuer == "" {
		return nil, nil
	}
	cfg := Config{
		Issuer:       issuer,
		ClientID:     strings.TrimSpace(os.Getenv("LUXMED_WEB_OIDC_CLIENT_ID")),
		ClientSecret: strings.TrimSpace(os.Getenv("LUXMED_WEB_OIDC_CLIENT_SECRET")),
		Origin:       origin,
	}
	if cfg.ClientID == "" {
		return nil, errors.New("webauth: LUXMED_WEB_OIDC_CLIENT_ID is required when LUXMED_WEB_OIDC_ISSUER is set")
	}
	if file := strings.TrimSpace(os.Getenv("LUXMED_WEB_OIDC_CLIENT_SECRET_FILE")); file != "" {
		if cfg.ClientSecret != "" {
			return nil, errors.New("webauth: set only one of LUXMED_WEB_OIDC_CLIENT_SECRET and LUXMED_WEB_OIDC_CLIENT_SECRET_FILE")
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("webauth: read LUXMED_WEB_OIDC_CLIENT_SECRET_FILE: %w", err)
		}
		if cfg.ClientSecret = strings.TrimSpace(string(data)); cfg.ClientSecret == "" {
			return nil, errors.New("webauth: LUXMED_WEB_OIDC_CLIENT_SECRET_FILE is empty")
		}
	}
	cfg.Scopes = strings.FieldsFunc(os.Getenv("LUXMED_WEB_OIDC_SCOPES"), func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	})
	rawKey := strings.TrimSpace(os.Getenv("LUXMED_WEB_SESSION_KEY"))
	if rawKey == "" {
		return nil, errors.New("webauth: LUXMED_WEB_SESSION_KEY is required when LUXMED_WEB_OIDC_ISSUER is set")
	}
	key, ok := decodeSecret(rawKey)
	if !ok || len(key) < 32 {
		return nil, errors.New("webauth: LUXMED_WEB_SESSION_KEY must be base64 or hex encoding at least 32 bytes")
	}
	cfg.SessionKey = key
	if raw := strings.TrimSpace(os.Getenv("LUXMED_WEB_SESSION_TTL")); raw != "" {
		ttl, err := time.ParseDuration(raw)
		if err != nil || ttl <= 0 {
			return nil, errors.New("webauth: LUXMED_WEB_SESSION_TTL must be a positive Go duration")
		}
		cfg.SessionTTL = ttl
	}
	return New(cfg)
}

// decodeSecret accepts hex (tried first when the text is valid hex) and the
// standard or URL base64 alphabets, padded or not.
func decodeSecret(text string) ([]byte, bool) {
	if b, err := hex.DecodeString(text); err == nil {
		return b, true
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(text); err == nil {
			return b, true
		}
	}
	return nil, false
}

// Origin returns the configured public origin.
func (s *Service) Origin() string { return s.origin }

func (s *Service) now() time.Time { return s.clock() }

type loginState struct {
	Generation string   `json:"g"`
	Previous   [32]byte `json:"previous"`
	State      string   `json:"s"`
	Nonce      string   `json:"n"`
	Verifier   string   `json:"v"`
	Expires    int64    `json:"e"`
}

type sessionClaims struct {
	Issuer   string `json:"iss"`
	Subject  string `json:"sub"`
	IssuedAt int64  `json:"iat"`
	Expires  int64  `json:"exp"`
}

// Login starts the authorization code flow.
func (s *Service) Login(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		fail(w, http.StatusMethodNotAllowed)
		return
	}
	s.sessionsMu.Lock()
	generation := s.generation
	s.sessionsMu.Unlock()
	provider, err := s.discover(r.Context())
	if err != nil {
		log.Printf("webauth: login: %v", err)
		fail(w, http.StatusBadGateway)
		return
	}
	target, err := url.Parse(provider.AuthorizationEndpoint)
	if err != nil {
		fail(w, http.StatusBadGateway)
		return
	}
	st := loginState{Generation: generation, State: randomToken(), Nonce: randomToken(), Verifier: randomToken(), Expires: s.now().Add(stateLifetime).Unix()}
	if old, err := r.Cookie(SessionCookie); err == nil {
		st.Previous = sha256.Sum256([]byte(old.Value))
	}
	sealed, err := s.states.seal(stateCookie, st)
	if err != nil {
		fail(w, http.StatusInternalServerError)
		return
	}
	challenge := sha256.Sum256([]byte(st.Verifier))
	q := target.Query()
	q.Set("response_type", "code")
	q.Set("client_id", s.clientID)
	q.Set("redirect_uri", s.redirectURI)
	q.Set("scope", s.scope)
	q.Set("state", st.State)
	q.Set("nonce", st.Nonce)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(challenge[:]))
	q.Set("code_challenge_method", "S256")
	target.RawQuery = q.Encode()
	http.SetCookie(w, &http.Cookie{
		Name: stateCookie, Value: sealed, Path: "/", MaxAge: int(stateLifetime / time.Second),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, target.String(), http.StatusFound)
}

// Callback completes the authorization code flow and creates the session.
func (s *Service) Callback(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		fail(w, http.StatusMethodNotAllowed)
		return
	}
	cookie, err := r.Cookie(stateCookie)
	if err != nil {
		fail(w, http.StatusBadRequest)
		return
	}
	// The state is single use whatever the outcome.
	expireCookie(w, stateCookie, http.SameSiteLaxMode)
	var st loginState
	s.sessionsMu.Lock()
	generation := s.generation
	s.sessionsMu.Unlock()
	q := r.URL.Query()
	if !s.states.open(stateCookie, cookie.Value, &st) || st.Generation != generation || st.State == "" ||
		s.now().Unix() >= st.Expires ||
		subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(st.State)) != 1 {
		fail(w, http.StatusBadRequest)
		return
	}
	if q.Get("error") != "" {
		fail(w, http.StatusForbidden)
		return
	}
	code := q.Get("code")
	if code == "" {
		fail(w, http.StatusBadRequest)
		return
	}
	provider, err := s.discover(r.Context())
	if err != nil {
		log.Printf("webauth: callback: %v", err)
		fail(w, http.StatusBadGateway)
		return
	}
	rawToken, err := s.exchange(r.Context(), provider, code, st.Verifier)
	if err != nil {
		log.Printf("webauth: callback: token exchange failed: %v", err)
		fail(w, http.StatusBadGateway)
		return
	}
	claims, err := s.verifyIDToken(r.Context(), provider, rawToken, st.Nonce)
	if err != nil {
		log.Printf("webauth: callback: %v", err)
		fail(w, http.StatusForbidden)
		return
	}
	if s.allow != nil {
		if err := s.allow(r.Context(), claims.Issuer, claims.Subject); err != nil {
			fail(w, http.StatusForbidden)
			return
		}
	}
	now := s.now()
	expires := now.Add(s.ttl)
	sealed, err := s.sessions.seal(SessionCookie, sessionClaims{
		Issuer: claims.Issuer, Subject: claims.Subject, IssuedAt: now.Unix(), Expires: expires.Unix(),
	})
	if err != nil || len(sealed) > maxCookieSize {
		fail(w, http.StatusInternalServerError)
		return
	}
	if !s.register(st, sealed, now.Unix(), expires.Unix()) {
		fail(w, http.StatusServiceUnavailable)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookie, Value: sealed, Path: "/", MaxAge: int(s.ttl / time.Second), Expires: expires,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, s.afterLogin, http.StatusSeeOther)
}

func (s *Service) register(st loginState, token string, now, expires int64) bool {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	// A callback started before a disable must not create a new session after re-enable.
	if st.Generation != s.generation {
		return false
	}
	if s.active == nil {
		s.active = make(map[[32]byte]int64)
	}
	for id, end := range s.active {
		if end <= now {
			delete(s.active, id)
		}
	}
	delete(s.active, st.Previous)
	if len(s.active) >= 4096 {
		return false
	}
	s.active[sha256.Sum256([]byte(token))] = expires
	return true
}

// Logout clears the session. Only same-origin POST requests are accepted.
func (s *Service) Logout(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		fail(w, http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Origin") != s.origin {
		fail(w, http.StatusForbidden)
		return
	}
	if cookie, err := r.Cookie(SessionCookie); err == nil {
		s.sessionsMu.Lock()
		delete(s.active, sha256.Sum256([]byte(cookie.Value)))
		s.sessionsMu.Unlock()
	}
	expireCookie(w, SessionCookie, http.SameSiteStrictMode)
	w.WriteHeader(http.StatusNoContent)
}

// Identity returns the user of a valid, unexpired session cookie issued for the
// configured issuer.
func (s *Service) Identity(r *http.Request) (Identity, bool) {
	cookie, err := r.Cookie(SessionCookie)
	if err != nil {
		return Identity{}, false
	}
	s.sessionsMu.Lock()
	expiry, active := s.active[sha256.Sum256([]byte(cookie.Value))]
	s.sessionsMu.Unlock()
	if !active || expiry <= s.now().Unix() {
		return Identity{}, false
	}
	var claims sessionClaims
	if !s.sessions.open(SessionCookie, cookie.Value, &claims) ||
		claims.Issuer != s.issuer || claims.Subject == "" ||
		s.now().Unix() >= claims.Expires {
		return Identity{}, false
	}
	return Identity{Issuer: claims.Issuer, Subject: claims.Subject, Expires: time.Unix(claims.Expires, 0)}, true
}

func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

func fail(w http.ResponseWriter, status int) {
	http.Error(w, http.StatusText(status), status)
}

func expireCookie(w http.ResponseWriter, name string, site http.SameSite) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(0, 0),
		HttpOnly: true, Secure: true, SameSite: site,
	})
}

func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// baseURL parses an https URL, or an http URL whose host is loopback.
func baseURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, false
	}
	switch u.Scheme {
	case "https":
		return u, true
	case "http":
		return u, loopbackHost(u.Hostname())
	}
	return nil, false
}

func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func localPath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, "/\\") || strings.ContainsAny(p, "\r\n") {
		return false
	}
	u, err := url.Parse(p)
	return err == nil && u.Scheme == "" && u.Host == ""
}

// RevokeAll ends active logins when the operator disables web access.
func (s *Service) RevokeAll() {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	s.generation = randomToken()
	clear(s.active)
}
