// Package engine assembles one account coordinator, delivery loop and scheduler.
// Channel processes must run against this instance, never start a second owner.
package engine

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/scheduler"
	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

type Backend interface {
	store.Operations
	watches.Store
	ResolveIdentity(context.Context, string, string) (model.User, error)
	ForgetCredentials(context.Context, model.User) error
	RecentHistory(context.Context, int64, int, int) ([]model.AppointmentHistory, error)
	HideAppointmentHistory(context.Context, int64, int64) error
	SavePreferences(context.Context, int64, string, model.City, model.RatingChanges) error
	City(context.Context, int) (model.City, error)
}

type Config struct {
	MinimumInterval, NotificationCooldown, HistoryRetention time.Duration
	RecoverEpoch                                            int64
	Logger                                                  *slog.Logger
	Factory                                                 portal.Factory
	Senders                                                 map[delivery.Route]delivery.Sender
}

type Options struct {
	Config
	Browsers       map[int64]*luxmed.Browser
	Notifier       scheduler.Notifier
	ObserveDoctors func([]model.Appointment)
	RawPayloads    bool
}

type Host struct {
	Runner       *scheduler.Runner
	Watches      watches.Service
	DB           Backend
	scheduler    *scheduler.Scheduler
	owner        store.Owner
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}
	heartbeatErr error
	closeOnce    sync.Once
	closeErr     error
}

func Open(ctx context.Context, db Backend, key *security.Cryptor, cfg Options) (*Host, error) {
	if db == nil || key == nil || cfg.MinimumInterval <= 0 || cfg.NotificationCooldown < 0 || cfg.HistoryRetention < 0 || cfg.RecoverEpoch < 0 {
		return nil, errors.New("invalid engine configuration")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	for route, sender := range cfg.Senders {
		if route.Channel == "" || route.Instance == "" || sender == nil {
			return nil, errors.New("invalid delivery route")
		}
	}
	if cfg.RecoverEpoch > 0 {
		if err := db.RecoverOwner(ctx, cfg.RecoverEpoch); err != nil {
			return nil, err
		}
	}
	owner, err := db.AcquireOwner(ctx)
	if err != nil {
		return nil, err
	}
	run, cancel := context.WithCancel(ctx)
	runner := scheduler.NewRunner(db, key, cfg.Notifier, cfg.MinimumInterval, cfg.NotificationCooldown, cfg.RawPayloads)
	runner.UseBrowsers(cfg.Browsers)
	if cfg.Factory != nil {
		runner.UsePortal(cfg.Factory)
	}
	runner.UseDelivery(cfg.Senders)
	runner.ObserveDoctors = cfg.ObserveDoctors
	h := &Host{Runner: runner, DB: db, owner: owner, ctx: run, cancel: cancel, done: make(chan struct{}),
		Watches:   watches.Service{Store: db, CheckAccount: runner.CheckWatchAccount, MinimumInterval: cfg.MinimumInterval},
		scheduler: scheduler.New(db, runner, 15*time.Second, cfg.HistoryRetention, cfg.Logger)}
	go func() {
		defer close(h.done)
		h.heartbeatErr = owner.Run(run)
		cancel()
	}()
	return h, nil
}

func (h *Host) Context() context.Context { return h.ctx }
func (h *Host) Run() error {
	h.scheduler.Run(h.ctx)
	<-h.done
	return h.heartbeatErr
}

// Close releases the epoch after all work has stopped. The caller owns the database.
func (h *Host) Close() error {
	h.closeOnce.Do(func() {
		h.cancel()
		<-h.done
		ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		h.closeErr = h.owner.Release(ctx)
	})
	return h.closeErr
}
