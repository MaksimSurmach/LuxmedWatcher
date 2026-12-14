package miniapp

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
)

type Config struct {
	// Lifetime is nil in statically configured gateways. Otherwise a nil
	// result means the named transport is disabled.
	Lifetime             func(string) context.Context
	BrowserOff           bool
	Origin, ViewerOrigin string
	WorkerKey            string
	BotID                int64
	// Workers are keyed by browser profile (the Telegram ID for Telegram-only installs).
	Workers map[int64]viewer.Route
	// WebAuth forwards the web session cookie to the dashboard and accepts
	// viewer exchanges without Telegram init data. BotID becomes optional.
	WebAuth bool
}

type ticket struct {
	lifetime context.Context
	token    string
	expires  time.Time
}

func (t ticket) valid(token string) bool {
	return (t.lifetime == nil || t.lifetime.Err() == nil) && t.token != "" && time.Now().Before(t.expires) &&
		subtle.ConstantTimeCompare([]byte(t.token), []byte(token)) == 1
}

func newTicket(ttl time.Duration) ticket {
	var nonce [32]byte
	rand.Read(nonce[:])
	return ticket{token: hex.EncodeToString(nonce[:]), expires: time.Now().Add(ttl)}
}

// viewerProof stays in gateway memory between exchange and upgrade.
// Only the dashboard receives authentication material. Web clients must
// present the matching cookie again on the WebSocket request.
type viewerProof struct {
	lifetime                context.Context
	binding                 string
	telegramID              int64
	initData, authorization string
}

type worker struct {
	api    string
	shared bool
	proxy  *httputil.ReverseProxy
	launch ticket
	view   ticket
	proof  viewerProof
	active bool
}

type app struct {
	local         *DashboardRoutes
	view          func(http.ResponseWriter, *http.Request, int64)
	viewerRecheck time.Duration
	config        Config
	key           ed25519.PublicKey
	client        *http.Client
	workers       map[int64]*worker
	mu            sync.Mutex
	views         map[string]*worker
}

// NewEmbedded shares launch tickets and dashboard authorization in memory.
// Wrap the result of Dashboard once, before serving. A nil view selects the
// configured external worker routes instead of the host's built-in browser.
func NewEmbedded(cfg Config, web, vendor fs.FS, view func(http.ResponseWriter, *http.Request, int64)) (*viewer.Client, func(*DashboardRoutes) http.Handler, error) {
	a, err := gateway(cfg, view)
	if err != nil {
		return nil, nil, err
	}
	client, err := viewer.New(cfg.Origin, a.launch)
	if err != nil {
		return nil, nil, err
	}
	return client, func(local *DashboardRoutes) http.Handler {
		a.local = local
		return a.public(web, vendor)
	}, nil
}

