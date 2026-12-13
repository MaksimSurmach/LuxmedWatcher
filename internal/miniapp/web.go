package miniapp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/webauth"
)

// WebAuthenticator signs browser users in without Telegram. *webauth.Service implements it.
type WebAuthenticator interface {
	Login(http.ResponseWriter, *http.Request)
	Callback(http.ResponseWriter, *http.Request)
	Logout(http.ResponseWriter, *http.Request)
	Identity(*http.Request) (webauth.Identity, bool)
}

// ErrUnknownIdentity tells the dashboard that a signed-in web identity has no
// account. ResolveIdentity may also return sql.ErrNoRows.
var ErrUnknownIdentity = errors.New("unknown web identity")

// webCookies are the only cookies the gateway forwards to the dashboard API.
var webCookies = []string{webauth.SessionCookie, "__Host-luxmed_oidc"}

type webRequestKey struct{}
type webIdentityKey struct{}

func isWebRequest(r *http.Request) bool {
	web, _ := r.Context().Value(webRequestKey{}).(bool)
	return web
}

func (d *dashboard) profileKey(user domain.User) int64 {
	if d.cfg.ProfileKey != nil {
		return d.cfg.ProfileKey(user)
	}
	return user.TelegramUserID
}

func (d *dashboard) webEnabled() bool {
	return d.cfg.WebAuth != nil && d.cfg.ResolveIdentity != nil
}

// normalizeWebAuth drops a typed nil, e.g. a nil *webauth.Service returned by
// webauth.FromEnv when web sign-in is disabled.
func normalizeWebAuth(cfg *DashboardConfig) {
	if cfg.WebAuth == nil {
		return
	}
	if v := reflect.ValueOf(cfg.WebAuth); v.Kind() == reflect.Pointer && v.IsNil() {
		cfg.WebAuth = nil
	}
}

func (d *dashboard) webRoutes(mux *http.ServeMux) {
	if !d.webEnabled() {
		return
	}
	mux.HandleFunc("GET "+dashboardPrefix+"web/login", d.cfg.WebAuth.Login)
	if d.cfg.Engine != nil {
		d.channelRoutes(mux)
	}
	mux.HandleFunc("GET "+dashboardPrefix+"web/callback", d.cfg.WebAuth.Callback)
	mux.HandleFunc("POST "+dashboardPrefix+"web/logout", d.webHandler(webLogout, nil))
	mux.HandleFunc("POST "+dashboardPrefix+"web/session", d.webHandler(webBootstrap, nil))
}

// sameOrigin rejects cross-site requests that carry the session cookie.
func sameOrigin(r *http.Request, origin string) bool {
	if origin == "" || r.Header.Get("Origin") != origin {
		return false
	}
	site := r.Header.Get("Sec-Fetch-Site")
	return site == "" || site == "same-origin"
}

const webBindingHeader = "X-Watcher-Web-Session"

type webMode int

const (
	webRequest webMode = iota
	webBootstrap
	webLogout
)

// A tab must continue using the same login and account it originally loaded.
// The opaque proof is useless without the HttpOnly cookie. A fresh login,
// account reassignment or profile change invalidates all existing tabs.
func webBinding(cookie string, userID, profile int64) string {
	mac := hmac.New(sha256.New, []byte(cookie))
	fmt.Fprintf(mac, "watcher-web-tab/v1/%d/%d", userID, profile)
	return hex.EncodeToString(mac.Sum(nil))
}

func (d *dashboard) authorizeWeb(action dashboardAction) http.HandlerFunc {
	return d.webHandler(webRequest, action)
}

func (d *dashboard) webHandler(mode webMode, action dashboardAction) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !d.usesWebSession(r) || !sameOrigin(r, d.cfg.Origin) {
			reply(w, http.StatusUnauthorized, nil)
			return
		}
		cookie, err := r.Cookie(webauth.SessionCookie)
		if err != nil || cookie.Value == "" {
			reply(w, http.StatusUnauthorized, nil)
			return
		}
		identity, ok := d.cfg.WebAuth.Identity(r)
		if !ok {
			reply(w, http.StatusUnauthorized, nil)
			return
		}
		user, err := d.cfg.ResolveIdentity(r.Context(), identity.Issuer, identity.Subject)
		if err != nil && !errors.Is(err, ErrUnknownIdentity) && !errors.Is(err, sql.ErrNoRows) {
			reply(w, http.StatusServiceUnavailable, nil)
			return
		}
		var userID, profile int64
		if err == nil && user.IsActive() {
			userID, profile = user.ID, d.profileKey(user)
		}
		binding := webBinding(cookie.Value, userID, profile)
		proof := r.Header.Get(webBindingHeader)
		if (mode != webBootstrap || proof != "") && !hmac.Equal([]byte(proof), []byte(binding)) {
			reply(w, http.StatusUnauthorized, nil)
			return
		}
		// Even an unmapped subject must be able to end this login.
		if mode == webLogout {
			d.cfg.WebAuth.Logout(w, r)
			return
		}
		if userID <= 0 || profile <= 0 || d.browsers[profile] == nil {
			if mode == webBootstrap {
				reply(w, http.StatusForbidden, map[string]string{"binding": binding})
			} else {
				reply(w, http.StatusForbidden, nil)
			}
			return
		}
		if mode == webBootstrap {
			reply(w, http.StatusOK, map[string]any{"authenticated": true, "telegram": false, "locale": user.Locale, "binding": binding})
			return
		}
		ctx := context.WithValue(r.Context(), webIdentityKey{}, identity)
		action(w, r.WithContext(context.WithValue(ctx, webRequestKey{}, true)), user)
	}
}

// usesWebSession selects cookie authentication: web sign-in is on and the
// request carries neither a Telegram bearer nor Telegram init data.
func (d *dashboard) usesWebSession(r *http.Request) bool {
	return d.webEnabled() && r.Header.Get("Authorization") == "" && r.Header.Get("X-Telegram-Init-Data") == ""
}

// viewerAccess resolves the browser on every exchange and access check.
// A linked Telegram login shares the owner's profile, independent of chat ID.
func (d *dashboard) viewerAccess(w http.ResponseWriter, r *http.Request) {
	if d.usesWebSession(r) {
		d.authorizeWeb(func(w http.ResponseWriter, _ *http.Request, user domain.User) {
			reply(w, http.StatusOK, map[string]int64{"profile": d.profileKey(user)})
		})(w, r)
		return
	}
	access := func(w http.ResponseWriter, r *http.Request, user domain.User) {
		if !d.recentTelegram(r, user) {
			reply(w, http.StatusUnauthorized, nil)
			return
		}
		reply(w, http.StatusOK, map[string]int64{"profile": d.profileKey(user), "telegram": user.TelegramUserID})
	}
	if r.Header.Get("Authorization") == "" {
		d.authorizeTelegram(access)(w, r)
		return
	}
	d.authorize(access)(w, r)
}

// webViewerLink keeps the launch ticket out of URLs for web sessions.
func webViewerLink(link, locale string) (map[string]string, error) {
	parsed, err := url.Parse(link)
	if err != nil {
		return nil, err
	}
	ticket := parsed.Query().Get("ticket")
	if len(ticket) != 64 {
		return nil, errors.New("invalid viewer ticket")
	}
	return map[string]string{"ticket": ticket, "url": "/?embedded=1&lang=" + url.QueryEscape(locale)}, nil
}
