// Package chatnotify sends short generic notices to one operator-configured chat
// destination. The endpoint is fixed at construction; a destination address is an
// opaque recipient subject and never selects a URL, room or token.
package chatnotify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
)

const (
	Discord       = "discord"
	Slack         = "slack"
	HomeAssistant = "homeassistant"
	Matrix        = "matrix"
	Ntfy          = "ntfy"
	Gotify        = "gotify"

	title = "Luxmed Watcher"
)

// Config describes one fixed destination. URL is the full webhook or topic URL
// for discord, slack, homeassistant and ntfy, and the server base URL for
// matrix and gotify. Token is required for matrix and gotify, optional for
// ntfy and refused otherwise. Room is a Matrix room ID ("!id:server").
type Config struct {
	Channel string `json:"channel"`
	URL     string `json:"url,omitempty"`
	Token   string `json:"token,omitempty"`
	Room    string `json:"room,omitempty"`
}

type sender struct {
	channel, endpoint, token string
	client                   *http.Client
}

// New validates c and returns a Sender for routes whose Channel equals
// c.Channel. Errors never echo the URL, token or room.
func New(c Config) (delivery.Sender, error) {
	switch c.Channel {
	case Discord, Slack, HomeAssistant, Matrix, Ntfy, Gotify:
	default:
		return nil, errors.New("chatnotify: unsupported channel")
	}
	needToken := c.Channel == Matrix || c.Channel == Gotify
	hook := !needToken // the URL itself addresses the destination
	u, err := url.Parse(c.URL)
	if err != nil || !allowedURL(u) || (hook && strings.Trim(u.Path, "/") == "") {
		return nil, errors.New("chatnotify: url must be https (or http on loopback) with a host, without credentials, query or fragment")
	}
	switch {
	case needToken && c.Token == "", !needToken && c.Channel != Ntfy && c.Token != "":
		return nil, errors.New("chatnotify: token is required for matrix and gotify, optional for ntfy and not accepted otherwise")
	case c.Token != "" && !printable(c.Token):
		return nil, errors.New("chatnotify: token contains invalid characters")
	case (c.Channel == Matrix) != (c.Room != ""):
		return nil, errors.New("chatnotify: room is required for matrix and not accepted otherwise")
	case c.Room != "" && (!strings.HasPrefix(c.Room, "!") || !printable(c.Room)):
		return nil, errors.New("chatnotify: room must be a Matrix room ID starting with '!'")
	}
	endpoint := u.String()
	base := strings.TrimRight(endpoint, "/")
	switch c.Channel {
	case Matrix:
		endpoint = base + "/_matrix/client/v3/rooms/" + url.PathEscape(c.Room) + "/send/m.room.message/"
	case Gotify:
		endpoint = base + "/message"
	}
	return &sender{channel: c.Channel, endpoint: endpoint, token: c.Token, client: &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func allowedURL(u *url.URL) bool {
	if u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	return u.Scheme == "http" && (host == "localhost" || (ip != nil && ip.IsLoopback()))
}

func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

// summary deliberately ignores watch names, doctors, facilities, times and the
// recipient address: chat services are third parties and messages are
// often shown on lock screens.
func summary(msg delivery.Message) string {
	switch msg.Kind {
	case delivery.SlotsFound:
		return fmt.Sprintf("%s: new appointment slots are available (%d). Open Watcher for details.", title, len(msg.Slots))
	case delivery.ReconnectRequired:
		return title + ": sign-in needs attention. Open Watcher to reconnect."
	default:
		return title + ": there is a booking update. Open Watcher for details."
	}
}

func (s *sender) Deliver(ctx context.Context, to delivery.Destination, msg delivery.Message) delivery.Result {
	if to.Channel != s.channel || to.ID <= 0 || msg.EventID <= 0 {
		return delivery.Result{Outcome: delivery.Rejected}
	}
	receipt := fmt.Sprintf("%d-%d", msg.EventID, to.ID)
	text := summary(msg)
	method, endpoint, contentType := http.MethodPost, s.endpoint, "application/json"
	var payload any
	switch s.channel {
	case Discord:
		payload = map[string]any{"content": text, "allowed_mentions": map[string][]string{"parse": {}}}
	case Slack:
		payload = map[string]string{"text": text}
	case HomeAssistant:
		payload = map[string]string{"delivery_id": receipt, "kind": msg.Kind, "message": text}
	case Matrix:
		// A stable transaction ID lets the homeserver deduplicate a replay.
		method, endpoint = http.MethodPut, endpoint+"lw-"+receipt
		payload = map[string]string{"msgtype": "m.notice", "body": text}
	case Gotify:
		payload = map[string]string{"title": title, "message": text}
	case Ntfy:
		contentType = "text/plain; charset=utf-8"
	}
	body := []byte(text)
	if payload != nil {
		var err error
		if body, err = json.Marshal(payload); err != nil {
			return delivery.Result{Outcome: delivery.Rejected}
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return delivery.Result{Outcome: delivery.Rejected}
	}
	req.Header.Set("Content-Type", contentType)
	switch {
	case s.channel == Gotify:
		req.Header.Set("X-Gotify-Key", s.token)
	case s.token != "":
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	if s.channel == Ntfy {
		req.Header.Set("Title", title)
	}
	if ctx.Err() != nil {
		return delivery.Result{Outcome: delivery.ProvenUnsent}
	}
	res, err := s.client.Do(req)
	if err != nil {
		return delivery.Result{Outcome: networkOutcome(err)}
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	switch {
	case res.StatusCode >= 200 && res.StatusCode < 300:
		return delivery.Result{Outcome: delivery.Accepted, Receipt: receipt}
	case res.StatusCode == http.StatusTooManyRequests:
		return delivery.Result{Outcome: delivery.ProvenUnsent, RetryAfter: retryAfter(res.Header.Get("Retry-After"))}
	case res.StatusCode == http.StatusRequestTimeout || res.StatusCode >= 500:
		return delivery.Result{Outcome: delivery.Unknown}
	default: // 3xx (redirects are not followed) and other 4xx are configuration faults
		return delivery.Result{Outcome: delivery.Rejected}
	}
}

// Only a failed DNS lookup or connect proves the request never left; anything
// later may have reached the service.
func networkOutcome(err error) delivery.Outcome {
	var dns *net.DNSError
	var op *net.OpError
	if errors.As(err, &dns) || (errors.As(err, &op) && op.Op == "dial") {
		return delivery.ProvenUnsent
	}
	return delivery.Unknown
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
