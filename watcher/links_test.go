package watcher_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

func TestWebOwnerLinksAndRevokesPrivateTelegram(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "links.sqlite"))
	must(err)
	defer db.Close()
	owner, err := db.ProvisionIdentity(ctx, "site", "web", 901, "en")
	must(err)
	_, err = db.ProvisionIdentity(ctx, "site", "other", 902, "en")
	must(err)
	e, err := watcher.Open(ctx, db, watcher.Config{MasterKey: make([]byte, 32), MinimumInterval: time.Minute})
	must(err)
	defer e.Close()
	web, err := e.Session(ctx, "site", "web")
	must(err)
	other, err := e.Session(ctx, "site", "other")
	must(err)
	for _, bad := range []string{"0", "-1", "12x", "0127", "+127", " 127", "9007199254740992"} {
		if _, err := web.BeginLink(ctx, "telegram", bad); !errors.Is(err, watches.ErrInvalid) {
			t.Fatalf("invalid target %q: %v", bad, err)
		}
	}
	old, err := web.BeginLink(ctx, "telegram", "127")
	must(err)
	proof, err := web.BeginLink(ctx, "telegram", "127")
	must(err)
	if e.ConfirmLink(ctx, "telegram", "127", old) == nil || e.ConfirmLink(ctx, "telegram", "128", proof) == nil || e.ConfirmLink(ctx, "other", "127", proof) == nil {
		t.Fatal("unbound proof")
	}
	if _, err := e.Session(ctx, "telegram", "127"); err == nil {
		t.Fatal("challenge granted access")
	}
	must(e.ConfirmLink(ctx, "telegram", "127", proof))
	if e.ConfirmLink(ctx, "telegram", "127", proof) == nil {
		t.Fatal("replayed proof")
	}
	tg, err := e.Session(ctx, "telegram", "127")
	must(err)
	if id, err := web.LinkedTelegram(ctx); err != nil || id != 127 {
		t.Fatalf("linked Telegram: %d %v", id, err)
	}
	if id, err := other.LinkedTelegram(ctx); err != nil || id != 0 {
		t.Fatal("foreign information exposed")
	}
	u, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 127, TelegramChatID: 127, Role: model.UserRoleAdmin, Status: model.UserStatusActive})
	must(err)
	if u.ID != owner.ID || u.ProfileKey != 901 || u.Role != model.UserRoleUser || u.TelegramChatID != 127 {
		t.Fatal("linked profile or access changed")
	}
	if _, err := db.BindWebLogin(ctx, 127, "site", "third"); err == nil {
		t.Fatal("secondary created another identity")
	}
	if _, err := tg.BeginLink(ctx, "chat", "user"); err == nil {
		t.Fatal("secondary created another login")
	}
	if _, err := other.BeginLink(ctx, "telegram", "127"); err == nil {
		t.Fatal("account merge accepted")
	}
	if _, err := web.BeginLink(ctx, "telegram", "128"); err == nil {
		t.Fatal("second Telegram login allowed")
	}
	if err := other.Unlink(ctx, "telegram", "127"); err == nil {
		t.Fatal("foreign revocation allowed")
	}
	id, err := tg.CreateWatch(ctx, model.Watch{CityID: 1, ServiceID: 2, NextDays: 10, CheckIntervalSeconds: 300})
	must(err)
	if rows, err := web.Watches(ctx); err != nil || len(rows) != 1 || rows[0].ID != id {
		t.Fatal("channels did not share one watch")
	}
	must(web.Unlink(ctx, "telegram", "127"))
	if _, err := tg.Watches(ctx); err == nil {
		t.Fatal("existing Telegram session remained usable")
	}
	if _, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 127, TelegramChatID: 127}); err == nil {
		t.Fatal("new update reactivated revoked identity")
	}
	if dest, err := web.Destinations(ctx); err != nil || len(dest) != 0 {
		t.Fatal("dependent destination survived")
	}
	if id, err := web.LinkedTelegram(ctx); err != nil || id != 0 {
		t.Fatal("revoked login remained visible")
	}
	if rows, err := web.Watches(ctx); err != nil || len(rows) != 1 {
		t.Fatal("web owner lost data")
	}
}
