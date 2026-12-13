// Package core is the in-process API for trusted hosts. A host verifies
// transport credentials before passing an issuer and subject to Session.
package core

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/engine"
	"github.com/maksimsurmach/luxmed-watcher/internal/ratings"
	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	profiles "github.com/maksimsurmach/luxmed-watcher/watcher/ratings"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// Backend is composed of the transactional ports and user-scoped queries.
// Hosts close their own backend after Close.
type Backend = store.EngineBackend

// ErrAlreadyRun signals a duplicate call to Engine.Run.
var ErrAlreadyRun = engine.ErrAlreadyRun

type Config struct {
	// ZnanyLekarz enables the optional provider for consenting users. The backend
	// must implement ratings.Cache. A nil provider disables all profile work.
	ZnanyLekarz                                             profiles.ZnanyLekarz
	Workers                                                 map[int64]portal.Browser
	Viewer                                                  ViewerIssuer
	RecoverEpoch                                            int64
	MasterKey                                               []byte
	MinimumInterval, NotificationCooldown, HistoryRetention time.Duration
	Logger                                                  *slog.Logger
	Factory                                                 portal.Factory
	Senders                                                 map[delivery.Route]delivery.Sender
}

type Engine struct {
	host    *engine.Host
	workers map[int64]portal.Browser
	viewer  ViewerIssuer
}

// Open acquires exclusive ownership. Parent cancellation stops both workers
// and renewal. Call Run once, then Close even if Run reports a lost epoch.
func Open(parent context.Context, db Backend, cfg Config) (*Engine, error) {
	if len(cfg.MasterKey) != 32 {
		return nil, errors.New("expected a 32-byte Watcher master key")
	}
	key, err := security.NewCryptor(cfg.MasterKey)
	if err != nil {
		return nil, err
	}
	browsers, err := workers(cfg)
	if err != nil {
		return nil, err
	}
	var service *ratings.Service
	if cfg.ZnanyLekarz != nil {
		cache, ok := db.(ratings.Store)
		if !ok {
			return nil, errors.New("ZnanyLekarz requires a ratings.Cache backend")
		}
		service = ratings.New(parent, cache, cfg.ZnanyLekarz)
	}
	h, err := engine.Open(parent, db, key, engine.Options{Browsers: browsers, Ratings: service, Config: engine.Config{RecoverEpoch: cfg.RecoverEpoch,
		MinimumInterval: cfg.MinimumInterval, NotificationCooldown: cfg.NotificationCooldown,
		HistoryRetention: cfg.HistoryRetention, Logger: cfg.Logger, Factory: cfg.Factory, Senders: cfg.Senders}})
	if err != nil {
		if service != nil {
			service.Close()
		}
		return nil, err
	}
	return Attach(h, browsers, cfg.Viewer), nil
}

// Attach builds a session façade for the process that already owns the host.
func Attach(h *engine.Host, browsers map[int64]portal.Browser, viewer ViewerIssuer) *Engine {
	return &Engine{host: h, workers: browsers, viewer: viewer}
}

func (e *Engine) Run() error { return e.host.Run() }

// Close cancels and drains workers and session operations before releasing
// ownership. Call from the host, outside engine callbacks.
func (e *Engine) Close() error { return e.host.Close() }

// Session carries a verified external identity, never an owner ID from input.
// Every operation checks that the binding and user are still active.
type Session struct {
	workers         map[int64]portal.Browser
	viewer          ViewerIssuer
	h               *engine.Host
	issuer, subject string
	owner           int64
}

func (e *Engine) Session(ctx context.Context, issuer, subject string) (*Session, error) {
	s := &Session{h: e.host, workers: e.workers, viewer: e.viewer, issuer: issuer, subject: subject}
	_, u, done, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	s.owner = u.ID
	return s, nil
}

