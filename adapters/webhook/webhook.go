// Package webhook sends signed notices to one operator-configured HTTPS endpoint.
// A destination address is an opaque recipient subject, never a request URL.
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
)

const Channel = "webhook"

type sender struct {
	endpoint string
	key      []byte
	client   *http.Client
}

// RegisterFromEnv is a no-op when the adapter is disabled. Credentials in a
// URL or redirect-following are not supported. The key stays local.
func RegisterFromEnv(senders map[delivery.Route]delivery.Sender) error {
	endpoint := strings.TrimSpace(os.Getenv("WATCHER_WEBHOOK_URL"))
	secret := strings.TrimSpace(os.Getenv("WATCHER_WEBHOOK_KEY"))
	if endpoint == "" && secret == "" {
		return nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("WATCHER_WEBHOOK_URL must be an HTTPS endpoint without credentials, query or fragment")
	}
	key, err := hex.DecodeString(secret)
	if err != nil || len(key) != 32 {
		return errors.New("WATCHER_WEBHOOK_KEY must be 32 bytes encoded as hexadecimal")
	}
	route := delivery.Route{Channel: Channel, Instance: "default"}
	if senders == nil || senders[route] != nil {
		return errors.New("webhook route unavailable")
	}
	senders[route] = &sender{endpoint: endpoint, key: key, client: &http.Client{
		Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	return nil
}

// An allowlist makes growing internal models safe. The consumer can fetch full
// details through authenticated APIs instead of receiving health data by default.
type notice struct {
	Version    int     `json:"version"`
	DeliveryID string  `json:"delivery_id"`
	Recipient  string  `json:"recipient"`
	Kind       string  `json:"kind"`
	WatchID    int64   `json:"watch_id,omitempty"`
	SlotIDs    []int64 `json:"slot_ids,omitempty"`
	BookingID  int64   `json:"booking_id,omitempty"`
}

func (s *sender) Deliver(ctx context.Context, to delivery.Destination, msg delivery.Message) delivery.Result {
	if to.Channel != Channel || to.Instance != "default" || to.Address == "" || to.ID <= 0 || msg.EventID <= 0 {
		return delivery.Result{Outcome: delivery.Rejected}
	}
	n := notice{Version: 1, DeliveryID: fmt.Sprintf("%d-%d", msg.EventID, to.ID), Recipient: to.Address, Kind: msg.Kind}
	if msg.Kind == delivery.SlotsFound {
		n.WatchID = msg.Watch.ID
		for _, slot := range msg.Slots {
			n.SlotIDs = append(n.SlotIDs, slot.ID)
		}
	} else if msg.Kind != delivery.ReconnectRequired {
		n.WatchID = msg.Booking.WatchID
		n.BookingID = msg.Booking.ID
	}
	data, err := json.Marshal(n)
	if err != nil {
		return delivery.Result{Outcome: delivery.Rejected}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, strings.NewReader(string(data)))
	if err != nil {
		return delivery.Result{Outcome: delivery.Rejected}
	}
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(stamp + "."))
	mac.Write(data)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Watcher-Timestamp", stamp)
	req.Header.Set("X-Watcher-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	res, err := s.client.Do(req)
	if err != nil {
		return delivery.Result{Outcome: delivery.Unknown}
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode >= 200 && res.StatusCode < 300:
		return delivery.Result{Outcome: delivery.Accepted, Receipt: n.DeliveryID}
	case res.StatusCode == http.StatusTooManyRequests:
		return delivery.Result{Outcome: delivery.ProvenUnsent, RetryAfter: retryAfter(res.Header.Get("Retry-After"))}
	case res.StatusCode == http.StatusRequestTimeout || res.StatusCode >= 500:
		return delivery.Result{Outcome: delivery.Unknown}
	default:
		return delivery.Result{Outcome: delivery.Rejected}
	}
}

func retryAfter(raw string) time.Duration {
	if seconds, err := strconv.ParseUint(raw, 10, 32); err == nil {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(raw); err == nil {
		return max(time.Minute, time.Until(at))
	}
	return time.Minute
}
