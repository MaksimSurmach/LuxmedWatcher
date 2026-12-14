package miniapp

import (
	"context"
	"crypto/subtle"
	"net/http"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
)

// Control serves the private configuration API for one assigned account.
// Resolve it on every request after authenticating the private control key.
func Control(cfg DashboardConfig, db ControlStore, browsers viewer.Profiles, telegramID int64, key string, runner Commands) http.Handler {
	resolve := cfg.ControlUser
	configured := security.ValidTicketKey(key) && ((resolve != nil && telegramID == 0) || (resolve == nil && telegramID > 0))
	if resolve == nil {
		resolve = func(ctx context.Context) (domain.User, error) {
			return db.UserByTelegramID(ctx, telegramID)
		}
	} else {
		cfg.ProfileKey = func(u domain.User) int64 { return u.ProfileKey }
	}
	d := &dashboard{restricted: true, cfg: cfg, db: db, browsers: browsers, runner: runner}
	expected := []byte("Bearer " + key)
	mux := http.NewServeMux()
	handle := func(route string, action dashboardAction) {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			if !configured || r.Header.Get("Origin") != "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), expected) != 1 {
				reply(w, http.StatusUnauthorized, nil)
				return
			}
			user, err := resolve(r.Context())
			if status := d.assignedStatus(user, err); status != http.StatusOK {
				reply(w, status, nil)
				return
			}
			action(w, r, user)
		})
	}
	handle("GET /v1/workspace", func(w http.ResponseWriter, r *http.Request, user domain.User) {
		searches, err := db.WatchesByUser(r.Context(), user.ID)
		if err != nil {
			reply(w, http.StatusServiceUnavailable, nil)
			return
		}
		reply(w, http.StatusOK, d.workspace(user, searches))
	})
	handle("GET /v1/cities", d.cities)
	handle("POST /v1/procedures", d.procedures)
	handle("POST /v1/providers", d.providers)
	handle("POST /v1/preferences", d.settings)
	handle("POST /v1/searches", d.saveWatch)
	handle("POST /v1/searches/status", func(w http.ResponseWriter, r *http.Request, user domain.User) {
		d.setStatus(w, r, user, false)
	})
	return mux
}
