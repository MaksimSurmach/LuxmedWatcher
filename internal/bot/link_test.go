package bot

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
)

func TestPrivateChatLinkBeforeOnboarding(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	var responses []string
	var deleted int
	b := testBotWithTelegram(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/botfake/deleteMessage":
			deleted++
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		case "/botfake/sendMessage":
			responses = append(responses, r.FormValue("text"))
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":12}}`)
		default:
			t.Errorf("unexpected Telegram request")
		}
	})
	db := b.testDB()
	u, err := db.ProvisionIdentity(ctx, "site", "a", 901, "en")
	must(err)
	e, err := watcher.Open(ctx, db, watcher.Config{MasterKey: make([]byte, 32), MinimumInterval: time.Minute})
	must(err)
	defer e.Close()
	b.cfg.Engine = e
	b.cfg.Browsers = viewer.Profiles{901: &luxmed.Browser{}}
	web, err := e.Session(ctx, "site", "a")
	must(err)
	send := func(id int64, chat, command string) {
		verb, _, _ := strings.Cut(command, " ")
		b.handleUpdate(ctx, tgbotapi.Update{Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: id, Type: chat}, From: &tgbotapi.User{ID: id}, MessageID: 5, Text: command, Entities: []tgbotapi.MessageEntity{{Type: "bot_command", Length: len(verb)}}}})
	}
	send(77, "private", "/id")
	mu.Lock()
	if len(responses) != 1 || responses[0] != "77" {
		t.Fatal("private id not returned")
	}
	mu.Unlock()
	if _, err := db.UserByTelegramID(ctx, 77); err == nil {
		t.Fatal("/id must not provision an account")
	}
	proof, err := web.BeginLink(ctx, "telegram", "77")
	must(err)
	send(77, "group", "/link "+proof)
	send(78, "private", "/link "+proof)
	if _, err = db.UserByTelegramID(ctx, 77); err == nil {
		t.Fatal("unauthorized link")
	}
	send(77, "private", "/link "+proof)
	mu.Lock()
	defer mu.Unlock()
	if deleted != 2 || len(responses) != 3 || strings.Contains(strings.Join(responses, ""), proof) {
		t.Fatal("unexpected proof handling")
	}
	linked, err := db.UserByTelegramID(ctx, 77)
	must(err)
	if linked.ID != u.ID || !b.permittedChat(ctx, 77) {
		t.Fatal("linked chat blocked")
	}
	must(web.Unlink(ctx, "telegram", "77"))
	if b.permittedChat(ctx, 77) {
		t.Fatal("revoked chat accepted")
	}
}
