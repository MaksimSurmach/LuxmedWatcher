package observability

import (
	"maps"
	"regexp"
	"sync"
)

// Adapters tracks coarse service state for the unauthenticated diagnostics
// endpoint. The zero value is ready to use. Use static adapter names only,
// never account IDs, destination addresses, or provider error messages.
type Adapters struct {
	mu     sync.Mutex
	states map[string]string
}

var adapterName = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,62}$`)

// Set reports one adapter's lifecycle state without affecting DB readiness.
func (a *Adapters) Set(name, status string) {
	if a == nil || !adapterName.MatchString(name) {
		return
	}
	switch status {
	case "starting", "ready", "running", "disabled", "degraded", "failed", "stopped", "unavailable":
	default:
		status = "unknown"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.states == nil {
		a.states = make(map[string]string)
	}
	a.states[name] = status
}

// Take a copy so a slow diagnostics client cannot block state updates.
func (a *Adapters) snapshot() map[string]string {
	if a == nil {
		return map[string]string{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.states == nil {
		return map[string]string{}
	}
	return maps.Clone(a.states)
}
