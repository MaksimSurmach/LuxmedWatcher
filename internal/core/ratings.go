package core

import (
	"context"

	"github.com/maksimsurmach/luxmed-watcher/internal/ratings"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// DoctorRating accepts only IDs from the current owner's recent Providers
// results. Unknown, ambiguous, disabled and unavailable ratings all yield nil.
func (s *Session) DoctorRating(ctx context.Context, cityID, serviceID, doctorID int) (*model.DoctorRating, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	r, _ := s.h.Ratings.Selected(ctx, u, cityID, serviceID, doctorID, s.h.DB.City)
	return r, ctx.Err()
}

// CachedWatchRatings is a cache-only snapshot keyed by watch ID. Unrated
// watches are omitted. A watch label supplied by a client cannot trigger I/O
// to the profile provider.
func (s *Session) CachedWatchRatings(ctx context.Context) (map[int64]model.DoctorRating, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	result := make(map[int64]model.DoctorRating)
	if s.h.Ratings == nil || !u.Ratings.UsesZnanyLekarz() {
		return result, nil
	}
	rows, err := s.h.DB.WatchesByUser(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	for i, r := range s.h.Ratings.CachedWatches(ctx, u.Ratings, rows) {
		if r != nil {
			result[rows[i].ID] = *r
		}
	}
	return result, ctx.Err()
}

// UpdateRatings patches only explicitly edited switches. Existing clients
// can also submit a combined save via Preferences.
func (s *Session) UpdateRatings(ctx context.Context, changes model.RatingChanges) (model.RatingSettings, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return model.RatingSettings{}, err
	}
	defer done()
	db, ok := s.h.DB.(store.RatingPreferences)
	if !ok {
		return model.RatingSettings{}, portal.ErrUnsupported
	}
	return UpdateRatings(ctx, db, s.h.Ratings, u, changes)
}

func UpdateRatings(ctx context.Context, db store.RatingPreferences, service *ratings.Service, u model.User, changes model.RatingChanges) (model.RatingSettings, error) {
	if !u.IsActive() {
		return model.RatingSettings{}, watches.ErrForbidden
	}
	saved, err := db.UpdateRatings(ctx, u.ID, changes)
	if err == nil {
		service.SettingsChanged(u.ID, changes)
	}
	return saved, err
}
