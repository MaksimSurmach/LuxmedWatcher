// Package ratings decorates visible appointments independently of monitoring and booking.
package ratings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	profiles "github.com/maksimsurmach/luxmed-watcher/watcher/ratings"
	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"
)

const DisplayTimeout = 2 * time.Second

const source = profiles.Source
const profileBase = profiles.ProfileBase

type profile profiles.Profile

// Store checks current consent and caches public provider profiles. A cache
// miss returns sql.ErrNoRows. Other errors suppress outbound lookups.
type Store interface {
	UserByID(context.Context, int64) (domain.User, error)
	profiles.Cache
}

type Service struct {
	directoryMu sync.Mutex
	directories map[int64][]providerDirectory
	ids         identities
	lifetime    context.Context
	stop        context.CancelFunc
	gate        sync.Mutex
	workers     sync.WaitGroup
	db          Store
	provider    profiles.ZnanyLekarz
	limit       *rate.Limiter
	requests    singleflight.Group
	pending     sync.Map // *pendingRequest -> struct{}
	retryAfter  atomic.Int64
}

func New(ctx context.Context, db Store, provider profiles.ZnanyLekarz) *Service {
	lifetime, stop := context.WithCancel(ctx)
	return &Service{
		lifetime: lifetime, stop: stop, db: db,
		provider: provider,
		limit:    rate.NewLimiter(rate.Every(500*time.Millisecond), 1),
	}
}

// Close prevents new lookups, cancels pending requests and waits for shared
// work that outlived its original display deadline. Call before closing the store.
func (s *Service) Close() {
	s.gate.Lock()
	s.stop()
	s.gate.Unlock()
	s.workers.Wait()
}

// Only start work while admission is open. Close must never race a new Add
// to an empty group, even when the caller's context outlives the service.
func (s *Service) startLookup(run func()) bool {
	s.gate.Lock()
	defer s.gate.Unlock()
	if s.lifetime.Err() != nil {
		return false
	}
	s.workers.Go(run)
	return true
}

// Enrich only the caller's display copy. The whole page has one time budget.
// Concurrent views and notifications share work, even after a caller stops waiting.
func (s *Service) Enrich(ctx context.Context, user domain.User, items []domain.AppointmentHistory) {
	s.EnrichPreview(ctx, user, items, len(items))
}

// EnrichPreview checks the whole batch for namesakes, including rows beyond
// the notification cutoff, but only looks up doctors in the preview.
func (s *Service) EnrichPreview(ctx context.Context, user domain.User, items []domain.AppointmentHistory, limit int) {
	for i := range items {
		items[i].Rating = nil
	}
	if s == nil || !user.Ratings.UsesZnanyLekarz() || ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, DisplayTimeout)
	defer cancel()
	// One viewer can be waiting on another owner's shared lookup. Invalidate
	// only this display on opt-out. The initiator controls the HTTP request.
	var revoked atomic.Bool
	view := &pendingRequest{user.ID, func() { revoked.Store(true) }}
	s.pending.Store(view, struct{}{})
	defer func() {
		s.pending.Delete(view)
		if revoked.Load() {
			for i := range items {
				items[i].Rating = nil
			}
		}
	}()
	s.ids.observe(len(items), func(i int) domain.Appointment { return items[i].Appointment })
	items = items[:max(0, min(limit, len(items)))]
	type result struct {
		slug string
		p    profile
	}
	results := make(chan result, len(items))
	userID := user.ID
	groups := make(map[string][]int)
	for i, item := range items {
		slug := profiles.Slug(item.DoctorName)
		if slug == "" || profiles.Normalize(item.CityName) == "" || serviceSpecialty(item.ServiceName) == "" || s.ids.ambiguous(item.Appointment) {
			continue
		}
		if _, ok := groups[slug]; !ok {
			if !s.startLookup(func() {
				value, _, _ := s.requests.Do(slug, func() (any, error) { return s.lookup(userID, slug), nil })
				results <- result{slug, value.(profile)}
			}) {
				return
			}
		}
		groups[slug] = append(groups[slug], i)
	}
	checked := false
	for range len(groups) {
		select {
		case <-ctx.Done():
			return
		case r := <-results:
			// Check local consent once before revealing any cached result.
			// Keep completed ratings when a slower profile runs out of time.
			if !checked && r.p.Reviews > 0 {
				current, err := s.db.UserByID(ctx, user.ID)
				if err != nil || !current.IsActive() || !current.Ratings.UsesZnanyLekarz() {
					return
				}
				checked = true
			}
			for _, i := range groups[r.slug] {
				items[i].Rating = s.rating(r.p, r.slug, items[i].Appointment)
			}
		}
	}
}

func (s *Service) rating(p profile, slug string, a domain.Appointment) *domain.DoctorRating {
	if !p.matches(a) || s.ids.ambiguous(a) {
		return nil
	}
	return &domain.DoctorRating{Source: source, URL: profileBase + slug, Score: p.Score, Reviews: p.Reviews}
}

