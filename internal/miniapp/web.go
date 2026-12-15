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
var webCookies = []string{webauth.SessionCookie, "__Host-luxmed_oidc", webauth.LocalCookie, webauth.SecureLocalCookie}

type webIdentityKey struct{}

func isWebRequest(r *http.Request) bool {
	_, web := r.Context().Value(webIdentityKey{}).(webauth.Identity)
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
	if _, local := d.cfg.WebAuth.(*webauth.Local); local {
		mux.HandleFunc("POST "+dashboardPrefix+"web/login", d.cfg.WebAuth.Login)
	} else {
		mux.HandleFunc("GET "+dashboardPrefix+"web/login", d.cfg.WebAuth.Login)
		mux.HandleFunc("GET "+dashboardPrefix+"web/callback", d.cfg.WebAuth.Callback)
	}
	if d.cfg.Engine != nil {
		d.channelRoutes(mux)
	}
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

type webLogin struct {
	user     domain.User
	identity webauth.Identity
	binding  string
}

func (d *dashboard) resolveWeb(r *http.Request, mode webMode) (webLogin, int) {
	if !d.usesWebSession(r) || !sameOrigin(r, d.cfg.Origin) {
		return webLogin{}, http.StatusUnauthorized
	}
	name := webauth.SessionCookie
	if local, ok := d.cfg.WebAuth.(*webauth.Local); ok {
		name = local.CookieName()
	}
	cookie, err := r.Cookie(name)
	if err != nil || cookie.Value == "" {
		return webLogin{}, http.StatusUnauthorized
	}
	identity, ok := d.cfg.WebAuth.Identity(r)
	if !ok {
		return webLogin{}, http.StatusUnauthorized
	}
	user, err := d.cfg.ResolveIdentity(r.Context(), identity.Issuer, identity.Subject)
	if err != nil && !errors.Is(err, ErrUnknownIdentity) && !errors.Is(err, sql.ErrNoRows) {
		return webLogin{}, http.StatusServiceUnavailable
	}
	var userID, profile int64
	if err == nil && user.IsActive() {
		userID, profile = user.ID, d.profileKey(user)
	}
	binding := webBinding(cookie.Value, userID, profile)
	proof := r.Header.Get(webBindingHeader)
	if (mode != webBootstrap || proof != "") && !hmac.Equal([]byte(proof), []byte(binding)) {
		return webLogin{}, http.StatusUnauthorized
	}
	login := webLogin{user, identity, binding}
	if mode != webLogout && (userID <= 0 || profile <= 0 || !d.cfg.BrowserOff && d.browsers[profile] == nil) {
		return login, http.StatusForbidden
	}
	return login, http.StatusOK
}

func (d *dashboard) webHandler(mode webMode, action dashboardAction) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		login, status := d.resolveWeb(r, mode)
		if status != http.StatusOK {
			if _, local := d.cfg.WebAuth.(*webauth.Local); local && mode == webBootstrap {
				w.Header().Set("X-Watcher-Login", "code")
			}
			if mode == webBootstrap && status == http.StatusForbidden {
				reply(w, status, map[string]string{"binding": login.binding})
			} else {
				reply(w, status, nil)
			}
			return
		}
		// Even an unmapped subject must be able to end this login.
		if mode == webLogout {
			d.cfg.WebAuth.Logout(w, r)
			return
		}
		if mode == webBootstrap {
			reply(w, http.StatusOK, map[string]any{"authenticated": true, "telegram": false, "locale": login.user.Locale, "binding": login.binding})
			return
		}
		ctx := context.WithValue(r.Context(), webIdentityKey{}, login.identity)
		action(w, r.WithContext(ctx), login.user)
	}
}

// usesWebSession selects cookie authentication: web sign-in is on and the
// request carries neither a Telegram bearer nor Telegram init data.
func (d *dashboard) usesWebSession(r *http.Request) bool {
	return d.webEnabled() && r.Header.Get("Authorization") == "" && r.Header.Get("X-Telegram-Init-Data") == ""
}

type viewerGrant struct{ Profile, Telegram int64 }

// A linked Telegram login shares the owner's profile, independent of chat ID.
func (d *dashboard) viewerProfile(r *http.Request) (viewerGrant, int) {
	if d.usesWebSession(r) {
		login, status := d.resolveWeb(r, webRequest)
		if status != http.StatusOK {
			return viewerGrant{}, status
		}
		return viewerGrant{Profile: d.profileKey(login.user)}, status
	}
	user, status := d.telegramUser(r, r.Header.Get("Authorization") == "")
	if status != http.StatusOK {
		return viewerGrant{}, status
	}
	if !d.recentTelegram(r, user) {
		return viewerGrant{}, http.StatusUnauthorized
	}
	return viewerGrant{Profile: d.profileKey(user), Telegram: user.TelegramUserID}, http.StatusOK
}
