package watcher

import (
	"context"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// RecentProcedures reads only the signed-in patient's portal history.
func (s *Session) RecentProcedures(ctx context.Context) ([]model.Procedure, error) {
	return catalog(ctx, s, func(ctx context.Context, c portal.Client) ([]model.Procedure, error) {
		return c.GetRecentProcedures(ctx)
	})
}

func (s *Session) PopularProcedures(ctx context.Context) ([]model.Procedure, error) {
	return catalog(ctx, s, func(ctx context.Context, c portal.Client) ([]model.Procedure, error) {
		return c.GetPopularProcedures(ctx)
	})
}

// SaveFavoriteFacility accepts only an ID. The portal supplies the facility
// name and address for the requested city and service, never the caller.
func (s *Session) SaveFavoriteFacility(ctx context.Context, cityID, serviceID, facilityID int) error {
	ctx, user, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	if cityID <= 0 || serviceID <= 0 || facilityID <= 0 {
		return watches.ErrInvalid
	}
	city, err := s.h.DB.City(ctx, cityID)
	if err != nil {
		return err
	}
	var options model.DoctorsAndFacilities
	err = s.h.Runner.WithLuxMedClient(ctx, user, func(client portal.Client) error {
		var err error
		options, err = client.GetDoctorsAndFacilities(ctx, cityID, serviceID)
		return err
	})
	if err != nil {
		return err
	}
	for _, facility := range options.Facilities {
		if facility.ID == facilityID && facility.Name != "" {
			if err := s.h.DB.UpsertFacilities(ctx, city, serviceID, []model.Facility{facility}); err != nil {
				return err
			}
			return s.h.DB.SaveFavoriteFacility(ctx, user.ID, cityID, serviceID, facility)
		}
	}
	return watches.ErrInvalid
}

func (s *Session) FavoriteFacilities(ctx context.Context, cityID, serviceID, limit, offset int) ([]model.Facility, error) {
	ctx, user, done, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if cityID <= 0 || serviceID <= 0 || !validPage(limit, offset) {
		return nil, watches.ErrInvalid
	}
	return s.h.DB.FavoriteFacilitiesPage(ctx, user.ID, cityID, serviceID, limit, offset)
}

type Preferences struct {
	Locale  string
	City    model.City
	Ratings model.RatingSettings
}

func (s *Session) GetPreferences(ctx context.Context) (Preferences, error) {
	_, user, done, err := s.begin(ctx)
	if err != nil {
		return Preferences{}, err
	}
	defer done()
	p := Preferences{Locale: user.Locale, Ratings: user.Ratings}
	if user.PreferredCityID != nil {
		p.City = model.City{ID: *user.PreferredCityID, Name: user.PreferredCityName}
	}
	return p, nil
}

type AccountStatus struct {
	State             store.LuxMedAccessStatus
	ConfirmedUnix     *int64
	ReconnectRequired bool
	SavedLogin        bool
	HasCredentials    bool
}

// AccountStatus returns persisted access state without probing the portal.
func (s *Session) AccountStatus(ctx context.Context) (AccountStatus, error) {
	ctx, user, done, err := s.begin(ctx)
	if err != nil {
		return AccountStatus{}, err
	}
	defer done()
	_, access, err := s.h.DB.WatchesWithReconnectState(ctx, user.ID)
	if err != nil {
		return AccountStatus{}, err
	}
	return AccountStatus{State: access.Status, ConfirmedUnix: access.ConfirmedUnix, ReconnectRequired: access.EpisodeID != "", SavedLogin: access.SavedLogin, HasCredentials: access.HasCredentials}, nil
}
