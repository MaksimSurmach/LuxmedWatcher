package watcher

import "github.com/maksimsurmach/luxmed-watcher/internal/scheduler"

// Session operations return these errors for local checks. Provider errors
// can be matched separately via the watcher/portal package.
var (
	ErrRateLimited = scheduler.ErrRateLimited
	ErrInactive    = scheduler.ErrInactive
	ErrNoAccount   = scheduler.ErrNoAccount
)
