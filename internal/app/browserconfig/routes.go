// Package browserconfig resolves profile routes for the Watcher host.
package browserconfig

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
)

// FromEnv returns nil for the legacy single-worker or no-browser modes.
func FromEnv() (map[int64]viewer.Route, error) {
	raw := strings.TrimSpace(os.Getenv("LUXMED_BROWSER_ROUTES"))
	if os.Getenv("LUXMED_BROWSER_SHARED") != "1" {
		return dedicated(raw)
	}
	if raw != "" {
		return nil, errors.New("shared workers take account IDs from LUXMED_BROWSER_ACCOUNT_IDS")
	}
	return shared(strings.TrimSpace(os.Getenv("LUXMED_BROWSER_API_URL")), os.Getenv("LUXMED_BROWSER_VIEWER_URL"),
		accountIDs())
}

func dedicated(raw string) (map[int64]viewer.Route, error) {
	if raw == "" {
		return nil, nil
	}
	invalid := errors.New("LUXMED_BROWSER_ROUTES must map distinct Telegram IDs to private HTTP browser workers")
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return nil, invalid
	}
	routes := make(map[int64]viewer.Route)
	used := make(map[string]bool)
	for dec.More() {
		token, err := dec.Token()
		text, ok := token.(string)
		id, idErr := strconv.ParseInt(text, 10, 64)
		if err != nil || !ok || idErr != nil || id <= 0 || text != strconv.FormatInt(id, 10) {
			return nil, invalid
		}
		if _, duplicate := routes[id]; duplicate {
			return nil, invalid
		}
		var route viewer.Route
		if err := dec.Decode(&route); err != nil {
			return nil, invalid
		}
		api, display := viewer.WorkerEndpoint(route.API, ""), viewer.WorkerEndpoint(route.Viewer, "/vnc")
		if api == nil || display == nil || !strings.EqualFold(api.Hostname(), display.Hostname()) {
			return nil, invalid
		}
		host := strings.ToLower(api.Hostname())
		if api.Port() == display.Port() || used[host] {
			return nil, invalid
		}
		used[host] = true
		routes[id] = route
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') || len(routes) == 0 {
		return nil, invalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, invalid
	}
	return routes, nil
}

func accountIDs() string {
	return cmp.Or(strings.TrimSpace(os.Getenv("LUXMED_BROWSER_ACCOUNT_IDS")), os.Getenv("ADMIN_TELEGRAM_IDS"))
}

// Local assigns the same validated profile keys without opening any worker ports.
func Local() (map[int64]viewer.Route, error) {
	return profiles(accountIDs())
}

func shared(api, display, accountIDs string) (map[int64]viewer.Route, error) {
	if viewer.WorkerEndpoint(api, "") == nil || viewer.WorkerEndpoint(display, "/vnc") == nil {
		return nil, errors.New("invalid shared browser worker endpoints")
	}
	routes, err := profiles(accountIDs)
	if err != nil {
		return nil, err
	}
	for id := range routes {
		scope := "/accounts/" + strconv.FormatInt(id, 10)
		routes[id] = viewer.Route{
			API: api + scope, Viewer: strings.TrimSuffix(display, "/vnc") + scope + "/vnc", Shared: true,
		}
	}
	return routes, nil
}

// ParseIDs accepts optional empty CSV fields, but never silently drops a malformed identity.
func ParseIDs(name, raw string) (map[int64]bool, error) {
	ids := make(map[int64]bool)
	for value := range strings.SplitSeq(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 || id > 1<<53-1 || value != strconv.FormatInt(id, 10) || ids[id] {
			return nil, errors.New(name + " must contain distinct positive numeric IDs")
		}
		ids[id] = true
	}
	return ids, nil
}

func profiles(raw string) (map[int64]viewer.Route, error) {
	ids, err := ParseIDs("LUXMED_BROWSER_ACCOUNT_IDS", raw)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, errors.New("set LUXMED_BROWSER_ACCOUNT_IDS or ADMIN_TELEGRAM_IDS for browser access")
	}
	routes := make(map[int64]viewer.Route, len(ids))
	for id := range ids {
		routes[id] = viewer.Route{}
	}
	return routes, nil
}
