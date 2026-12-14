package chatnotify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

const slotsText = "Luxmed Watcher: new appointment slots are available (2). Open Watcher for details."

func privateMessage() delivery.Message {
	return delivery.Message{EventID: 7, Kind: delivery.SlotsFound,
		Watch: model.Watch{ID: 1, ServiceName: "private"},
		Slots: []model.AppointmentHistory{{ID: 15, Appointment: model.Appointment{RawPayload: "private"}}, {ID: 16}}}
}

func destination(channel string) delivery.Destination {
	return delivery.Destination{Route: delivery.Route{Channel: channel, Instance: "family"}, ID: 3, Address: "private-address"}
}

func TestProtocols(t *testing.T) {
	cases := []struct {
		cfg          Config
		method, path string
		headers      map[string]string
		body         string
	}{
		{Config{Channel: Discord, URL: "/api/webhooks/1/abc"}, "POST", "/api/webhooks/1/abc",
			map[string]string{"Content-Type": "application/json", "Authorization": ""},
			`{"allowed_mentions":{"parse":[]},"content":"` + slotsText + `"}`},
		{Config{Channel: Slack, URL: "/services/T/B/X"}, "POST", "/services/T/B/X",
			map[string]string{"Content-Type": "application/json"}, `{"text":"` + slotsText + `"}`},
		{Config{Channel: HomeAssistant, URL: "/api/webhook/watcher-id"}, "POST", "/api/webhook/watcher-id",
			map[string]string{"Content-Type": "application/json"},
			`{"delivery_id":"7-3","kind":"slots_found","message":"` + slotsText + `"}`},
		{Config{Channel: Matrix, URL: "/", Token: "secret-token", Room: "!room:example.org"}, "PUT",
			"/_matrix/client/v3/rooms/!room:example.org/send/m.room.message/lw-7-3",
			map[string]string{"Authorization": "Bearer secret-token"}, `{"body":"` + slotsText + `","msgtype":"m.notice"}`},
		{Config{Channel: Ntfy, URL: "/alerts", Token: "secret-token"}, "POST", "/alerts",
			map[string]string{"Authorization": "Bearer secret-token", "Title": "Luxmed Watcher", "Content-Type": "text/plain; charset=utf-8"}, slotsText},
		{Config{Channel: Ntfy, URL: "/alerts"}, "POST", "/alerts", map[string]string{"Authorization": ""}, slotsText},
		{Config{Channel: Gotify, URL: "", Token: "secret-token"}, "POST", "/message",
			map[string]string{"X-Gotify-Key": "secret-token", "Authorization": ""}, `{"message":"` + slotsText + `","title":"Luxmed Watcher"}`},
	}
	for _, tc := range cases {
		t.Run(tc.cfg.Channel, func(t *testing.T) {
			var got *http.Request
			var body string
			done := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, _ := io.ReadAll(r.Body)
				got, body = r, string(data)
				close(done)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			tc.cfg.URL = srv.URL + tc.cfg.URL
			s, err := New(tc.cfg)
			if err != nil {
				t.Fatal(err)
			}
			res := s.Deliver(context.Background(), destination(tc.cfg.Channel), privateMessage())
			if res.Outcome != delivery.Accepted || res.Receipt != "7-3" {
				t.Fatalf("result %+v", res)
			}
			<-done
			if got == nil || got.Method != tc.method || got.URL.Path != tc.path || got.URL.RawQuery != "" {
				t.Fatalf("request %v", got)
			}
			for k, v := range tc.headers {
				if got.Header.Get(k) != v {
					t.Errorf("header %s = %q, want %q", k, got.Header.Get(k), v)
				}
			}
			if body != tc.body || strings.Contains(body, "private") {
				t.Fatalf("body %s", body)
			}
		})
	}
}

func TestKindsStayGeneric(t *testing.T) {
	for kind, want := range map[string]string{
		delivery.ReconnectRequired: "sign-in needs attention",
		"confirmed":                "booking update",
	} {
		text := summary(delivery.Message{Kind: kind, Booking: model.Booking{ID: 2}})
		if !strings.Contains(text, want) {
			t.Errorf("%s: %q", kind, text)
		}
	}
}