// begin keeps identity resolution and the whole operation in one admission.
// Every successful caller must defer done and pass the linked context onward.
func (s *Session) begin(ctx context.Context) (context.Context, model.User, func(), error) {
	ctx, done, err := s.h.Begin(ctx)
	if err != nil {
		return nil, model.User{}, nil, err
	}
	u, err := s.h.DB.ResolveIdentity(ctx, s.issuer, s.subject)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && (!u.IsActive() || s.owner != 0 && u.ID != s.owner) {
		err = watches.ErrForbidden
	}
	if err != nil {
		done()
		return nil, model.User{}, nil, err
	}
	return ctx, u, done, nil
}

func (s *Session) Watches(ctx context.Context) ([]model.Watch, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	return s.h.DB.WatchesByUser(ctx, u.ID)
}

func (s *Session) CreateWatch(ctx context.Context, w model.Watch) (int64, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer done()
	return s.h.Watches.Create(ctx, u, w)
}

func (s *Session) UpdateFilters(ctx context.Context, w model.Watch) error {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	return s.h.Watches.UpdateFilters(ctx, u, w)
}

func (s *Session) SetAutoBook(ctx context.Context, id, version int64, enabled bool) error {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	return s.h.Watches.SetAutoBook(ctx, u, id, version, enabled)
}

func (s *Session) SetStatus(ctx context.Context, id, version int64, status model.WatchStatus) error {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	return s.h.Watches.SetStatus(ctx, u, id, version, status)
}

func (s *Session) CheckNow(ctx context.Context, id int64) (int, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer done()
	w, err := s.h.Watches.Get(ctx, u, id)
	if err != nil {
		return 0, err
	}
	return s.h.Runner.ManualCheck(ctx, w)
}

func (s *Session) Slots(ctx context.Context, limit, offset int) ([]model.AppointmentHistory, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if !validPage(limit, offset) {
		return nil, watches.ErrInvalid
	}
	items, err := s.h.DB.RecentHistory(ctx, u.ID, limit, offset)
	redactHistory(items)
	if err == nil && s.h.Ratings != nil && u.Ratings.UsesZnanyLekarz() {
		// Recent history can contain expired or hidden rows. Enrich only the
		// subset whose availability the store can still confirm.
		ids := make([]int64, 0, len(items))
		for _, row := range items {
			ids = append(ids, row.ID)
		}
		if visible, e := s.h.DB.HistoryByIDs(ctx, u.ID, time.Now(), ids); e == nil {
			s.h.Ratings.Enrich(ctx, u, visible)
			byID := make(map[int64]*model.DoctorRating, len(visible))
			for _, row := range visible {
				byID[row.ID] = row.Rating
			}
			for i := range items {
				items[i].Rating = byID[items[i].ID]
			}
		}
	}
	return items, err
}

func (s *Session) HideSlot(ctx context.Context, id int64) error {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	return s.h.DB.HideAppointmentHistory(ctx, u.ID, id)
}

func (s *Session) BookSlot(ctx context.Context, id int64) (model.Booking, error) {
	b, _, err := s.BookSlotResult(ctx, id)
	return b, err
}

// BookSlotResult also reports whether this booking was already recorded.
func (s *Session) BookSlotResult(ctx context.Context, id int64) (model.Booking, bool, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return model.Booking{}, false, err
	}
	defer done()
	return BookSlot(ctx, s.h.Runner, u, id)
}

type Booker interface {
	BookSlot(context.Context, model.User, int64) (model.Booking, bool, error)
}

// BookSlot returns a display result. The attempt key never leaves the coordinator.
func BookSlot(ctx context.Context, runner Booker, u model.User, id int64) (model.Booking, bool, error) {
	if !u.IsActive() || id <= 0 {
		return model.Booking{}, false, watches.ErrForbidden
	}
	b, existing, err := runner.BookSlot(ctx, u, id)
	b.AttemptKey = ""
	return b, existing, err
}

