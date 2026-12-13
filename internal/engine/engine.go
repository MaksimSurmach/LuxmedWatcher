// Package engine assembles one account coordinator, delivery loop and scheduler.
// Channel processes must run against this instance, never start a second owner.
package engine

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/ratings"
	"github.com/maksimsurmach/luxmed-watcher/internal/scheduler"
	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

var ErrAlreadyRun = errors.New("watcher engine already started")

type Config struct {
	MinimumInterval, NotificationCooldown, HistoryRetention time.Duration
	RecoverEpoch                                            int64
	Logger                                                  *slog.Logger
	Factory                                                 portal.Factory
	Senders                                                 map[delivery.Route]delivery.Sender
}

type Options struct {
	Config
	Browsers    map[int64]portal.Browser
	Notifier    scheduler.Notifier
	Ratings     *ratings.Service
	RawPayloads bool
}

type Host struct {
	Runner       *scheduler.Runner
	Ratings      *ratings.Service
	Watches      watches.Service
	DB           store.EngineBackend
	scheduler    *scheduler.Scheduler
	owner        store.Owner
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}
	heartbeatErr error
	gate         sync.Mutex
	started      bool
	active       sync.WaitGroup
	closeOnce    sync.Once
	closeErr     error
}

func Open(ctx context.Context, db store.EngineBackend, key *security.Cryptor, cfg Options) (*Host, error) {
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
	runner.UseDelivery(cfg.Ratings.WrapSenders(cfg.Senders))
	if cfg.Ratings != nil {
		runner.ObserveDoctors = cfg.Ratings.ObserveAppointments
	}
	h := &Host{Runner: runner, Ratings: cfg.Ratings, DB: db, owner: owner, ctx: run, cancel: cancel, done: make(chan struct{}),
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

// Begin links a request lifetime to the owner without losing the caller's
// values or deadline. Admission and Close share a gate so Wait never races with
// a positive Add on an empty group.
func (h *Host) Begin(ctx context.Context) (context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	h.gate.Lock()
	defer h.gate.Unlock()
	if err := h.ctx.Err(); err != nil {
		return nil, nil, err
	}
	h.active.Add(1)
	request, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(h.ctx, cancel)
	return request, func() {
		stop()
		cancel()
		h.active.Done()
	}, nil
}

func (h *Host) Run() error {
	h.gate.Lock()
	if h.started {
		h.gate.Unlock()
		return ErrAlreadyRun
	}
	if err := h.ctx.Err(); err != nil {
		h.gate.Unlock()
		<-h.done
		if h.heartbeatErr != nil {
			return h.heartbeatErr
		}
		return err
	}
	h.started = true
	h.active.Add(1)
	h.gate.Unlock()
	defer h.active.Done()
	h.scheduler.Run(h.ctx)
	<-h.done
	return h.heartbeatErr
}

// Close releases the epoch after all work has stopped. The caller owns the database.
func (h *Host) Close() error {
	h.closeOnce.Do(func() {
		h.gate.Lock()
		h.cancel()
		h.gate.Unlock()
		h.active.Wait()
		if h.Ratings != nil {
			h.Ratings.Close()
		}
		<-h.done
		ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		h.closeErr = h.owner.Release(ctx)
	})
	return h.closeErr
}
