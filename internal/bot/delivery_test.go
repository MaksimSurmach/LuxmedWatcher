package bot

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func TestTelegramDeliveryRejectsInvalidRecipientsBeforeNetwork(t *testing.T) {
	ctx := t.Context()
	bot := testBotWithTelegram(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected Telegram request")
		w.WriteHeader(http.StatusBadRequest)
	})
	web, err := bot.testDB().ProvisionIdentity(ctx, "site", "web-only", 0, "en")
	if err != nil {
		t.Fatal(err)
	}
	tg := createUser(t, bot, 12, model.UserStatusActive)
	route := delivery.Route{Channel: "telegram", Instance: "default"}
	for _, to := range []delivery.Destination{
		{Route: route, UserID: web.ID, Address: "0"},
		{Route: route, UserID: web.ID, Address: "12"},
		{Route: route, UserID: tg.ID, Address: "13"},
		{Route: delivery.Route{Channel: "telegram", Instance: "other"}, UserID: tg.ID, Address: "12"},
	} {
		msg := delivery.Message{Kind: delivery.BookingConfirmed, Booking: model.Booking{UserID: to.UserID}}
		if got := bot.Deliver(ctx, to, msg).Outcome; got != delivery.Rejected {
			t.Fatalf("invalid recipient: %v", got)
		}
	}
	to := delivery.Destination{Route: route, UserID: tg.ID, Address: "12"}
	for _, msg := range []delivery.Message{
		{Kind: delivery.ReconnectRequired},
		{Kind: delivery.BookingConfirmed, Booking: model.Booking{UserID: web.ID}},
		{Kind: delivery.SlotsFound, Watch: model.Watch{UserID: web.ID}, Slots: []model.AppointmentHistory{{ID: 1}}},
	} {
		if got := bot.Deliver(ctx, to, msg).Outcome; got != delivery.Rejected {
			t.Fatalf("invalid message: %v", got)
		}
	}
}

func TestTelegramDeliveryOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		header string
		want   delivery.Outcome
		delay  time.Duration
	}{
		{"accepted", 200, `{"ok":true,"result":{"message_id":51}}`, "", delivery.Accepted, 0},
		{"no receipt", 200, `{"ok":true,"result":{}}`, "", delivery.Unknown, 0},
		{"response lost", 200, `{"ok":`, "", delivery.Unknown, 0},
		{"rate limited", 429, `{"ok":false,"error_code":429,"parameters":{"retry_after":300}}`, "180", delivery.ProvenUnsent, 5 * time.Minute},
		{"rate limited truncated", 429, `{"ok":`, "90", delivery.ProvenUnsent, 90 * time.Second},
		{"blocked", 403, `{"ok":false,"error_code":403}`, "", delivery.ProvenUnsent, 6 * time.Hour},
		{"blocked extended", 403, `{"ok":`, "27000", delivery.ProvenUnsent, 450 * time.Minute},
		{"bad recipient", 410, `{"ok":false,"error_code":410}`, "", delivery.Rejected, 0},
		{"gateway", 502, `{"ok":false,"error_code":429}`, "", delivery.Unknown, 0},
		{"request timeout", 408, `{"ok":false,"error_code":408}`, "", delivery.Unknown, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, fallback := range []bool{false, true} {
				t.Run(fmt.Sprintf("fallback=%t", fallback), func(t *testing.T) {
					var widgets, plain atomic.Int32
					bot := testBotWithTelegram(t, func(w http.ResponseWriter, r *http.Request) {
						switch {
						case strings.HasSuffix(r.URL.Path, "/sendWidget"):
							widgets.Add(1)
							if fallback {
								// The failed widget's headers must not carry into the next attempt.
								w.Header().Set("Retry-After", "99999")
								w.WriteHeader(http.StatusBadRequest)
								fmt.Fprint(w, `{"ok":false,"error_code":400}`)
								return
							}
						case strings.HasSuffix(r.URL.Path, "/sendMessage"):
							plain.Add(1)
						default:
							t.Errorf("unexpected Telegram request")
						}
						if tc.header != "" {
							w.Header().Set("Retry-After", tc.header)
						}
						w.WriteHeader(tc.status)
						fmt.Fprint(w, tc.body)
					})
					user := createUser(t, bot, 12, model.UserStatusActive)
					to := delivery.Destination{Route: delivery.Route{Channel: "telegram", Instance: "default"}, UserID: user.ID, Address: "12"}
					for _, msg := range []delivery.Message{
						{Kind: delivery.SlotsFound, Watch: model.Watch{UserID: user.ID}, Slots: []model.AppointmentHistory{{ID: 1}}},
						{Kind: delivery.BookingConfirmed, Booking: model.Booking{UserID: user.ID}},
					} {
						result := bot.Deliver(t.Context(), to, msg)
						if result.Outcome != tc.want || result.RetryAfter != tc.delay || result.Outcome == delivery.Accepted && result.Receipt != "51" {
							t.Fatalf("%s result=%+v", msg.Kind, result)
						}
					}
					wantPlain := int32(0)
					if fallback {
						wantPlain = 2
					}
					if widgets.Load() != 2 || plain.Load() != wantPlain {
						t.Fatalf("widget=%d plain=%d", widgets.Load(), plain.Load())
					}
				})
			}
		})
	}
}

func TestTelegramDeliveryTransportFailure(t *testing.T) {
	for _, tc := range []struct {
		name            string
		dial, connected bool
		want            delivery.Outcome
	}{
		{"before connection", true, false, delivery.ProvenUnsent},
		{"after connection", true, true, delivery.Unknown},
		{"no trace", false, false, delivery.Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := testBot(t)
			user := createUser(t, b, 12, model.UserStatusActive)
			b.api.Client = &http.Client{Transport: reconnectTransportFunc(func(req *http.Request) (*http.Response, error) {
				trace := httptrace.ContextClientTrace(req.Context())
				if tc.dial {
					trace.GetConn("fixture")
				}
				if tc.connected {
					trace.GotConn(httptrace.GotConnInfo{})
				}
				return nil, errors.New("response unavailable")
			})}
			to := delivery.Destination{Route: delivery.Route{Channel: "telegram", Instance: "default"}, UserID: user.ID, Address: "12"}
			msg := delivery.Message{Kind: delivery.BookingConfirmed, Booking: model.Booking{UserID: user.ID}}
			if got := b.Deliver(t.Context(), to, msg); got.Outcome != tc.want {
				t.Fatal(got)
			}
		})
	}
}