func (s *Service) cached(ctx context.Context, slug string) (profile, bool) {
	raw, err := s.db.DoctorProfile(ctx, source, slug, time.Now())
	if err == nil {
		var p profile
		if json.Unmarshal([]byte(raw), &p) == nil {
			return p, true
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		if ctx.Err() == nil {
			slog.Warn("Doctor rating cache read failed", "source", source)
		}
		return profile{}, true // Don't send a request on a cache outage.
	}
	return profile{}, false
}

type pendingRequest struct {
	userID int64
	cancel context.CancelFunc
}

// SettingsChanged is called after a successful save. Cancel outstanding
// requests, including those waiting for the limiter or a TLS connection.
// A request that already sent its bytes cannot be recalled.
func (s *Service) SettingsChanged(userID int64, changes domain.RatingChanges) {
	if s == nil {
		return
	}
	disabled := func(value *bool) bool { return value != nil && !*value }
	if !disabled(changes.Enabled) && !disabled(changes.ZnanyLekarz) {
		return
	}
	s.directoryMu.Lock()
	delete(s.directories, userID)
	s.directoryMu.Unlock()
	s.pending.Range(func(key, _ any) bool {
		req := key.(*pendingRequest)
		if req.userID == userID {
			req.cancel()
		}
		return true
	})
}

func (s *Service) lookup(userID int64, slug string) profile {
	// Limit queued work as well as request rate. A full history page has 24 slots.
	ctx, cancel := context.WithTimeout(s.lifetime, 17*time.Second)
	defer cancel()
	if p, ok := s.cached(ctx, slug); ok {
		return p
	}
	if s.provider == nil || time.Now().Unix() < s.retryAfter.Load() {
		return profile{}
	}
	// Register before reading consent: opt-outs either cancel this request
	// or are already visible to the database read.
	req := &pendingRequest{userID, cancel}
	s.pending.Store(req, struct{}{})
	defer s.pending.Delete(req)
	current, err := s.db.UserByID(ctx, userID)
	if err != nil || !current.IsActive() || !current.Ratings.UsesZnanyLekarz() {
		return profile{}
	}
	// No database wait between the rate limit and starting the HTTP request.
	if s.limit.Wait(ctx) != nil || ctx.Err() != nil || time.Now().Unix() < s.retryAfter.Load() {
		return profile{}
	}
	dataProfile, err := s.provider.Lookup(ctx, slug)
	p := profile(dataProfile)
	if err != nil {
		p = profile{}
	}
	ttl := 7 * 24 * time.Hour
	switch {
	case errors.Is(err, profiles.ErrLimited):
		s.retryAfter.Store(time.Now().Add(time.Hour).Unix())
		ttl = time.Hour
	case err != nil:
		ttl = 15 * time.Minute
	case p.Reviews == 0:
		ttl = 24 * time.Hour
	}
	// A user's cancellation cannot undo an already received provider cooldown.
	if ctx.Err() != nil {
		return profile{}
	}
	data, _ := json.Marshal(p)
	if err := s.db.SaveDoctorProfile(ctx, source, slug, string(data), time.Now().Add(ttl)); err != nil {
		slog.Warn("Doctor rating cache write failed", "source", source)
	}
	return p
}

func watchItem(w domain.Watch) domain.AppointmentHistory {
	var item domain.AppointmentHistory
	if w.DoctorMode == domain.DoctorModeExact {
		item.Appointment = domain.Appointment{DoctorName: w.DoctorName, CityID: w.CityID, CityName: w.CityName, ServiceName: w.ServiceName}
		if w.DoctorID != nil {
			item.DoctorID = *w.DoctorID
		}
	}
	return item
}

func (s *Service) ForWatch(ctx context.Context, user domain.User, w domain.Watch) *domain.DoctorRating {
	items := []domain.AppointmentHistory{watchItem(w)}
	s.Enrich(ctx, user, items)
	return items[0].Rating
}

// CachedWatches runs on the serial Telegram update loop. Use one short local
// budget for the entire list and never join an in-flight network lookup.
func (s *Service) CachedWatches(ctx context.Context, prefs domain.RatingSettings, watches []domain.Watch) []*domain.DoctorRating {
	result := make([]*domain.DoctorRating, len(watches))
	if s == nil || !prefs.UsesZnanyLekarz() {
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	items := make([]domain.AppointmentHistory, len(watches))
	for i, w := range watches {
		items[i] = watchItem(w)
	}
	s.ids.observe(len(items), func(i int) domain.Appointment { return items[i].Appointment })
	cachedProfiles := make(map[string]profile)
	for i, item := range items {
		if ctx.Err() != nil {
			break
		}
		slug := profiles.Slug(item.DoctorName)
		if slug == "" {
			continue
		}
		p, ok := cachedProfiles[slug]
		if !ok {
			p, _ = s.cached(ctx, slug)
			cachedProfiles[slug] = p
		}
		result[i] = s.rating(p, slug, item.Appointment)
	}
	return result
}
