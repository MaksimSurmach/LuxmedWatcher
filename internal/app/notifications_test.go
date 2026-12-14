package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/maksimsurmach/luxmed-watcher/internal/bot"
	"github.com/maksimsurmach/luxmed-watcher/internal/i18n"
	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/internal/storage"
	"github.com/maksimsurmach/luxmed-watcher/internal/webauth"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func TestOwnerOptsInAndRevokesNotificationTargets(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "test.db"))
	must(err)
	defer db.Close()
	owner, err := db.ProvisionIdentity(ctx, "local", "owner", 1, "en")
	must(err)
	other, err := db.ProvisionIdentity(ctx, "local", "other", 2, "en")
	must(err)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	must(err)
	path := filepath.Join(dir, "push.pem")
	must(os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0600))
	t.Setenv("WATCHER_PUSH_CONTACT", "operator@example.org")
	t.Setenv("WATCHER_PUSH_KEY_FILE", path)
	t.Setenv("WATCHER_SMTP_SERVER", "smtp.example.org:587")
	t.Setenv("WATCHER_SMTP_FROM", "watcher@example.org")
	t.Setenv("WATCHER_SMTP_USERNAME", "")
	t.Setenv("WATCHER_SMTP_PASSWORD", "")
	t.Setenv("WATCHER_RECIPIENTS", `[{"issuer":"local","subject":"owner","channel":"email","address":"owner@example.org"},{"issuer":"local","subject":"owner","channel":"discord","url":"https://discord.example.org/notify"}]`)
	cryptor, err := security.NewCryptor(make([]byte, 32))
	must(err)
	senders := map[delivery.Route]delivery.Sender{}
	cfg, err := registerNotifications(db, cryptor, senders)
	must(err)
	identity := webauth.Identity{Issuer: "local", Subject: "owner"}
	rows, err := db.Destinations(ctx, owner.ID)
	must(err)
	if len(rows) != 0 || len(cfg.Available(identity)) != 2 || cfg.PublicKey == "" || len(senders) != 3 {
		t.Fatal("expected available channels without automatic enrollment")
	}
	if _, err := cfg.Connect(ctx, other.ID, identity, "email", nil); err == nil {
		t.Fatal("cross-account registration")
	}
	if _, err := cfg.Connect(ctx, owner.ID, identity, "slack", nil); err == nil {
		t.Fatal("unconfigured registration")
	}
	for _, channel := range cfg.Available(identity) {
		_, err = cfg.Connect(ctx, owner.ID, identity, channel, nil)
		must(err)
	}
	endpoint := "https://fcm.googleapis.com/fcm/send/browser"
	sub := fmt.Sprintf(`{"endpoint":%q,"keys":{"p256dh":%q,"auth":%q}}`, endpoint, cfg.PublicKey, base64.RawURLEncoding.EncodeToString(make([]byte, 16)))
	if _, err := cfg.Connect(ctx, owner.ID, identity, "webpush", json.RawMessage(strings.ReplaceAll(sub, "fcm.googleapis.com", "localhost"))); err == nil {
		t.Fatal("untrusted push endpoint accepted")
	}
	id, err := cfg.Connect(ctx, owner.ID, identity, "webpush", json.RawMessage(sub))
	must(err)
	again, err := cfg.Connect(ctx, owner.ID, identity, "webpush", json.RawMessage(sub))
	must(err)
	if id != again {
		t.Fatal("duplicated subscription")
	}
	dest := delivery.Destination{ID: id, UserID: owner.ID, Address: recipientRef(endpoint)}
	sealed, err := db.BrowserPush(ctx, dest)
	must(err)
	raw, err := cryptor.Decrypt(sealed)
	must(err)
	if raw != sub || strings.Contains(sealed, endpoint) {
		t.Fatal("subscription storage")
	}
	// A lost master key is not a transient lookup error. Preserve the subscription for recovery.
	wrongKey, err := security.NewCryptor([]byte(strings.Repeat("x", 32)))
	must(err)
	wrongSenders := map[delivery.Route]delivery.Sender{}
	_, err = registerNotifications(db, wrongKey, wrongSenders)
	must(err)
	route := delivery.Route{Channel: "webpush", Instance: "browser"}
	if got := wrongSenders[route].Deliver(ctx, dest, delivery.Message{}); got.Outcome != delivery.Rejected {
		t.Errorf("decryption failure must be terminal, got %s", got.Outcome)
	}
	if stillSealed, err := db.BrowserPush(ctx, dest); err != nil || stillSealed != sealed {
		t.Fatal("decryption failure damaged subscription")
	}
	if err := cfg.Disconnect(ctx, other.ID, id); err == nil {
		t.Fatal("cross-account revocation")
	}
	bindings := []Binding{{Issuer: identity.Issuer, Subject: identity.Subject}}
	must(reconcileNotifications(ctx, db, bindings, senders))
	rows, err = db.Destinations(ctx, owner.ID)
	must(err)
	if len(rows) != 3 {
		t.Fatal("lost recipient on restart")
	}
	must(reconcileNotifications(ctx, db, bindings, nil))
	rows, err = db.Destinations(ctx, owner.ID)
	must(err)
	if len(rows) != 1 || rows[0].ID != id {
		t.Fatal("obsolete operator recipients still active")
	}
	must(cfg.Disconnect(ctx, owner.ID, id))
	if _, err := db.BrowserPush(ctx, dest); err == nil {
		t.Fatal("credentials still usable")
	}
	// Removing only the login must revoke all of its routes, even when the
	// operator forgot to remove that user's entries from WATCHER_RECIPIENTS.
	_, err = cfg.Connect(ctx, owner.ID, identity, "webpush", json.RawMessage(sub))
	must(err)
	_, err = cfg.Connect(ctx, owner.ID, identity, "email", nil)
	must(err)
	must(reconcileNotifications(ctx, db, nil, senders))
	rows, err = db.Destinations(ctx, owner.ID)
	must(err)
	if len(rows) > 0 {
		t.Fatal("removed identity retained delivery access")
	}
	if _, err := db.BrowserPush(ctx, dest); err == nil {
		t.Fatal("removed identity kept push credentials")
	}
}

