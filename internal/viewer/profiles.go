package viewer

import (
	"context"
	"net/url"
	"strings"
)

// Launcher gives a presentation adapter only the ability to request a
// short-lived viewer link. Portal credentials and booking stay in the engine.
type Launcher interface {
	ViewerLink(context.Context, string) (string, error)
}

type Profiles map[int64]Launcher

// Route describes the private API and viewer for one Chromium profile.
type Route struct {
	API    string `json:"api"`
	Viewer string `json:"viewer"`
	Shared bool   `json:"-"`
}

// Launchers snapshots the assignments without exposing the underlying provider.
func Launchers[T Launcher](workers map[int64]T) Profiles {
	if workers == nil {
		return nil
	}
	result := make(Profiles, len(workers))
	for id, worker := range workers {
		result[id] = worker
	}
	return result
}

// WorkerEndpoint accepts private HTTP endpoints with the exact profile path.
func WorkerEndpoint(raw, path string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" || u.User != nil ||
		u.Path != path || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.Port() == "" || strings.HasSuffix(u.Hostname(), ".") {
		return nil
	}
	return u
}
