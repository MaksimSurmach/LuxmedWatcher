package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/observability"
	"github.com/maksimsurmach/luxmed-watcher/internal/webauth"
)

type interfaceStore interface {
	InterfaceSettings(context.Context) (map[string]bool, error)
	SaveInterfaceSetting(context.Context, string, bool) error
}

// An enabled interface has a cancellable lifetime. Disabling it closes
// viewers and polling without disturbing the engine or the public listener.
type interfaceState struct {
	mode     string
	lifetime context.Context
	stop     context.CancelFunc
	changed  chan struct{}
	revoke   func()
}

type interfaces struct {
	mu     sync.Mutex
	ctx    context.Context
	db     interfaceStore
	health *observability.Adapters
	local  *webauth.Local
	states map[string]*interfaceState
}

func newInterfaces(ctx context.Context, cfg Config, db interfaceStore, health *observability.Adapters) (*interfaces, error) {
	saved, err := db.InterfaceSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("read interface settings: %w", err)
	}
	i := &interfaces{ctx: ctx, db: db, health: health, states: map[string]*interfaceState{}}
	if cfg.LocalLogin && cfg.webConfigured() {
		i.local = &webauth.Local{Origin: cfg.Origin}
	}
	for name, available := range map[string]bool{
		"web":      cfg.webConfigured(),
		"mini":     cfg.MiniAppURL != "" && cfg.TelegramToken != "",
		"telegram": cfg.TelegramToken != "",
	} {
		mode := cfg.InterfaceModes[name]
		if mode != "disabled" {
			if !available {
				mode = "unavailable"
			} else if enabled, ok := saved[name]; ok {
				mode = "off"
				if enabled {
					mode = "on"
				}
			}
		}
		state := &interfaceState{mode: mode, changed: make(chan struct{})}
		i.states[name] = state
		if mode == "on" {
			state.lifetime, state.stop = context.WithCancel(ctx)
		}
		i.report(name, state)
	}
	return i, nil
}

func (i *interfaces) report(name string, state *interfaceState) {
	status := "disabled"
	if state.mode == "unavailable" {
		status = "unavailable"
	}
	if state.mode == "on" {
		status = "ready"
		if name == "telegram" {
			status = "starting"
		}
	}
	i.health.Set(name, status)
	if name != "telegram" {
		status = "disabled"
		for _, n := range []string{"web", "mini"} {
			if s := i.states[n]; s != nil && s.lifetime != nil {
				status = "ready"
			}
		}
		i.health.Set("dashboard", status)
	}
}

func (i *interfaces) Status() map[string]string {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := make(map[string]string, len(i.states))
	for name, s := range i.states {
		out[name] = s.mode
	}
	return out
}

func (i *interfaces) Watch(name string) (context.Context, <-chan struct{}) {
	i.mu.Lock()
	defer i.mu.Unlock()
	state := i.states[name]
	if state == nil {
		return nil, nil
	}
	return state.lifetime, state.changed
}

func (i *interfaces) Lifetime(name string) context.Context {
	ctx, _ := i.Watch(name)
	return ctx
}

func (i *interfaces) Set(name string, enabled bool) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	s := i.states[name]
	if s == nil {
		return errors.New("unknown interface")
	}
	switch s.mode {
	case "disabled":
		return fmt.Errorf("%s is disabled by deployment policy", name)
	case "unavailable":
		return fmt.Errorf("%s is not configured", name)
	}
	ctx, cancel := context.WithTimeout(i.ctx, 5*time.Second)
	defer cancel()
	if err := i.db.SaveInterfaceSetting(ctx, name, enabled); err != nil {
		return fmt.Errorf("save %s state: %w", name, err)
	}
	// An explicit choice also overrides future defaults when it matches
	// today's mode. Do not rotate sessions or interrupt polling in that case.
	if (s.lifetime != nil) == enabled {
		return nil
	}
	if enabled {
		s.mode = "on"
		s.lifetime, s.stop = context.WithCancel(i.ctx)
	} else {
		s.stop()
		s.lifetime, s.stop = nil, nil
		s.mode = "off"
		if s.revoke != nil {
			s.revoke()
		}
	}
	close(s.changed)
	s.changed = make(chan struct{})
	i.report(name, s)
	return nil
}

func (i *interfaces) LoginCode() (string, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.states["web"].lifetime == nil {
		return "", errors.New("web is not enabled")
	}
	if i.local == nil {
		return "", errors.New("local sign-in is unavailable, use your identity provider")
	}
	return i.local.Issue(), nil
}