func TestTelegramSwitchOffBeforeRequest(t *testing.T) {
	ctx := t.Context()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	owner, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 101, TelegramChatID: 101, Locale: "en", Status: model.UserStatusActive})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.Load("en")
	if err != nil {
		t.Fatal(err)
	}
	// The initial check sees the active mode. The transport then observes
	// the switch being turned off before it can call http.Client.Do.
	modes := &interfaces{states: map[string]*interfaceState{"telegram": {lifetime: ctx}}}
	blocked := 0
	api := &tgbotapi.BotAPI{Token: "fixture", Client: telegramHTTP{ctx: ctx, lifetime: func() context.Context {
		blocked++
		return nil
	}}}
	api.SetAPIEndpoint(tgbotapi.APIEndpoint)
	sender := bot.NewSender(api, db, catalog, bot.Config{Modes: modes}, slog.Default())
	dest := delivery.Destination{Route: delivery.Route{Channel: "telegram", Instance: "default"}, Address: "101", UserID: owner.ID}
	got := sender.Deliver(ctx, dest, delivery.Message{Kind: delivery.BookingConfirmed, Booking: model.Booking{UserID: owner.ID, DateTime: time.Now()}})
	if got.Outcome != delivery.ProvenUnsent {
		t.Errorf("booking outcome %s", got.Outcome)
	}
	err = sender.NotifyLuxMedReconnect(ctx, owner)
	if rejection, ok := errors.AsType[*delivery.ReconnectDeliveryRejected](err); !ok || !rejection.BeforeSend {
		t.Error("reconnect outcome must be retryable before send")
	}
	if blocked != 2 {
		t.Fatalf("blocked %d attempts, want 2", blocked)
	}
}
