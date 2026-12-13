package miniapp

import (
	"net/http"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
)

// Only the selected doctor may trigger a lookup. Keep one directory per user
// so the client cannot supply arbitrary names or cause a second LUX MED call.
type providerDirectory struct {
	cityID, serviceID int
	service           string
	expires           time.Time
	names             map[int]string
}

func (d *dashboard) rememberProviders(userID int64, cityID int, service domain.Procedure, doctors []domain.Doctor) {
	d.cfg.Ratings.ObserveDirectory(cityID, doctors)
	names := make(map[int]string, len(doctors))
	for _, doctor := range doctors {
		names[doctor.ID] = doctor.FirstName + " " + doctor.LastName
	}
	d.directories.Store(userID, providerDirectory{cityID, service.ID, service.Name, time.Now().Add(dashboardSessionLifetime), names})
}

func (d *dashboard) doctorRating(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input struct{ CityID, ServiceID, DoctorID int }
	if !decodeDashboard(w, r, &input) {
		return
	}
	v, _ := d.directories.Load(user.ID)
	dir, ok := v.(providerDirectory)
	if !ok || !user.Ratings.UsesZnanyLekarz() || time.Now().After(dir.expires) ||
		dir.cityID != input.CityID || dir.serviceID != input.ServiceID || input.DoctorID <= 0 || dir.names[input.DoctorID] == "" {
		reply(w, http.StatusNoContent, nil)
		return
	}
	city, err := d.db.City(r.Context(), dir.cityID)
	if err != nil {
		reply(w, http.StatusNoContent, nil)
		return
	}
	rating := d.cfg.Ratings.ForWatch(r.Context(), user.Ratings, domain.Watch{
		DoctorMode: domain.DoctorModeExact, DoctorID: &input.DoctorID, DoctorName: dir.names[input.DoctorID],
		CityID: city.ID, CityName: city.Name, ServiceName: dir.service,
	})
	reply(w, http.StatusOK, struct{ Rating *domain.DoctorRating }{rating})
}
