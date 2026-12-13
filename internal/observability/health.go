package observability

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

func healthHandler(ping func(context.Context) error, dashboard http.Handler, adapters *Adapters) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if err := ping(ctx); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /healthz/adapters", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(struct {
			Adapters map[string]string `json:"adapters"`
		}{Adapters: adapters.snapshot()})
	})
	if dashboard != nil {
		mux.Handle("/api/dashboard/", dashboard)
	}
	return mux
}

func RunHealth(ctx context.Context, addr string, ping func(context.Context) error, dashboard http.Handler, logger *slog.Logger, adapters *Adapters) {
	server := &http.Server{
		Addr: addr, Handler: healthHandler(ping, dashboard, adapters), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second, MaxHeaderBytes: 32 << 10,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Warn("health server stopped", "err", err)
	}
}
