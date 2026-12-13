package model

import "errors"

// ErrWatchChanged indicates a lost compare-and-swap on a search configuration.
var ErrWatchChanged = errors.New("search configuration changed")
