package miniapp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/i18n"
)

func (a *app) public(web, vendor fs.FS) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", localizedPage(web, "index.html"))
	dashboard := localizedPage(web, "dashboard.html")
	mux.HandleFunc("GET /app", dashboard)
	mux.HandleFunc("GET /mini", dashboard)
	for _, file := range []string{
		"theme.js", "loading.css", "watcher-ticket.svg", "boot.js", "app.js", "style.css", "dashboard.js", "dashboard.css", "language.js", "screencast.js",
		"features/channels.js", "watcher-push.js", "features/place.js", "features/schedule.js", "features/schedule-model.js", "features/schedule.css",
		"fonts/azeret-mono-latin.woff2", "fonts/azeret-mono-latin-ext.woff2", "fonts/OFL.txt",
	} {
		mux.HandleFunc("GET /"+file, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFileFS(w, r, web, file)
		})
	}
	registerDictionaries(mux)
	vendorFiles := http.StripPrefix("/vendor/", http.FileServerFS(vendor))
	for _, folder := range []string{"core", "vendor"} {
		mux.Handle("GET /vendor/"+folder+"/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			vendorFiles.ServeHTTP(w, r)
		}))
	}
	if a.local != nil {
		mux.Handle("POST "+dashboardPrefix, a.local)
		if a.config.WebAuth {
			mux.Handle("GET "+dashboardPrefix+"web/login", a.local)
			mux.Handle("GET "+dashboardPrefix+"web/callback", a.local)
		}
	}
	mux.HandleFunc("POST /api/session", a.session)
	mux.HandleFunc("GET /vnc", a.viewer)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		socketOrigin := "wss:" + strings.TrimPrefix(a.config.Origin, "https:")
		if host, local := strings.CutPrefix(a.config.Origin, "http://"); local {
			if !strings.EqualFold(host, r.Host) {
				http.NotFound(w, r)
				return
			}
			socketOrigin = "ws://" + host
		}
		if a.config.Lifetime != nil {
			lifetime := a.requestLifetime(r)
			if lifetime == nil {
				http.NotFound(w, r)
				return
			}
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			defer context.AfterFunc(lifetime, cancel)()
			r = r.WithContext(context.WithValue(ctx, lifetimeKey{}, lifetime))
		}
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self' https://telegram.org; style-src 'self' 'unsafe-inline'; font-src 'self'; connect-src 'self' "+socketOrigin+"; img-src 'self' data: blob:; base-uri 'none'; form-action 'none'; frame-src 'self'; frame-ancestors 'self' https://web.telegram.org")
		if r.Header.Get("Cookie") != "" {
			r = r.Clone(r.Context())
			cookie := webCookieHeader(r)
			r.Header.Del("Cookie")
			if a.config.WebAuth && cookie != "" {
				r.Header.Set("Cookie", cookie)
			}
		}
		mux.ServeHTTP(w, r)
	})
}

type lifetimeKey struct{}

// The same transport selection is used by dashboard.authorize. Viewer
// exchanges inspect their verified proof, since a WebSocket has no bearer.
func (a *app) requestLifetime(r *http.Request) context.Context {
	path := r.URL.Path
	switch {
	case path == "/app" || strings.HasPrefix(path, dashboardPrefix+"web/"):
		return a.config.Lifetime("web")
	case path == "/mini" || path == dashboardPrefix+"auth":
		return a.config.Lifetime("mini")
	case strings.HasPrefix(path, dashboardPrefix):
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Telegram-Init-Data") != "" {
			return a.config.Lifetime("mini")
		}
		return a.config.Lifetime("web")
	default:
		if a.config.Lifetime("web") == nil && a.config.Lifetime("mini") == nil {
			return nil
		}
		return context.Background()
	}
}

// These dictionaries are embedded in the binary. Build the JS module once.
func serveDictionary(w http.ResponseWriter, r *http.Request, data []byte) {
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(data)))
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

func registerDictionaries(mux *http.ServeMux) {
	dictionaries := make(map[string]json.RawMessage, len(i18n.SupportedLocales))
	for _, locale := range i18n.SupportedLocales {
		data, err := i18n.Web(locale)
		if err == nil {
			dictionaries[locale] = data
		}
		mux.HandleFunc("GET /i18n/"+locale, func(w http.ResponseWriter, r *http.Request) {
			if err != nil {
				reply(w, http.StatusServiceUnavailable, nil)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			serveDictionary(w, r, data)
		})
	}
	var source bytes.Buffer
	source.WriteString("export default ")
	err := json.NewEncoder(&source).Encode(dictionaries)
	mux.HandleFunc("GET /i18n.js", func(w http.ResponseWriter, r *http.Request) {
		if err != nil || len(dictionaries) != len(i18n.SupportedLocales) {
			reply(w, http.StatusServiceUnavailable, nil)
			return
		}
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		serveDictionary(w, r, source.Bytes())
	})
}

func localizedPage(web fs.FS, file string) http.HandlerFunc {
	page, err := template.ParseFS(web, file)
	if err != nil {
		return http.NotFound
	}
	pages := make(map[string][]byte, len(i18n.SupportedLocales))
	for _, locale := range i18n.SupportedLocales {
		data, err := i18n.Web(locale)
		var labels map[string]string
		if err != nil || json.Unmarshal(data, &labels) != nil {
			continue
		}
		var html bytes.Buffer
		if err := page.Execute(&html, struct {
			Locale, JavaScript, Loading, Unavailable string
		}{
			Locale:      locale,
			JavaScript:  labels["common.javascript_required"],
			Loading:     labels["dashboard.loading"],
			Unavailable: labels["error.unavailable"],
		}); err == nil {
			pages[locale] = html.Bytes()
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		page, ok := pages[pageLocale(r)]
		if !ok {
			reply(w, http.StatusServiceUnavailable, nil)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
	}
}

func pageLocale(r *http.Request) string {
	if hint := r.URL.Query().Get("lang"); slices.Contains(i18n.SupportedLocales, hint) {
		return hint
	}
	best, bestQuality := "pl", 0.0
	for _, choice := range strings.Split(r.Header.Get("Accept-Language"), ",") {
		tag, option, _ := strings.Cut(choice, ";")
		locale := i18n.Normalize(tag, "-")
		if locale == "-" {
			continue
		}
		quality := 1.0
		if weight, hasWeight := strings.CutPrefix(strings.TrimSpace(option), "q="); hasWeight {
			quality, _ = strconv.ParseFloat(weight, 64)
		}
		if quality > bestQuality && quality <= 1 {
			best, bestQuality = locale, quality
		}
	}
	return best
}
