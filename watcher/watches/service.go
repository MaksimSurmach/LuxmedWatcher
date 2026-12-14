// Package watches owns search configuration and consent. The caller supplies
// the authenticated user, never an identity deserialized from a request body.
package watches

import (
	"context"
	"errors"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

var (
	ErrRateLimited         = errors.New("watch check is cooling down")
	ErrInactive            = errors.New("inactive user or search, or no searchable dates")
	ErrInvalid             = errors.New("invalid search configuration")
	ErrNotFound            = model.ErrWatchNotFound
	ErrForbidden           = errors.New("operation not permitted")
	ErrVersionRequired     = errors.New("search version required")
	ErrDoctorRulesRequired = errors.New("include DoctorRules in the edit, use {} to remove all doctor lists")
	ErrStale               = model.ErrWatchChanged
	ErrNoProbe             = errors.New("account check unavailable")
)

// Watch returns model.ErrWatchNotFound for missing rows. Only an owner checking
// a delete may use the display-only value returned with model.ErrWatchFilters.
// Store accepts writes only for the matching owner and configuration version.
// CreateWatch initializes version 1. UpdateWatch revokes consent and increments
// the version in the same transaction that invalidates previous search results.
type Store interface {
	Watch(context.Context, int64) (model.Watch, error)
	CreateWatch(context.Context, model.Watch) (int64, error)
	UpdateWatch(context.Context, model.Watch) error
	ChangeWatchStatus(context.Context, model.User, int64, int64, model.WatchStatus) error
	SetWatchAutoBook(context.Context, int64, int64, int64, bool) error
}

type Service struct {
	Store           Store
	CheckAccount    func(context.Context, model.User) error
	MinimumInterval time.Duration
	// Limited clients can pause a search but cannot authorize a booking,
	// change an armed search, resume one, or delete a search.
	Limited bool
}

// Get resolves ownership before answering version or authorization questions.
func (s Service) Get(ctx context.Context, user model.User, id int64) (model.Watch, error) {
	return s.lookup(ctx, user, id, false)
}

func (s Service) lookup(ctx context.Context, user model.User, id int64, deleting bool) (model.Watch, error) {
	if !user.IsActive() || id <= 0 {
		return model.Watch{}, ErrNotFound
	}
	w, err := s.Store.Watch(ctx, id)
	if errors.Is(err, model.ErrWatchFilters) {
		if !deleting {
			return model.Watch{}, ErrNotFound
		}
		err = nil
	}
	if err != nil {
		return model.Watch{}, err
	}
	if w.UserID != user.ID || w.Status == model.WatchStatusDeleted {
		return model.Watch{}, ErrNotFound
	}
	return w, nil
}

func (s Service) current(ctx context.Context, user model.User, id, version int64, deleting bool) (model.Watch, error) {
	w, err := s.lookup(ctx, user, id, deleting)
	if err != nil {
		return model.Watch{}, err
	}
	if err := checkVersion(w, version); err != nil {
		return model.Watch{}, err
	}
	return w, nil
}

func checkVersion(previous model.Watch, version int64) error {
	if version <= 0 {
		return ErrVersionRequired
	}
	if previous.ConfigVersion != version {
		return ErrStale
	}
	return nil
}

// CheckEdit checks a draft against the owner's saved search before any
// directory lookup. Clients that cannot represent doctor lists must never
// erase them. An explicit empty object is a deliberate reset.
// UpdateFilters and the store still verify the version when committing.
func CheckEdit(previous model.Watch, version int64, rules *model.DoctorRules) error {
	if err := checkVersion(previous, version); err != nil {
		return err
	}
	if rules == nil && previous.DoctorRules.Active() {
		return ErrDoctorRulesRequired
	}
	return nil
}

// Create always starts disarmed. Consent is a separate, versioned command.
func (s Service) Create(ctx context.Context, user model.User, w model.Watch) (int64, error) {
	if !user.IsActive() {
		return 0, ErrForbidden
	}
	if w.ID != 0 || w.ConfigVersion != 0 || w.AutoBook || !ValidFilters(w, s.MinimumInterval, time.Now()) {
		return 0, ErrInvalid
	}
	w.UserID = user.ID
	w.DoctorMode, w.FacilityMode = selectionModes(w)
	return s.Store.CreateWatch(ctx, w)
}

func (s Service) UpdateFilters(ctx context.Context, user model.User, w model.Watch) error {
	previous, err := s.current(ctx, user, w.ID, w.ConfigVersion, false)
	if err != nil {
		return err
	}
	if s.Limited && previous.AutoBook {
		return ErrForbidden
	}
	if w.AutoBook || !ValidFilters(w, s.MinimumInterval, time.Now()) {
		return ErrInvalid
	}
	w.UserID = user.ID
	w.DoctorMode, w.FacilityMode = selectionModes(w)
	return s.Store.UpdateWatch(ctx, w)
}

func (s Service) SetStatus(ctx context.Context, user model.User, id, version int64, status model.WatchStatus) error {
	w, err := s.current(ctx, user, id, version, status == model.WatchStatusDeleted && !s.Limited)
	if err != nil {
		return err
	}
	switch status {
	case model.WatchStatusActive:
		if s.Limited && w.AutoBook {
			return ErrForbidden
		}
		if s.CheckAccount == nil {
			return ErrNoProbe
		}
		if err := s.CheckAccount(ctx, user); err != nil {
			return err
		}
	case model.WatchStatusPaused:
	case model.WatchStatusDeleted:
		if s.Limited {
			return ErrForbidden
		}
	default:
		return ErrInvalid
	}
	return s.Store.ChangeWatchStatus(ctx, user, id, version, status)
}

func (s Service) SetAutoBook(ctx context.Context, user model.User, id, version int64, enabled bool) error {
	if s.Limited {
		return ErrForbidden
	}
	if _, err := s.current(ctx, user, id, version, false); err != nil {
		return err
	}
	return s.Store.SetWatchAutoBook(ctx, user.ID, id, version, enabled)
}

// Canonicalize omitted modes so every downstream reader sees the same
// selection as the portal request, including the cache-only watch list.
func selectionModes(w model.Watch) (model.DoctorMode, model.FacilityMode) {
	doctorMode := model.DoctorModeAny
	if w.DoctorID != nil {
		doctorMode = model.DoctorModeExact
	}
	facilityMode := model.FacilityModeAll
	if len(w.FacilityIDs) > 0 {
		facilityMode = model.FacilityModeSelected
	}
	return doctorMode, facilityMode
}

// ValidFilters is shared by chat drafts, the dashboard and direct Go callers.
func ValidFilters(w model.Watch, minimum time.Duration, now time.Time) bool {
	if w.CityID <= 0 || w.ServiceID <= 0 || w.DoctorID != nil && *w.DoctorID <= 0 ||
		w.CheckIntervalSeconds < 60 || w.CheckIntervalSeconds > 86400 || time.Duration(w.CheckIntervalSeconds)*time.Second < minimum ||
		!w.DoctorRules.Valid(w.DoctorID) || len(w.FacilityIDs) > 30 || len(w.TimeWindows) > 7 {
		return false
	}
	// A contradictory selector must never broaden a provider query.
	doctorMode, facilityMode := selectionModes(w)
	if w.DoctorMode != "" && w.DoctorMode != doctorMode || w.FacilityMode != "" && w.FacilityMode != facilityMode {
		return false
	}
	seen := make(map[int]bool)
	for _, id := range w.FacilityIDs {
		if id <= 0 || seen[id] {
			return false
		}
		seen[id] = true
	}
	if w.DateFrom != nil || w.DateTo != nil {
		today, end := model.SearchDateBounds(now)
		if w.DateFrom == nil || w.DateTo == nil || w.NextDays != 0 || w.DateTo.Before(today) || w.DateTo.Before(*w.DateFrom) || !w.DateTo.Before(end) {
			return false
		}
	} else if w.NextDays < 1 || w.NextDays > 90 {
		return false
	}
	days := [8]bool{}
	for _, window := range w.TimeWindows {
		_, firstErr := time.Parse("15:04", window.From)
		_, lastErr := time.Parse("15:04", window.To)
		if window.Weekday < 0 || window.Weekday > 7 || days[window.Weekday] ||
			window.Weekday == 0 && len(w.TimeWindows) > 1 || firstErr != nil || lastErr != nil ||
			len(window.From) != 5 || len(window.To) != 5 || window.From > window.To {
			return false
		}
		days[window.Weekday] = true
	}
	return true
}
