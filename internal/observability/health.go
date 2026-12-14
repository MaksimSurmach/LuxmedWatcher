package observability

import (
	"context"
	"encoding/json"
	"errors"
	"net"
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
		mux.Handle("/", dashboard)
	}
	return mux
}

// Serve owns the only public listener. All application routes share its lifetime.
func Serve(ctx context.Context, listener net.Listener, ping func(context.Context) error, dashboard http.Handler, adapters *Adapters) error {
	server := &http.Server{
		Handler: healthHandler(ping, dashboard, adapters), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
