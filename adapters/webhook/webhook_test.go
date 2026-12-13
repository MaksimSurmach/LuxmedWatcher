package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

func TestWebhookConfig(t *testing.T) {
	t.Setenv("WATCHER_WEBHOOK_URL", "")
	t.Setenv("WATCHER_WEBHOOK_KEY", "")
	senders := map[delivery.Route]delivery.Sender{}
	if err := RegisterFromEnv(senders); err != nil || len(senders) > 0 {
		t.Fatal("disabled route registered")
	}
	t.Setenv("WATCHER_WEBHOOK_URL", "https://watcher.example/receiver")
	if err := RegisterFromEnv(senders); err == nil {
		t.Fatal("missing key accepted")
	}
	t.Setenv("WATCHER_WEBHOOK_KEY", strings.Repeat("cd", 32))
	for _, u := range []string{"", "http://example.test", "https://user@host.test", "https://host.test/?secret", "https://host.test#state"} {
		t.Setenv("WATCHER_WEBHOOK_URL", u)
		if err := RegisterFromEnv(senders); err == nil || len(senders) > 0 {
			t.Fatal("invalid configuration accepted")
		}
	}
}

func TestSignedWebhook(t *testing.T) {
	var status, redirects atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirects.Add(1) }))
	defer target.Close()
	key := strings.Repeat("k", 32)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		stamp := r.Header.Get("X-Watcher-Timestamp")
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write(append([]byte(stamp+"."), raw...))
		if r.Method != "POST" || stamp == "" || !hmac.Equal([]byte(r.Header.Get("X-Watcher-Signature")), []byte("sha256="+hex.EncodeToString(mac.Sum(nil)))) {
			t.Error("wrong method or signature")
		}
		var n notice
		if json.Unmarshal(raw, &n) != nil || n.DeliveryID != "77-4" || n.Recipient != target.URL || strings.Contains(string(raw), "private") {
			t.Errorf("unexpected payload %s", raw)
		}
		if n.Kind == delivery.SlotsFound && (len(n.SlotIDs) != 1 || n.SlotIDs[0] != 15) {
			t.Error("missing slot reference")
		}
		if n.Kind == "confirmed" && n.BookingID != 2 {
			t.Error("missing booking reference")
		}
		if n.Kind == delivery.ReconnectRequired && (n.BookingID != 0 || n.WatchID != 0 || len(n.SlotIDs) > 0) {
			t.Error("unexpected reconnect payload")
		}
		w.Header().Set("Location", target.URL)
		w.Header().Set("Retry-After", "180")
		w.WriteHeader(int(status.Load()))
	}))
	defer server.Close()
	t.Setenv("WATCHER_WEBHOOK_URL", server.URL)
	t.Setenv("WATCHER_WEBHOOK_KEY", hex.EncodeToString([]byte(key)))
	senders := map[delivery.Route]delivery.Sender{}
	if err := RegisterFromEnv(senders); err != nil {
		t.Fatal(err)
	}
	route := delivery.Route{Channel: Channel, Instance: "default"}
	adapter := senders[route].(*sender)
	adapter.client.Transport = server.Client().Transport
	to := delivery.Destination{Route: route, ID: 4, Address: target.URL}
	msg := delivery.Message{EventID: 77, Kind: delivery.SlotsFound, Watch: model.Watch{ID: 1, ServiceName: "private"}, Slots: []model.AppointmentHistory{{ID: 15, Appointment: model.Appointment{RawPayload: "private"}}}}
	for code, want := range map[int32]delivery.Outcome{204: delivery.Accepted, 307: delivery.Rejected, 403: delivery.Rejected, 429: delivery.ProvenUnsent, 500: delivery.Unknown} {
		status.Store(code)
		got := adapter.Deliver(t.Context(), to, msg)
		if got.Outcome != want || (code == 429 && got.RetryAfter != 3*time.Minute) {
			t.Errorf("%d: %+v", code, got)
		}
	}
	status.Store(200)
	msg.Kind = "confirmed"
	msg.Booking = model.Booking{ID: 2, AttemptKey: "private", Service: "private"}
	if result := adapter.Deliver(t.Context(), to, msg); result.Receipt != "77-4" {
		t.Fatal(result)
	}
	msg.Kind = delivery.ReconnectRequired
	if result := adapter.Deliver(t.Context(), to, msg); result.Outcome != delivery.Accepted {
		t.Fatal(result)
	}
	if redirects.Load() != 0 {
		t.Fatal("contacted a recipient URL or followed a redirect")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := adapter.Deliver(ctx, to, msg); got.Outcome != delivery.Unknown {
		t.Fatal(got)
	}
}
