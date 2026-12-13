package miniapp

import (
	"net/http"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
)

// Retain recent server-verified selections for concurrent editor sessions.
// An arbitrary client-supplied name can never trigger a lookup.
const maxProviderDirectories = 8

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
	now := time.Now()
	d.directoryMu.Lock()
	defer d.directoryMu.Unlock()
	if d.directories == nil {
		d.directories = make(map[int64][]providerDirectory)
	}
	recent := []providerDirectory{{cityID, service.ID, service.Name, now.Add(dashboardSessionLifetime), names}}
	for _, old := range d.directories[userID] {
		if now.Before(old.expires) && (old.cityID != cityID || old.serviceID != service.ID) {
			recent = append(recent, old)
			if len(recent) == maxProviderDirectories {
				break
			}
		}
	}
	d.directories[userID] = recent
}

func (d *dashboard) providerSelection(userID int64, cityID, serviceID int) providerDirectory {
	d.directoryMu.Lock()
	defer d.directoryMu.Unlock()
	for _, dir := range d.directories[userID] {
		if dir.cityID == cityID && dir.serviceID == serviceID && time.Now().Before(dir.expires) {
			return dir
		}
	}
	return providerDirectory{}
}

func (d *dashboard) doctorRating(w http.ResponseWriter, r *http.Request, user domain.User) {
	var input struct{ CityID, ServiceID, DoctorID int }
	if !decodeDashboard(w, r, &input) {
		return
	}
	dir := d.providerSelection(user.ID, input.CityID, input.ServiceID)
	if !user.Ratings.UsesZnanyLekarz() || input.DoctorID <= 0 || dir.names[input.DoctorID] == "" {
		reply(w, http.StatusNoContent, nil)
		return
	}
	city, err := d.db.City(r.Context(), dir.cityID)
	if err != nil {
		reply(w, http.StatusNoContent, nil)
		return
	}
	rating := d.cfg.Ratings.ForWatch(r.Context(), user, domain.Watch{
		DoctorMode: domain.DoctorModeExact, DoctorID: &input.DoctorID, DoctorName: dir.names[input.DoctorID],
		CityID: city.ID, CityName: city.Name, ServiceName: dir.service,
	})
	reply(w, http.StatusOK, struct{ Rating *domain.DoctorRating }{rating})
}
