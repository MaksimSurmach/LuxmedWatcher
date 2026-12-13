// Package ratings decorates visible appointments independently of monitoring and booking.
package ratings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/storage"
	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"
)

type Service struct {
	lifetime   context.Context
	db         *storage.DB
	client     *http.Client
	limit      *rate.Limiter
	requests   singleflight.Group
	retryAfter atomic.Int64
}

func New(ctx context.Context, db *storage.DB) *Service {
	return &Service{
		lifetime: ctx, db: db,
		client: &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		limit:  rate.NewLimiter(rate.Every(500*time.Millisecond), 1),
	}
}

// Enrich only the caller's display copy. The whole page has one time budget.
// Concurrent views and notifications share work, even after a caller stops waiting.
func (s *Service) Enrich(ctx context.Context, prefs domain.RatingSettings, items []domain.AppointmentHistory) {
	if s == nil || !prefs.Enabled || !prefs.ZnanyLekarz || ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	type result struct {
		slug string
		p    profile
	}
	results := make(chan result, len(items))
	groups := make(map[string][]int)
	for i, item := range items {
		slug := profileSlug(item.DoctorName)
		if slug == "" || normalize(item.CityName) == "" {
			continue
		}
		if _, ok := groups[slug]; !ok {
			go func() {
				value, _, _ := s.requests.Do(slug, func() (any, error) { return s.lookup(slug), nil })
				results <- result{slug, value.(profile)}
			}()
		}
		groups[slug] = append(groups[slug], i)
	}
	for range len(groups) {
		select {
		case <-ctx.Done():
			return
		case r := <-results:
			for _, i := range groups[r.slug] {
				if r.p.matches(items[i].Appointment) {
					items[i].Rating = &domain.DoctorRating{Source: source, URL: profileBase + r.slug, Score: r.p.Score, Reviews: r.p.Reviews}
				}
			}
		}
	}
}

func (s *Service) lookup(slug string) profile {
	// Limit queued work as well as request rate. A full history page has 24 slots.
	ctx, cancel := context.WithTimeout(s.lifetime, 17*time.Second)
	defer cancel()
	raw, err := s.db.DoctorProfile(ctx, source, slug, time.Now())
	if err == nil {
		var p profile
		if json.Unmarshal([]byte(raw), &p) == nil {
			return p
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		slog.Warn("Doctor rating cache read failed", "source", source)
		return profile{}
	}
	if time.Now().Unix() < s.retryAfter.Load() || s.limit.Wait(ctx) != nil || time.Now().Unix() < s.retryAfter.Load() {
		return profile{}
	}
	p, err := fetchProfile(ctx, s.client, slug)
	ttl := 7 * 24 * time.Hour
	switch {
	case errors.Is(err, errLimited):
		s.retryAfter.Store(time.Now().Add(time.Hour).Unix())
		ttl = time.Hour
	case err != nil:
		ttl = 15 * time.Minute
	case p.Reviews == 0:
		ttl = 24 * time.Hour
	}
	data, _ := json.Marshal(p)
	if err := s.db.SaveDoctorProfile(ctx, source, slug, string(data), time.Now().Add(ttl)); err != nil {
		slog.Warn("Doctor rating cache write failed", "source", source)
	}
	return p
}

func (s *Service) ForWatch(ctx context.Context, prefs domain.RatingSettings, w domain.Watch) *domain.DoctorRating {
	if w.DoctorMode != domain.DoctorModeExact {
		return nil
	}
	items := []domain.AppointmentHistory{{Appointment: domain.Appointment{DoctorName: w.DoctorName, CityName: w.CityName, ServiceName: w.ServiceName}}}
	s.Enrich(ctx, prefs, items)
	return items[0].Rating
}

// A title or an ASCII slug alone cannot identify a doctor. Compare the
// untransliterated full name and city, and reject known specialty conflicts.
func (p profile) matches(a domain.Appointment) bool {
	if p.Name == "" || p.Name != doctorName(a.DoctorName) || p.City != normalize(a.CityName) || p.Specialty == "" || p.Score < 1 || p.Score > 5 || p.Reviews < 1 {
		return false
	}
	for _, word := range strings.Fields(normalize(a.ServiceName)) {
		if stem, ok := strings.CutSuffix(word, "iczna"); ok && strings.HasSuffix(stem, "log") {
			return p.Specialty == stem
		}
		if specialty := consultations[word]; specialty != "" {
			return p.Specialty == specialty
		}
	}
	return true
}

var consultations = map[string]string{
	"internistyczna": "internista", "pediatryczna": "pediatra", "ortopedyczna": "ortopeda",
	"okulistyczna": "okulista", "chirurgiczna": "chirurg", "psychiatryczna": "psychiatra",
}
