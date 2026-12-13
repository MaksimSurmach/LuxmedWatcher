package miniapp

import (
	"errors"
	"net/http"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/scheduler"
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
	case input.ConfigVersion != watch.ConfigVersion || watch.Status != domain.WatchStatusActive || !luxmed.SearchWindowOpen(watch, time.Now()):
		dashboardResult(w, nil, watches.ErrStale)
		return
	}
	count, err := d.runner.ManualCheck(r.Context(), watch)
	switch {
	case errors.Is(err, scheduler.ErrRateLimited):
		reply(w, http.StatusTooManyRequests, map[string]string{"error": "cooldown"})
	case errors.Is(err, scheduler.ErrInactive):
		dashboardResult(w, nil, watches.ErrStale)
	case errors.Is(err, scheduler.ErrNoAccount):
		dashboardResult(w, nil, luxmed.ErrAuthentication)
	case errors.Is(err, luxmed.ErrPartialResults) && !errors.Is(err, luxmed.ErrAuthentication) && !errors.Is(err, watches.ErrStale), err == nil:
		reply(w, http.StatusOK, struct {
			Count   int
			Partial bool
		}{count, err != nil})
	default:
		dashboardResult(w, nil, err)
	}
}
