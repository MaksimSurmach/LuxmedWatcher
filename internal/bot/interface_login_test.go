package bot

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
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

type operatorModes struct{ commands []string }

func (m *operatorModes) Set(name string, enabled bool) error {
	m.commands = append(m.commands, fmt.Sprintf("%s %t", name, enabled))
	return nil
}
func (*operatorModes) Watch(string) (context.Context, <-chan struct{}) { return nil, nil }
func (*operatorModes) Status() map[string]string {
	return map[string]string{"web": "on", "mini": "off"}
}

func TestTelegramInterfaceControlRequiresPrivatePrimaryAdmin(t *testing.T) {
	b := testBot(t)
	modes := &operatorModes{}
	b.cfg.Modes = modes
	b.cfg.AdminTelegramIDs = map[int64]bool{101: true}
	primary := false
	b.cfg.IsPrimary = func(context.Context, int64, string, string) (bool, error) { return primary, nil }
	send := func(chat string, id int64, args string) {
		b.handleUpdate(t.Context(), tgbotapi.Update{Message: &tgbotapi.Message{
			From: &tgbotapi.User{ID: id}, Chat: &tgbotapi.Chat{ID: id, Type: chat},
			Text: "/interfaces " + args, Entities: []tgbotapi.MessageEntity{{Type: "bot_command", Length: len("/interfaces")}},
		}})
	}
	send("private", 101, "web on confirm")
	primary = true
	send("group", 101, "web on confirm")
	send("private", 102, "web on confirm")
	send("private", 101, "web on")
	send("private", 101, "telegram off confirm")
	if len(modes.commands) > 0 {
		t.Fatal("unconfirmed or unauthorized switch")
	}
	send("private", 101, "web on confirm")
	send("private", 101, "mini off confirm")
	if strings.Join(modes.commands, ",") != "web true,mini false" {
		t.Fatal(modes.commands)
	}
}

func TestPasswordOnlyMiniUsesSettingsForLoginAndReconnect(t *testing.T) {
	messages := make(chan string, 8)
	b := testBotWithTelegram(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			messages <- r.FormValue("reply_markup")
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":19}}`)
	})
	owner := createUser(t, b, 61, domain.UserStatusActive)
	mini, err := viewer.New("https://app.example", unusedTicket)
	requireNoError(t, err)
	b.cfg.MiniApp = mini
	b.handleCommand(t.Context(), owner, nil, "connect")
	b.handleAction(t.Context(), owner.TelegramUserID, "account", nil)
	requireNoError(t, b.NotifyLuxMedReconnect(t.Context(), owner))
	if b.getFlow(owner.TelegramUserID) != nil || len(messages) != 3 {
		t.Fatal("Mini App available but a login prompt was missing or started in chat")
	}
	for len(messages) > 0 {
		markup := <-messages
		if !strings.Contains(markup, "web_app") || !strings.Contains(markup, "tab=settings") {
			t.Fatal("expected Mini App settings")
		}
	}
	b.cfg.MiniApp = nil
	b.showConnect(t.Context(), owner)
	if state := b.getFlow(owner.TelegramUserID); state == nil || state.Kind != flowAccountLogin {
		t.Fatal("missing chat-only fallback")
	}
}