func (s *Session) Bookings(ctx context.Context) ([]model.Booking, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	bs, err := s.h.DB.UserBookings(ctx, u.ID, time.Now())
	for i := range bs {
		bs[i].AttemptKey = ""
	}
	return bs, err
}

func (s *Session) SetReminders(ctx context.Context, id int64, enabled bool) error {
	_, err := s.UpdateReminders(ctx, id, enabled)
	return err
}

func (s *Session) UpdateReminders(ctx context.Context, id int64, enabled bool) (model.Booking, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return model.Booking{}, err
	}
	defer done()
	return UpdateReminders(ctx, s.h.DB, u, id, enabled)
}

type Reminders interface {
	SetBookingReminders(context.Context, int64, int64, bool, time.Time) (model.Booking, error)
}

func UpdateReminders(ctx context.Context, db Reminders, u model.User, id int64, enabled bool) (model.Booking, error) {
	if !u.IsActive() || id <= 0 {
		return model.Booking{}, watches.ErrForbidden
	}
	b, err := db.SetBookingReminders(ctx, u.ID, id, enabled, time.Now())
	b.AttemptKey = ""
	return b, err
}

func (s *Session) SignIn(ctx context.Context, creds portal.Credentials) error {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	return s.h.Runner.SaveCredentials(ctx, u, creds)
}

func (s *Session) CheckAccess(ctx context.Context) error {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	return s.h.Runner.CheckWatchAccount(ctx, u)
}

func (s *Session) ForgetCredentials(ctx context.Context) error {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	return s.h.DB.ForgetCredentials(ctx, u)
}

func (s *Session) Preferences(ctx context.Context, locale string, cityID int, changes model.RatingChanges) error {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	return SavePreferences(ctx, s.h.DB, s.h.Ratings, u, locale, cityID, changes)
}

type PreferenceStore interface {
	City(context.Context, int) (model.City, error)
	SavePreferences(context.Context, int64, string, model.City, model.RatingChanges) error
}

func SavePreferences(ctx context.Context, db PreferenceStore, service *ratings.Service, u model.User, locale string, cityID int, changes model.RatingChanges) error {
	if !u.IsActive() {
		return watches.ErrForbidden
	}
	var err error
	switch locale {
	case "en", "pl", "ru", "be", "uk":
	default:
		return watches.ErrInvalid
	}
	var city model.City
	if cityID != 0 {
		city, err = db.City(ctx, cityID)
		if err != nil {
			return err
		}
	}
	if err := db.SavePreferences(ctx, u.ID, locale, city, changes); err != nil {
		return err
	}
	service.SettingsChanged(u.ID, changes)
	return nil
}

func catalog[T any](ctx context.Context, s *Session, lookup func(context.Context, portal.Client) (T, error)) (T, error) {
	var value T
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return value, err
	}
	defer done()
	err = s.h.Runner.WithLuxMedClient(ctx, u, func(c portal.Client) error {
		var e error
		value, e = lookup(ctx, c)
		return e
	})
	return value, err
}

func (s *Session) Cities(ctx context.Context) ([]model.City, error) {
	return catalog(ctx, s, func(ctx context.Context, c portal.Client) ([]model.City, error) {
		cities, err := c.GetCities(ctx)
		if err != nil {
			return nil, err
		}
		// Preferences and favorites resolve names via the local catalog.
		return cities, s.h.DB.UpsertCities(ctx, cities)
	})
}

func (s *Session) Services(ctx context.Context) ([]model.Service, error) {
	return catalog(ctx, s, func(ctx context.Context, c portal.Client) ([]model.Service, error) { return c.GetServices(ctx) })
}

func (s *Session) Providers(ctx context.Context, cityID, serviceID int) (model.DoctorsAndFacilities, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return model.DoctorsAndFacilities{}, err
	}
	defer done()
	return Catalog{Store: s.h.DB, User: u, Portal: s.h.Runner, Ratings: s.h.Ratings}.Providers(ctx, cityID, serviceID)
}
