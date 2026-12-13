package miniapp

import (
	"errors"
	"net/http"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// check uses the normal account cooldown. The dashboard deadline is shorter
// than the minimum booking budget, so this request only checks availability.
// An armed search remains armed for its next scheduled check.
func (d *dashboard) check(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input struct{ ID, ConfigVersion int64 }
	if !decodeDashboard(w, r, &input) {
		return
	}
	watch, err := d.watchService().Get(r.Context(), user, input.ID)
	switch {
	case err != nil:
		dashboardResult(w, nil, err)
		return
	case input.ConfigVersion <= 0:
		dashboardResult(w, nil, watches.ErrVersionRequired)
		return
	case input.ConfigVersion != watch.ConfigVersion || watch.Status != domain.WatchStatusActive || !model.SearchWindowOpen(watch, time.Now()):
		dashboardResult(w, nil, watches.ErrStale)
		return
	}
	count, err := d.runner.ManualCheck(r.Context(), watch)
	switch {
	case errors.Is(err, watches.ErrRateLimited):
		reply(w, http.StatusTooManyRequests, map[string]string{"error": "cooldown"})
	case errors.Is(err, watches.ErrInactive):
		dashboardResult(w, nil, watches.ErrStale)
	case errors.Is(err, portal.ErrNoAccount):
		dashboardResult(w, nil, portal.ErrAuthentication)
	case errors.Is(err, portal.ErrPartialResults) && !errors.Is(err, portal.ErrAuthentication) && !errors.Is(err, watches.ErrStale), err == nil:
		reply(w, http.StatusOK, struct {
			Count   int
			Partial bool
		}{count, err != nil})
	default:
		dashboardResult(w, nil, err)
	}
}