func gateway(cfg Config, view func(http.ResponseWriter, *http.Request, int64)) (*app, error) {
	origin, err := url.Parse(cfg.Origin)
	localHTTP := err == nil && viewer.LoopbackHTTP(origin) && validURL(cfg.Origin, "http", "") && cfg.WebAuth
	if (!localHTTP && !validURL(cfg.Origin, "https", "")) || (!cfg.BrowserOff && view == nil && !validURL(cfg.ViewerOrigin, "http", "")) ||
		cfg.BotID < 0 || cfg.BotID == 0 && !cfg.WebAuth || !cfg.BrowserOff && len(cfg.Workers) == 0 {
		return nil, errors.New("invalid Mini App settings")
	}
	a := &app{
		viewerRecheck: 10 * time.Second, view: view,
		config: cfg, key: productionKey(), workers: make(map[int64]*worker, len(cfg.Workers)), views: make(map[string]*worker),
		client: &http.Client{Timeout: 18 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
	for id, route := range cfg.Workers {
		if id <= 0 {
			return nil, errors.New("invalid browser profile")
		}
		if view != nil {
			a.workers[id] = &worker{}
			continue
		}
		scope := ""
		if route.Shared {
			scope = "/accounts/" + strconv.FormatInt(id, 10)
			if !security.ValidTicketKey(cfg.WorkerKey) {
				return nil, errors.New("shared workers require LUXMED_WORKER_KEY")
			}
		}
		if !validURL(route.API, "http", scope) || !validURL(route.Viewer, "http", scope+"/vnc") {
			return nil, errors.New("invalid Mini App browser worker")
		}
		upstream, _ := url.Parse(route.Viewer)
		origin := &url.URL{Scheme: upstream.Scheme, Host: upstream.Host}
		a.workers[id] = &worker{api: route.API, shared: route.Shared, proxy: &httputil.ReverseProxy{
			Rewrite: func(request *httputil.ProxyRequest) {
				request.SetURL(origin)
				request.Out.URL.Path = upstream.Path
				request.Out.Header.Set("Origin", cfg.ViewerOrigin)
			},
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
				reply(w, http.StatusBadGateway, nil)
			},
		}}
	}
	return a, nil
}

func validURL(raw, scheme, path string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == scheme && u.Hostname() != "" && u.User == nil && u.Path == path &&
		u.Fragment == "" && u.RawQuery == "" && !u.ForceQuery
}

func (a *app) launch(ctx context.Context, id int64) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	browser := a.workers[id]
	if browser == nil {
		return "", errors.New("unknown browser profile")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if browser.active {
		return "", errors.New("viewer already active")
	}
	delete(a.views, browser.view.token)
	browser.view = ticket{}
	browser.proof = viewerProof{}
	browser.launch = newTicket(5 * time.Minute)
	browser.launch.lifetime, _ = ctx.Value(lifetimeKey{}).(context.Context)
	return browser.launch.token, nil
}

func (a *app) session(w http.ResponseWriter, r *http.Request) {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Header.Get("Origin") != a.config.Origin || mediaType != "application/json" {
		reply(w, http.StatusForbidden, nil)
		return
	}
	var input struct {
		InitData string `json:"initData"`
		Ticket   string `json:"ticket"`
	}
	if !decodeRequest(w, r, &input, 16<<10) {
		return
	}
	var proof viewerProof
	var cookie string
	if input.InitData == "" && a.config.WebAuth {
		cookie = webCookieHeader(r)
		proof.binding = r.Header.Get(webBindingHeader)
		if cookie == "" || len(proof.binding) != 64 || !sameOrigin(r, a.config.Origin) || r.Header.Get("Authorization") != "" || r.Header.Get("X-Telegram-Init-Data") != "" {
			reply(w, http.StatusUnauthorized, nil)
			return
		}
	} else {
		proof.authorization = r.Header.Get("Authorization")
		maxAge := 5 * time.Minute
		if proof.authorization != "" {
			maxAge += dashboardSessionLifetime
		}
		id, ok := verifiedTelegramID(input.InitData, a.config.BotID, time.Now(), maxAge, a.key)
		if !ok || r.Header.Get(webBindingHeader) != "" {
			reply(w, http.StatusUnauthorized, nil)
			return
		}
		proof.telegramID, proof.initData = id, input.InitData
	}
	if a.config.Lifetime != nil {
		name := "mini"
		if proof.binding != "" {
			name = "web"
		}
		proof.lifetime = a.config.Lifetime(name)
		if proof.lifetime == nil {
			http.NotFound(w, r)
			return
		}
	}
	id, status := a.access(r.Context(), cookie, proof)
	if status != http.StatusOK {
		reply(w, status, nil)
		return
	}
	a.exchange(w, id, input.Ticket, proof)
}

func (a *app) exchange(w http.ResponseWriter, id int64, launch string, proof viewerProof) {
	browser := a.workers[id]
	a.mu.Lock()
	if browser == nil || browser.active || !browser.launch.valid(launch) {
		a.mu.Unlock()
		reply(w, http.StatusUnauthorized, nil)
		return
	}
	browser.launch = ticket{}
	delete(a.views, browser.view.token)
	browser.view = newTicket(45 * time.Second)
	browser.proof = proof
	token := browser.view.token
	a.views[token] = browser
	// Forget abandoned launch credentials even when the profile stays idle.
	time.AfterFunc(time.Until(browser.view.expires), func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if browser.view.token == token {
			delete(a.views, token)
			browser.view = ticket{}
			browser.proof = viewerProof{}
		}
	})
	a.mu.Unlock()
	result := map[string]string{"viewerToken": token}
	if a.view != nil || browser.shared {
		result["transport"] = "cdp"
	}
	reply(w, http.StatusOK, result)
}

// access trusts profile selection only after the dashboard validates the
// same Telegram identity or the same cookie and tab binding.
func (a *app) access(ctx context.Context, cookie string, proof viewerProof) (int64, int) {
	if proof.lifetime != nil && proof.lifetime.Err() != nil {
		return 0, http.StatusUnauthorized
	}
	headers := make(http.Header)
	headers.Set("Origin", a.config.Origin)
	if proof.telegramID != 0 {
		headers.Set("X-Telegram-Init-Data", proof.initData)
		headers.Set("Authorization", proof.authorization)
	} else {
		if proof.binding == "" || cookie == "" {
			return 0, http.StatusUnauthorized
		}
		headers.Set("Sec-Fetch-Site", "same-origin")
		headers.Set("Cookie", cookie)
		headers.Set(webBindingHeader, proof.binding)
	}
	grant, status := a.local.viewerProfile((&http.Request{Header: headers}).WithContext(ctx))
	if status != http.StatusOK {
		return 0, status
	}
	if grant.Profile <= 0 {
		return 0, http.StatusServiceUnavailable
	}
	if grant.Telegram != proof.telegramID {
		return 0, http.StatusForbidden
	}
	return grant.Profile, http.StatusOK
}