func TestOutcomes(t *testing.T) {
	var redirected atomic.Int32
	cases := []struct {
		name    string
		handler http.HandlerFunc
		timeout time.Duration
		want    delivery.Result
	}{
		{"accepted", func(w http.ResponseWriter, r *http.Request) {}, 0, delivery.Result{Outcome: delivery.Accepted, Receipt: "7-3"}},
		{"rate limited", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
		}, 0, delivery.Result{Outcome: delivery.ProvenUnsent, RetryAfter: 7 * time.Second}},
		{"rate limited default", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }, 0,
			delivery.Result{Outcome: delivery.ProvenUnsent, RetryAfter: time.Minute}},
		{"server error", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }, 0, delivery.Result{Outcome: delivery.Unknown}},
		{"request timeout", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusRequestTimeout) }, 0, delivery.Result{Outcome: delivery.Unknown}},
		{"bad request", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }, 0, delivery.Result{Outcome: delivery.Rejected}},
		{"redirect not followed", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/elsewhere" {
				redirected.Add(1)
				return
			}
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		}, 0, delivery.Result{Outcome: delivery.Rejected}},
		{"connection dropped", func(w http.ResponseWriter, r *http.Request) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		}, 0, delivery.Result{Outcome: delivery.Unknown}},
		{"slow server", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		}, 50 * time.Millisecond, delivery.Result{Outcome: delivery.Unknown}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			s, err := New(Config{Channel: Slack, URL: srv.URL + "/hook"})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if tc.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.timeout)
				defer cancel()
			}
			if got := s.Deliver(ctx, destination(Slack), privateMessage()); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
	if redirected.Load() != 0 {
		t.Fatal("redirect followed")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	s, _ := New(Config{Channel: Slack, URL: srv.URL + "/hook"})
	srv.Close()
	if got := s.Deliver(context.Background(), destination(Slack), privateMessage()); got.Outcome != delivery.ProvenUnsent {
		t.Fatalf("refused connection: %+v", got)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if got := s.Deliver(cancelled, destination(Slack), privateMessage()); got.Outcome != delivery.ProvenUnsent {
		t.Fatalf("cancelled before send: %+v", got)
	}
	for _, to := range []delivery.Destination{destination(Discord), {Route: delivery.Route{Channel: Slack}}} {
		if got := s.Deliver(context.Background(), to, privateMessage()); got.Outcome != delivery.Rejected {
			t.Fatalf("foreign destination %+v: %+v", to, got)
		}
	}
}

func TestConfig(t *testing.T) {
	rejected := []Config{
		{Channel: "irc", URL: "https://hooks.example/a"},
		{Channel: Discord},
		{Channel: Discord, URL: "http://hooks.example/a"},
		{Channel: Discord, URL: "ftp://hooks.example/a"},
		{Channel: Discord, URL: "https://user:secret-token@hooks.example/a"},
		{Channel: Discord, URL: "https://hooks.example/a?secret-token=1"},
		{Channel: Discord, URL: "https://hooks.example/a#secret-token"},
		{Channel: Discord, URL: "https://hooks.example"},
		{Channel: Discord, URL: "https:///a"},
		{Channel: Discord, URL: "https://hooks.example/a", Token: "secret-token"},
		{Channel: Slack, URL: "https://hooks.example/a", Room: "!r:hooks.example"},
		{Channel: Matrix, URL: "https://hooks.example", Room: "!r:hooks.example"},
		{Channel: Matrix, URL: "https://hooks.example", Token: "secret-token"},
		{Channel: Matrix, URL: "https://hooks.example", Token: "secret-token", Room: "#alias:hooks.example"},
		{Channel: Gotify, URL: "https://hooks.example"},
		{Channel: Gotify, URL: "https://hooks.example", Token: "secret-token\r\nX: y"},
		{Channel: Ntfy, URL: "https://hooks.example/"},
	}
	for _, c := range rejected {
		_, err := New(c)
		if err == nil {
			t.Errorf("accepted %+v", c)
		} else if msg := err.Error(); strings.Contains(msg, "secret-token") || strings.Contains(msg, "hooks.example") {
			t.Errorf("error leaks config: %s", msg)
		}
	}
	accepted := []Config{
		{Channel: Ntfy, URL: "http://localhost:8080/alerts"},
		{Channel: Discord, URL: "http://[::1]:9/api/webhooks/1/x"},
		{Channel: HomeAssistant, URL: "http://127.0.0.1:8123/api/webhook/id"},
		{Channel: Matrix, URL: "https://matrix.example/", Token: "t", Room: "!r:matrix.example"},
		{Channel: Gotify, URL: "https://push.example/gotify", Token: "t"},
	}
	for _, c := range accepted {
		if _, err := New(c); err != nil {
			t.Errorf("rejected %+v: %v", c, err)
		}
	}
}
