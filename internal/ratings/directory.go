package ratings

import (
	"context"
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

func (s *Service) RememberProviders(userID int64, cityID int, service domain.Procedure, doctors []domain.Doctor) {
	if s == nil {
		return
	}
	s.ObserveDirectory(cityID, doctors)
	names := make(map[int]string, len(doctors))
	for _, doctor := range doctors {
		names[doctor.ID] = doctor.FirstName + " " + doctor.LastName
	}
	now := time.Now()
	s.directoryMu.Lock()
	defer s.directoryMu.Unlock()
	if s.directories == nil {
		s.directories = make(map[int64][]providerDirectory)
	}
	recent := []providerDirectory{{cityID, service.ID, service.Name, now.Add(time.Hour), names}}
	for _, old := range s.directories[userID] {
		if now.Before(old.expires) && (old.cityID != cityID || old.serviceID != service.ID) {
			recent = append(recent, old)
			if len(recent) == maxProviderDirectories {
				break
			}
		}
	}
	s.directories[userID] = recent
}

func (s *Service) providerSelection(userID int64, cityID, serviceID int) providerDirectory {
	s.directoryMu.Lock()
	defer s.directoryMu.Unlock()
	for _, dir := range s.directories[userID] {
		if dir.cityID == cityID && dir.serviceID == serviceID && time.Now().Before(dir.expires) {
			return dir
		}
	}
	return providerDirectory{}
}

// Selected resolves only IDs previously observed in this owner's directory.
// The bool distinguishes an unknown selection from a doctor with no rating.
func (s *Service) Selected(ctx context.Context, user domain.User, cityID, serviceID, doctorID int, cityByID func(context.Context, int) (domain.City, error)) (*domain.DoctorRating, bool) {
	if s == nil || !user.IsActive() || !user.Ratings.UsesZnanyLekarz() || doctorID <= 0 {
		return nil, false
	}
	dir := s.providerSelection(user.ID, cityID, serviceID)
	if dir.names[doctorID] == "" {
		return nil, false
	}
	city, err := cityByID(ctx, cityID)
	if err != nil {
		return nil, false
	}
	return s.ForWatch(ctx, user, domain.Watch{DoctorMode: domain.DoctorModeExact, DoctorID: &doctorID, DoctorName: dir.names[doctorID], CityID: city.ID, CityName: city.Name, ServiceName: dir.service}), true
}
