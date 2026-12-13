package observability

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func getHealth(h http.Handler, path string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	return response
}

func adapterStates(t *testing.T, r *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	var response struct {
		Adapters map[string]string `json:"adapters"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &response); err != nil || response.Adapters == nil {
		t.Fatalf("incomplete adapter snapshot: %v", err)
	}
	return response.Adapters
}

func TestAdapterDiagnosticsIndependentOfReadiness(t *testing.T) {
	var adapters Adapters
	adapters.Set("telegram", "degraded")
	adapters.Set("web", "ready")
	adapters.Set("https://private.example", "running")
	adapters.Set("push", "error: private payload")
	var dbErr error
	pingCount := 0
	h := healthHandler(func(context.Context) error {
		pingCount++
		return dbErr
	}, nil, &adapters)
	if r := getHealth(h, "/healthz"); r.Code != http.StatusOK || r.Body.String() != "ok\n" {
		t.Fatalf("adapter failure affected readiness: %d %q", r.Code, r.Body.String())
	}
	dbErr = errors.New("private database error")
	if r := getHealth(h, "/healthz"); r.Code != http.StatusServiceUnavailable || r.Body.String() != "database unavailable\n" {
		t.Fatalf("DB readiness: %d %q", r.Code, r.Body.String())
	}
	r := getHealth(h, "/healthz/adapters")
	if pingCount != 2 || r.Code != http.StatusOK || r.Header().Get("Content-Type") != "application/json" || r.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("diagnostics should be independent and uncached")
	}
	want := map[string]string{"push": "unknown", "telegram": "degraded", "web": "ready"}
	if got := adapterStates(t, r); !maps.Equal(got, want) {
		t.Fatalf("unsafe or stale adapter status: %v", got)
	}
}

func TestAdapterDiagnosticsWhileUpdating(t *testing.T) {
	var adapters Adapters
	h := healthHandler(nil, nil, &adapters)
	if len(adapterStates(t, getHealth(h, "/healthz/adapters"))) != 0 {
		t.Fatal("unexpected state before adapters start")
	}
	adapters.Set("telegram", "starting")
	var workers sync.WaitGroup
	workers.Go(func() {
		for range 100 {
			adapters.Set("telegram", "running")
			adapters.Set("telegram", "degraded")
		}
	})
	for range 100 {
		r := getHealth(h, "/healthz/adapters")
		if adapterStates(t, r)["telegram"] == "" {
			t.Fatal("missing Telegram state")
		}
	}
	workers.Wait()
	adapters.Set("telegram", "stopped")
	if got := adapters.snapshot()["telegram"]; got != "stopped" {
		t.Fatalf("stale state: %s", got)
	}
}
