package watcher_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
)

func TestLinkedClientUsesOneProfile(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "auth.sqlite"))
	must(err)
	defer db.Close()
	_, err = db.ProvisionIdentity(ctx, "site", "a", 91, "en")
	must(err)
	_, err = db.ProvisionIdentity(ctx, "site", "b", 92, "en")
	must(err)
	worker, err := luxmed.SharedBrowser(91, "http://worker:8091", "http://localhost:18769", strings.Repeat("12", 32))
	must(err)
	issued := 0
	engine, err := watcher.Open(ctx, db, watcher.Config{
		MasterKey: make([]byte, 32), MinimumInterval: time.Minute,
		Workers: map[int64]portal.Browser{91: worker},
		Viewer: func(_ context.Context, id int64) (string, error) {
			if id != 91 {
				t.Fatal("wrong profile")
			}
			issued++
			return "fixture", nil
		},
	})
	must(err)
	defer engine.Close()
	site, err := engine.Session(ctx, "site", "a")
	must(err)
	proof, err := site.BeginLink(ctx, "chat", "user")
	must(err)
	must(engine.ConfirmLink(ctx, "chat", "user", proof))
	chat, err := engine.Session(ctx, "chat", "user")
	must(err)
	mode, err := chat.LoginMode(ctx)
	must(err)
	if !mode.BrowserAvailable || mode.SavedLogin {
		t.Fatal("wrong mode")
	}
	must(chat.ChooseBrowser(ctx, mode, ""))
	if err := site.ChooseBrowser(ctx, mode, ""); err == nil {
		t.Fatal("stale login choice accepted")
	}
	_, err = chat.ViewerTicket(ctx)
	must(err)
	other, err := engine.Session(ctx, "site", "b")
	must(err)
	if _, err = other.ViewerTicket(ctx); err == nil {
		t.Fatal("unassigned browser")
	}
	must(site.Unlink(ctx, "chat", "user"))
	if _, err = chat.ViewerTicket(ctx); err == nil || issued != 1 {
		t.Fatal("revoked session issued a new ticket")
	}
}
