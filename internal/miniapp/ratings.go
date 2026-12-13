package miniapp

import (
	"net/http"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
)

func (d *dashboard) doctorRating(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input struct{ CityID, ServiceID, DoctorID int }
	if !decodeDashboard(w, r, &input) {
		return
	}
	rating, ok := d.cfg.Ratings.Selected(r.Context(), user, input.CityID, input.ServiceID, input.DoctorID, d.db.City)
	if !ok {
		reply(w, http.StatusNoContent, nil)
		return
	}
	reply(w, http.StatusOK, struct{ Rating *domain.DoctorRating }{rating})
}
