// Package push sends generic Web Push alerts. Subscription credentials are
// resolved by the host only after the outbox authorizes a destination.
package push

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	webpush "github.com/marknefedov/go-webpush/v2"
)

// Subscription carries the browser credentials for one send. OnGone, if set,
// must only expire this snapshot, even if the device has since reconnected.
type Subscription struct {
	Raw    string
	OnGone func(context.Context)
}

type Sender struct {
	client       *webpush.Client
	keys         *webpush.VAPIDKeys
	subject      string
	subscription func(context.Context, delivery.Destination) (Subscription, error)
}

// New resolves a fresh subscription for each authorized send.
func New(pem []byte, contact string, lookup func(context.Context, delivery.Destination) (Subscription, error)) (*Sender, error) {
	address, err := mail.ParseAddress(contact)
	if err != nil || address.Address != contact || lookup == nil {
		return nil, errors.New("invalid Web Push contact or subscription resolver")
	}
	keys, err := webpush.LoadVAPIDPrivateKeyPEM(pem)
	if err != nil {
		return nil, errors.New("invalid Web Push private key")
	}
	client := webpush.NewClient(webpush.Config{HTTPClient: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}})
	return &Sender{client: client, keys: keys, subject: contact, subscription: lookup}, nil
}

func (s *Sender) PublicKey() string { return s.keys.PublicKeyString() }

// Only send to browser vendor endpoints. Never turn a subscription into an
// arbitrary outbound request, even if a stored value is malformed.
func parse(raw string) (*webpush.Subscription, error) {
	var sub webpush.Subscription
	bad := delivery.ErrInvalidDestination
	if len(raw) > 4096 || json.Unmarshal([]byte(raw), &sub) != nil || sub.Keys.P256dh == nil {
		return nil, bad
	}
	u, err := url.Parse(sub.Endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || len(u.Path) <= 1 {
		return nil, bad
	}
	switch u.Host {
	case "fcm.googleapis.com", "updates.push.services.mozilla.com", "web.push.apple.com":
		return &sub, nil
	}
	return nil, bad
}

func Endpoint(raw string) (string, error) {
	sub, err := parse(raw)
	if err != nil {
		return "", err
	}
	return sub.Endpoint, nil
}

func (s *Sender) Deliver(ctx context.Context, d delivery.Destination, _ delivery.Message) delivery.Result {
	snapshot, err := s.subscription(ctx, d)
	if err != nil {
		if errors.Is(err, delivery.ErrInvalidDestination) {
			return delivery.Result{Outcome: delivery.Rejected}
		}
		return delivery.Result{Outcome: delivery.ProvenUnsent, RetryAfter: time.Minute}
	}
	sub, err := parse(snapshot.Raw)
	if err != nil {
		return delivery.Result{Outcome: delivery.Rejected}
	}
	result, err := s.client.Send(ctx, []byte("update"), sub, webpush.SendOptions{VAPIDKeys: s.keys, Subject: s.subject, TTL: 120})
	if result != nil && result.Response != nil {
		defer result.Response.Body.Close()
	}
	if err == nil {
		return delivery.Result{Outcome: delivery.Accepted}
	}
	if failure, ok := errors.AsType[*webpush.PushServiceError](err); ok {
		if failure.StatusCode == http.StatusGone && snapshot.OnGone != nil {
			snapshot.OnGone(ctx)
		}
		if failure.StatusCode == http.StatusTooManyRequests {
			return delivery.Result{Outcome: delivery.ProvenUnsent, RetryAfter: max(time.Minute, time.Until(failure.RetryAfter))}
		}
		if failure.StatusCode >= 400 && failure.StatusCode < 500 && failure.StatusCode != http.StatusRequestTimeout {
			return delivery.Result{Outcome: delivery.Rejected}
		}
	}
	return delivery.Result{Outcome: delivery.Unknown}
}