// webCookieHeader keeps only the web sign-in cookies of an incoming request.
func webCookieHeader(r *http.Request) string {
	var kept []string
	for _, cookie := range r.Cookies() {
		if slices.Contains(webCookies, cookie.Name) {
			kept = append(kept, cookie.Name+"="+cookie.Value)
		}
	}
	return strings.Join(kept, "; ")
}

func (a *app) viewer(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != a.config.Origin || r.URL.RawQuery != "" ||
		!strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		reply(w, http.StatusForbidden, nil)
		return
	}
	protocols := strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",")
	var token string
	for i, protocol := range protocols {
		protocols[i] = strings.TrimSpace(protocol)
		if credential, ok := strings.CutPrefix(protocols[i], "viewer-"); ok {
			if token != "" || len(credential) != 64 {
				reply(w, http.StatusForbidden, nil)
				return
			}
			token = credential
		}
	}

	a.mu.Lock()
	browser := a.views[token]
	if browser == nil || browser.active || !browser.view.valid(token) || !slices.Contains(protocols, "binary") {
		a.mu.Unlock()
		reply(w, http.StatusForbidden, nil)
		return
	}
	delete(a.views, token)
	proof := browser.proof
	browser.proof = viewerProof{}
	browser.view = ticket{}
	browser.active = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		browser.active = false
		a.mu.Unlock()
	}()

	// A logout, expiry or account change between ticket exchange and the
	// WebSocket handshake must not open the former patient's browser.
	var cookie string
	if proof.binding != "" {
		cookie = webCookieHeader(r)
	}
	id, status := a.access(r.Context(), cookie, proof)
	if status != http.StatusOK || a.workers[id] != browser {
		reply(w, http.StatusForbidden, nil)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	if proof.lifetime != nil {
		defer context.AfterFunc(proof.lifetime, cancel)()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.guardViewer(ctx, cancel, cookie, proof, browser, a.viewerRecheck)
	}()
	defer func() { cancel(); <-done }()
	r = r.Clone(ctx)
	if a.view != nil {
		headers := make(http.Header)
		for _, name := range []string{"Origin", "Connection", "Upgrade", "Sec-WebSocket-Key", "Sec-WebSocket-Version", "Sec-WebSocket-Extensions"} {
			if value := r.Header.Get(name); value != "" {
				headers.Set(name, value)
			}
		}
		headers.Set("Sec-WebSocket-Protocol", "binary")
		r.Header = headers
		a.view(w, r, id)
		return
	}
	var workerKey string
	if browser.shared {
		workerKey = a.config.WorkerKey
	}
	workerToken, err := viewer.RequestTicket(ctx, a.client, browser.api+"/viewer", workerKey)
	if err != nil {
		reply(w, http.StatusServiceUnavailable, nil)
		return
	}
	r.Header.Set("Sec-WebSocket-Protocol", "binary, ticket-"+workerToken)
	r.Header.Del("Cookie")
	r.Header.Del("Authorization")
	r.Header.Del("X-Telegram-Init-Data")
	r.Header.Del(webBindingHeader)
	if workerKey != "" {
		r.Header.Set("Authorization", "Bearer "+workerKey)
	}
	browser.proxy.ServeHTTP(w, r)
}

// Require one complete JSON value within the limit before acting on it.
func decodeRequest(w http.ResponseWriter, r *http.Request, target any, limit int64) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil || json.Unmarshal(body, target) != nil {
		reply(w, http.StatusBadRequest, nil)
		return false
	}
	return true
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		json.NewEncoder(w).Encode(body)
	}
}

// A reverse proxy keeps the upstream WebSocket until the request context
// ends. Recheck the login during the stream as well as at upgrade.
func (a *app) guardViewer(ctx context.Context, stop context.CancelFunc, cookie string, proof viewerProof, browser *worker, interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			probe, cancel := context.WithTimeout(ctx, 3*time.Second)
			id, status := a.access(probe, cookie, proof)
			cancel()
			if status != http.StatusOK || a.workers[id] != browser {
				stop()
				return
			}
		}
	}
}
