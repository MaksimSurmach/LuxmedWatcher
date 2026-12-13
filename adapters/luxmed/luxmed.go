// Package luxmed supplies the built-in patient portal and isolated Chromium profiles.
package luxmed

import (
	"strconv"

	provider "github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
)

// New creates a fresh client for one saved account.
func New(raw bool) portal.Client { return provider.NewHTTPClient(raw) }

// SharedBrowser binds a worker to one numeric profile. The caller owns the worker.
func SharedBrowser(id int64, api, viewer, key string) (portal.Browser, error) {
	return provider.NewRoutedBrowser(id, provider.BrowserRoute{Shared: true, API: api + "/accounts/" + strconv.FormatInt(id, 10)}, viewer, key)
}
