package miniapp

import (
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/places"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

// Only the public address stored on an owned, available slot may be geocoded.
func (d *dashboard) place(w http.ResponseWriter, r *http.Request, user model.User) {
	var input struct {
		ID       int64
		LookupPL bool
	}
	if !decodeDashboard(w, r, &input) {
		return
	}
	item, err := d.personal.ScheduleSlot(r.Context(), user.ID, input.ID, time.Now())
	if errors.Is(err, sql.ErrNoRows) {
		reply(w, http.StatusNotFound, nil)
		return
	}
	if err != nil {
		reply(w, http.StatusServiceUnavailable, nil)
		return
	}
	place := item.Place(nil)
	if input.LookupPL {
		point, err := places.LookupPL(r.Context(), place.Address)
		if err != nil {
			reply(w, http.StatusUnprocessableEntity, nil)
			return
		}
		place = item.Place(&point)
	}
	reply(w, http.StatusOK, place)
}
