package bot

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
)

func TestMiniAppOffPreservesSavedLoginAndAllowsPasswordOnlyChats(t *testing.T) {
	ctx := t.Context()
	messages := make(chan string, 4)
	b := testBotWithTelegram(t, func(w http.ResponseWriter, r *http.Request) {
		messages <- r.FormValue("reply_markup")
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":99}}`)
	})
	owner := createUser(t, b, 101, domain.UserStatusActive)
	b.cfg.BuiltinBrowser = true
	b.cfg.AllowUnassigned = true
	b.cfg.Browsers = viewer.Profiles{owner.ProfileKey: &luxmed.Browser{}}
	mini, err := viewer.New("https://app.example", unusedTicket)
	requireNoError(t, err)
	b.cfg.MiniApp = mini
	other := createUser(t, b, 102, domain.UserStatusActive)
	if !b.permittedChat(ctx, other.TelegramUserID) || b.canOpenMini(other) || !b.canOpenMini(owner) {
		t.Fatal("the local profile leaked into Telegram admission")
	}
	b.cfg.AllowUnassigned = false
	if b.permittedChat(ctx, other.TelegramUserID) {
		t.Fatal("explicit allowlist ignored")
	}
	_, err = b.testDB().SaveCredentials(ctx, testCryptor(t), owner, luxmed.Credentials{Login: "opt-in", Password: "fixture"})
	requireNoError(t, err)
	revisions, _, _, err := b.db.BrowserLoginMode(ctx, owner.ID)
	requireNoError(t, err)
	action := credentialAction("switch", revisions)
	attempt := b.selectChrome(ctx, owner.TelegramUserID, action)
	if attempt == nil {
		t.Fatal("Mini App enabled but selection failed")
	}
	// The operator turns off Mini App during the Telegram callback acknowledgement.
	b.cfg.MiniApp = nil
	if b.selectChrome(ctx, owner.TelegramUserID, action) != nil {
		t.Fatal("a stale button started a new browser attempt")
	}
	b.handleAction(ctx, owner.TelegramUserID, action, attempt)
	if _, err := b.testDB().LoginAccount(ctx, owner.ID, true); err != nil {
		t.Fatalf("saved credentials were lost: %v", err)
	}
	select {
	case markup := <-messages:
		if strings.Contains(markup, "connect:switch") || strings.Contains(markup, "connect:chrome") || !strings.Contains(markup, "connect:password") {
			t.Fatal("stale login action was offered again")
		}
	default:
		t.Fatal("no recovery action was offered")
	}
}
