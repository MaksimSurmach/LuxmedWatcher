package model

import "errors"

// ErrWatchChanged indicates a lost compare-and-swap on a search configuration.
var ErrWatchChanged = errors.New("search configuration changed")

// ErrWatchNotFound hides missing and inaccessible searches.
var ErrWatchNotFound = errors.New("search not found")

// ErrWatchFilters accompanies a display-only watch. Only deletion is safe.
var ErrWatchFilters = errors.New("unreadable stored watch filters")

// WatchErrorInvalidFilters marks a paused search whose stored filters cannot
// be read. Owners can see and delete it; it never runs, resumes or books.
const WatchErrorInvalidFilters = "invalid_filters"
