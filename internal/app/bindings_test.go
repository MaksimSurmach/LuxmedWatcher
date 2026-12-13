package app

import (
	"path/filepath"
	"testing"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func TestWebLoginMapping(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := parseBindings(`[{"issuer":"site","subject":"a","profile":77,"telegram_id":77},{"issuer":"site","subject":"77","profile":11}]`)
	if err != nil {
		t.Fatal(err)
	}
	a := New(Config{Bindings: rows}, nil)
	if a.provision(ctx, db) == nil {
		t.Fatal("unverified account linked")
	}
	tg, err := db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 77, TelegramChatID: 77, Status: model.UserStatusActive})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = a.provision(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	resolve := a.resolveWeb(db)
	user, err := resolve(ctx, "site", "a")
	if err != nil || user.ID != tg.ID {
		t.Fatalf("explicit mapping %v %v", user.ID, err)
	}
	other, err := resolve(ctx, "site", "77")
	if err != nil || other.ID == tg.ID || other.TelegramUserID != 0 {
		t.Fatal("implicit numeric matching")
	}
	a.cfg.Bindings = nil
	if err = a.provision(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err = resolve(ctx, "site", "a"); err == nil {
		t.Fatal("removed identity authorized")
	}
	if _, err = db.BindWebLogin(ctx, 77, "site", "77"); err == nil {
		t.Fatal("stole established identity")
	}
}
func TestInvalidBindings(t *testing.T) {
	for _, raw := range []string{`[]`, `[{"issuer":"telegram","subject":"42"}]`, `[{"issuer":"web","subject":"p","telegram_id":4,"profile":5}]`, `[{"issuer":"web","subject":"a","profile":4},{"issuer":"web","subject":"b","profile":4}]`, `[{"issuer":"x","subject":"a","user_id":4}]`} {
		if _, err := parseBindings(raw); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestWebPrimaryStillResolvesAfterLinkAndRestart(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := New(Config{Bindings: []Binding{{Issuer: "site", Subject: "a", Profile: 901}}}, nil)
	if err = a.provision(ctx, db); err != nil {
		t.Fatal(err)
	}
	u, err := a.resolveWeb(db)(ctx, "site", "a")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.StartLink(ctx, u.ID, "site", "a", "telegram", "77", "fixture"); err != nil {
		t.Fatal(err)
	}
	if err = db.AcceptLink(ctx, "telegram", "77", "fixture"); err != nil {
		t.Fatal(err)
	}
	if err = a.provision(ctx, db); err != nil {
		t.Fatal(err)
	}
	v, err := a.resolveWeb(db)(ctx, "site", "a")
	if err != nil || v.TelegramUserID != 77 || v.ID != u.ID || v.ProfileKey != 901 {
		t.Fatal("web owner lost after restart")
	}
}
