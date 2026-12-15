package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/maksimsurmach/luxmed-watcher/adapters/chatnotify"
	"github.com/maksimsurmach/luxmed-watcher/adapters/email"
	"github.com/maksimsurmach/luxmed-watcher/adapters/push"
	"github.com/maksimsurmach/luxmed-watcher/internal/miniapp"
	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/internal/webauth"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
)

type notificationStore interface {
	store.LinkedDestinationRegistrar
	ReconcileNotificationTargets(context.Context, map[[2]string]bool, map[string]bool) error
	RegisterBrowserPush(ctx context.Context, userID int64, issuer, subject, address, sealed string) (int64, error)
	BrowserPush(context.Context, delivery.Destination) (string, error)
	ExpireBrowserPush(context.Context, delivery.Destination, string) error
	DisconnectNotification(ctx context.Context, userID, id int64) error
}

type recipient struct {
	chatnotify.Config
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
	Address string `json:"address,omitempty"`
}

// The encrypted endpoint and the operator's address stay out of subscriptions,
// outbox rows and diagnostic views. Changing a destination changes the reference.
func recipientRef(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

type recipients map[string]delivery.Sender

func (m recipients) Deliver(ctx context.Context, d delivery.Destination, msg delivery.Message) delivery.Result {
	sender := m[d.Address]
	if sender == nil {
		return delivery.Result{Outcome: delivery.Rejected}
	}
	return sender.Deliver(ctx, d, msg)
}

func configuredRecipients() ([]recipient, error) {
	raw := strings.TrimSpace(os.Getenv("WATCHER_RECIPIENTS"))
	if raw == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var rows []recipient
	if dec.Decode(&rows) != nil || dec.Decode(new(any)) != io.EOF || rows == nil {
		return nil, errors.New("WATCHER_RECIPIENTS must be a JSON array of notification targets")
	}
	return rows, nil
}

func registerNotifications(db notificationStore, cryptor *security.Cryptor, senders map[delivery.Route]delivery.Sender) (miniapp.Notifications, error) {
	cfg := miniapp.Notifications{Disconnect: db.DisconnectNotification}
	rows, err := configuredRecipients()
	if err != nil {
		return cfg, err
	}
	type login struct{ issuer, subject string }
	targets := map[login]map[string]string{}
	byChannel := map[string]recipients{}
	for i, r := range rows {
		identity := login{r.Issuer, r.Subject}
		if targets[identity] == nil {
			targets[identity] = map[string]string{}
		}
		if r.Issuer == "" || r.Subject == "" || targets[identity][r.Channel] != "" {
			return cfg, fmt.Errorf("WATCHER_RECIPIENTS entry %d requires an identity and one target per channel", i)
		}
		var sender delivery.Sender
		if r.Channel == "email" && r.URL == "" && r.Room == "" && r.Token == "" {
			sender, err = email.New(email.Config{Server: os.Getenv("WATCHER_SMTP_SERVER"), Username: os.Getenv("WATCHER_SMTP_USERNAME"), Password: os.Getenv("WATCHER_SMTP_PASSWORD"), From: os.Getenv("WATCHER_SMTP_FROM")}, r.Address)
		} else if r.Address == "" {
			sender, err = chatnotify.New(r.Config)
		} else {
			return cfg, fmt.Errorf("invalid WATCHER_RECIPIENTS entry %d", i)
		}
		if err != nil {
			return cfg, fmt.Errorf("WATCHER_RECIPIENTS entry %d: %w", i, err)
		}
		data, _ := json.Marshal(r)
		ref := "watcher:" + recipientRef(string(data))
		targets[identity][r.Channel] = ref
		if byChannel[r.Channel] == nil {
			byChannel[r.Channel] = recipients{}
		}
		byChannel[r.Channel][ref] = sender
	}
	for channel, group := range byChannel {
		senders[delivery.Route{Channel: channel, Instance: "configured"}] = group
	}
	contact, file := os.Getenv("WATCHER_PUSH_CONTACT"), os.Getenv("WATCHER_PUSH_KEY_FILE")
	if file != "" || contact != "" {
		pem, err := os.ReadFile(file)
		if err != nil {
			return cfg, errors.New("cannot read WATCHER_PUSH_KEY_FILE")
		}
		sender, err := push.New(pem, contact, func(ctx context.Context, d delivery.Destination) (push.Subscription, error) {
			sealed, err := db.BrowserPush(ctx, d)
			if errors.Is(err, sql.ErrNoRows) {
				return push.Subscription{}, delivery.ErrInvalidDestination
			}
			if err != nil {
				return push.Subscription{}, err
			}
			raw, err := cryptor.Decrypt(sealed)
			if err != nil {
				slog.ErrorContext(ctx, "Cannot decrypt Web Push subscription. Check the master key. Encrypted subscription retained.")
				return push.Subscription{}, delivery.ErrInvalidDestination
			}
			endpoint, err := push.Endpoint(raw)
			if err != nil || recipientRef(endpoint) != d.Address {
				return push.Subscription{}, delivery.ErrInvalidDestination
			}
			return push.Subscription{Raw: raw, OnGone: func(ctx context.Context) {
				if err := db.ExpireBrowserPush(ctx, d, sealed); err != nil {
					slog.ErrorContext(ctx, "Could not retire an expired Web Push subscription")
				}
			}}, nil
		})
		if err != nil {
			return cfg, err
		}
		senders[delivery.Route{Channel: "webpush", Instance: "browser"}] = sender
		cfg.PublicKey = sender.PublicKey()
	}
	cfg.Available = func(id webauth.Identity) []string {
		var channels []string
		for _, row := range rows {
			if id.Issuer == row.Issuer && id.Subject == row.Subject {
				channels = append(channels, row.Channel)
			}
		}
		return channels
	}
	cfg.Connect = func(ctx context.Context, uid int64, id webauth.Identity, channel string, sub json.RawMessage) (int64, error) {
		if channel == "webpush" && cfg.PublicKey != "" {
			endpoint, err := push.Endpoint(string(sub))
			if err != nil {
				return 0, err
			}
			sealed, err := cryptor.Encrypt(string(sub))
			if err != nil {
				return 0, err
			}
			return db.RegisterBrowserPush(ctx, uid, id.Issuer, id.Subject, recipientRef(endpoint), sealed)
		}
		ref := targets[login{id.Issuer, id.Subject}][channel]
		if ref == "" {
			return 0, delivery.ErrInvalidDestination
		}
		return db.RegisterLinkedDestination(ctx, uid, delivery.Route{Channel: channel, Instance: "configured"}, ref, id.Issuer, id.Subject)
	}
	return cfg, nil
}

func reconcileNotifications(ctx context.Context, db notificationStore, bindings []Binding, senders map[delivery.Route]delivery.Sender) error {
	allowed := make(map[[2]string]bool, len(bindings))
	for _, b := range bindings {
		allowed[[2]string{b.Issuer, b.Subject}] = true
	}
	refs := map[string]bool{}
	for _, sender := range senders {
		group, _ := sender.(recipients)
		for ref := range group {
			refs[ref] = true
		}
	}
	return db.ReconcileNotificationTargets(ctx, allowed, refs)
}
