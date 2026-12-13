package core

import (
	"context"
	"database/sql"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/maksimsurmach/luxmed-watcher/internal/procedures"
	"github.com/maksimsurmach/luxmed-watcher/internal/ratings"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// Catalog combines the shared directory with the current patient's portal.
// Only public city, service and facility metadata may populate shared tables.
type Catalog struct {
	Ratings *ratings.Service
	Store   store.ProcedureCatalog
	User    model.User
	Portal  interface {
		WithLuxMedClient(context.Context, model.User, func(portal.Client) error) error
	}
}

func (c Catalog) Cities(ctx context.Context, refresh bool, limit int) ([]model.City, error) {
	cached, err := c.Store.Cities(ctx, limit)
	if err != nil || (!refresh && len(cached) > 0) {
		return cached, err
	}
	err = c.Portal.WithLuxMedClient(ctx, c.User, func(client portal.Client) error {
		items, err := client.GetCities(ctx)
		if err != nil {
			return err
		}
		return c.Store.ReplaceCityCatalog(ctx, items)
	})
	if err != nil {
		if len(cached) > 0 {
			return cached, nil
		}
		return nil, err
	}
	return c.Store.Cities(ctx, limit)
}

// LoadProcedures refreshes a city on demand. A conversation may request a
// fresh catalog once and reuse it while navigating subsequent pages.
func (c Catalog) LoadProcedures(ctx context.Context, city model.City, refresh bool) error {
	if !refresh {
		cached, err := c.Store.SearchProceduresPage(ctx, city.ID, "", 1, 0)
		if err != nil || len(cached) > 0 {
			return err
		}
	}
	var services []model.Service
	err := c.Portal.WithLuxMedClient(ctx, c.User, func(client portal.Client) error {
		var err error
		services, err = client.GetServices(ctx)
		return err
	})
	if err != nil {
		return err
	}
	rows := make([]model.Procedure, 0, len(services))
	for _, item := range services {
		rows = append(rows, model.Procedure{ID: item.ID, Name: item.Name})
	}
	return c.Store.UpsertProcedures(ctx, city, rows)
}

type ProcedurePage struct {
	Items []model.Procedure
	More  bool
}

func (c Catalog) Search(ctx context.Context, cityID int, query string, limit, offset int) (ProcedurePage, error) {
	if !validPage(limit, offset) {
		return ProcedurePage{}, watches.ErrInvalid
	}
	items, err := procedures.Search(ctx, c.Store, cityID, c.User.Locale, query, limit+1, offset)
	if err != nil {
		return ProcedurePage{}, err
	}
	return ProcedurePage{Items: items[:min(limit, len(items))], More: len(items) > limit}, nil
}

func (c Catalog) SearchProcedures(ctx context.Context, cityID int, query string, limit, offset int) (ProcedurePage, error) {
	if utf8.RuneCountInString(query) > 80 || offset > 5000 || !validPage(limit, offset) {
		return ProcedurePage{}, watches.ErrInvalid
	}
	city, err := c.Store.City(ctx, cityID)
	if err != nil {
		return ProcedurePage{}, err
	}
	if err = c.LoadProcedures(ctx, city, false); err != nil {
		return ProcedurePage{}, err
	}
	return c.Search(ctx, cityID, query, limit, offset)
}

func (c Catalog) Service(ctx context.Context, cityID, serviceID int) (model.Procedure, error) {
	item, err := c.Store.Procedure(ctx, cityID, serviceID)
	if !errors.Is(err, sql.ErrNoRows) {
		return item, err
	}
	name, err := c.Store.SavedWatchServiceName(ctx, c.User.ID, cityID, serviceID)
	return model.Procedure{ID: serviceID, CityID: cityID, Name: name}, err
}

func (c Catalog) Providers(ctx context.Context, cityID, serviceID int) (model.DoctorsAndFacilities, error) {
	var providers model.DoctorsAndFacilities
	err := c.Portal.WithLuxMedClient(ctx, c.User, func(client portal.Client) error {
		var err error
		providers, err = client.GetDoctorsAndFacilities(ctx, cityID, serviceID)
		return err
	})
	if err == nil && c.Ratings != nil && c.User.Ratings.UsesZnanyLekarz() {
		// Rating metadata must not make a successful directory request fail.
		if service, e := c.Service(ctx, cityID, serviceID); e == nil {
			c.Ratings.RememberProviders(c.User.ID, cityID, service, providers.Doctors)
		} else {
			c.Ratings.ObserveDirectory(cityID, providers.Doctors)
		}
	}
	return providers, err
}

type FacilityStore interface {
	Facilities(ctx context.Context, cityID, serviceID, limit int) ([]model.Facility, error)
	UpsertFacilities(context.Context, model.City, int, []model.Facility) error
}

func (c Catalog) EnsureFacilities(ctx context.Context, db FacilityStore, city model.City, serviceID int) error {
	existing, err := db.Facilities(ctx, city.ID, serviceID, 1)
	if err != nil || len(existing) > 0 {
		return err
	}
	directory, err := c.Providers(ctx, city.ID, serviceID)
	if err != nil {
		return err
	}
	return db.UpsertFacilities(ctx, city, serviceID, directory.Facilities)
}

type ProcedurePicks struct {
	PortalIncomplete                 bool `json:",omitempty"`
	Referred, Recent, Saved, Popular []model.Service
}

type WatchReader interface {
	WatchesByUser(context.Context, int64) ([]model.Watch, error)
}

func stopRecommendations(err error) bool {
	return errors.Is(err, portal.ErrAuthentication) || portal.RetryAfter(err) > 0 ||
		errors.Is(err, portal.ErrBrowserBusy) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// ProcedurePicks keeps the portal's ordering, but resolves every label from
// the city catalog or the current patient's own saved watches. Personal
// referral and search titles never cross patient boundaries.
func (c Catalog) ProcedurePicks(ctx context.Context, db WatchReader, cityID int) (ProcedurePicks, error) {
	city, err := c.Store.City(ctx, cityID)
	if err != nil {
		return ProcedurePicks{}, err
	}
	portalCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	saved, err := db.WatchesByUser(ctx, c.User.ID)
	if err != nil {
		return ProcedurePicks{}, err
	}
	var candidates []model.Procedure
	for _, w := range saved {
		if w.CityID == city.ID && w.ServiceID > 0 {
			candidates = append(candidates, model.Procedure{ID: w.ServiceID})
		}
	}
	portalErr := c.LoadProcedures(portalCtx, city, false)
	var referred, recent, popular []model.Procedure
	if !stopRecommendations(portalErr) {
		err = c.Portal.WithLuxMedClient(portalCtx, c.User, func(client portal.Client) error {
			var err, result error
			if referrals, ok := client.(portal.Referrals); ok {
				referred, err = referrals.GetReferredProcedures(portalCtx)
				result = errors.Join(result, err)
				if stopRecommendations(err) {
					return result
				}
			}
			recent, err = client.GetRecentProcedures(portalCtx)
			result = errors.Join(result, err)
			if stopRecommendations(err) {
				return result
			}
			popular, err = client.GetPopularProcedures(portalCtx)
			return errors.Join(result, err)
		})
		portalErr = errors.Join(portalErr, err)
	}
	picks := ProcedurePicks{PortalIncomplete: portalErr != nil}
	seen := make(map[int]bool)
	for _, group := range []struct {
		target *[]model.Service
		items  []model.Procedure
	}{{&picks.Referred, referred}, {&picks.Recent, recent}, {&picks.Saved, candidates}, {&picks.Popular, popular}} {
		isSaved := group.target == &picks.Saved
		if isSaved && len(picks.Recent) > 0 && !picks.PortalIncomplete {
			continue
		}
		for _, item := range group.items {
			if seen[item.ID] {
				continue
			}
			var service model.Procedure
			if isSaved {
				service, err = c.Service(ctx, city.ID, item.ID)
			} else {
				service, err = c.Store.Procedure(ctx, city.ID, item.ID)
			}
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return ProcedurePicks{}, err
			}
			seen[item.ID] = true
			*group.target = append(*group.target, model.Service{ID: item.ID, Name: service.Name})
			if len(*group.target) == 4 {
				break
			}
		}
	}
	return picks, nil
}

// Popular resolves popular service IDs for a picker without copying any
// personal procedure metadata from the recommendations into the catalog.
func (c Catalog) Popular(ctx context.Context, city model.City) ([]model.Procedure, error) {
	if err := c.LoadProcedures(ctx, city, false); err != nil {
		return nil, err
	}
	var items []model.Procedure
	err := c.Portal.WithLuxMedClient(ctx, c.User, func(client portal.Client) error {
		var err error
		items, err = client.GetPopularProcedures(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	var result []model.Procedure
	for _, item := range items {
		service, err := c.Store.Procedure(ctx, city.ID, item.ID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		result = append(result, service)
	}
	return result, nil
}

// SearchProcedures matches the original name and the user's localized alias.
func (s *Session) SearchProcedures(ctx context.Context, cityID int, query string, limit, offset int) (ProcedurePage, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return ProcedurePage{}, err
	}
	defer done()
	return Catalog{Store: s.h.DB, User: u, Portal: s.h.Runner}.SearchProcedures(ctx, cityID, query, limit, offset)
}

// ProcedurePicks returns deduplicated recommendations and an explicit flag
// when only part of the portal data was available.
func (s *Session) ProcedurePicks(ctx context.Context, cityID int) (ProcedurePicks, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return ProcedurePicks{}, err
	}
	defer done()
	return Catalog{Store: s.h.DB, User: u, Portal: s.h.Runner}.ProcedurePicks(ctx, s.h.DB, cityID)
}
