package bot

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
)

func TestAutoBookingConsentAfterSaveOnly(t *testing.T) {
	ctx := t.Context()
	type reply struct{ body, keys string }
	messages := make(chan reply, 20)
	b := testBotWithTelegram(t, func(w http.ResponseWriter, r *http.Request) {
		messages <- reply{r.FormValue("text"), r.FormValue("reply_markup")}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":19}}`)
	})
	nextMessage := func() reply {
		t.Helper()
		select {
		case msg := <-messages:
			return msg
		default:
			t.Fatal("expected a Telegram response")
			return reply{}
		}
	}
	owner := createUser(t, b, 61, domain.UserStatusActive)
	other := createUser(t, b, 62, domain.UserStatusActive)
	requireNoError(t, b.testDB().UpsertLuxMedAccount(ctx, domain.LuxMedAccount{UserID: owner.ID, EncryptedPassword: "unreadable portal fixture", Status: domain.AccountStatusActive}))
	draft := &flow{Watch: domain.Watch{UserID: owner.ID, CityID: 1, ServiceID: 2, NextDays: 7, ServiceName: "Test", CityName: "City"}}
	b.setFlow(owner.TelegramUserID, draft)
	b.previewWatch(ctx, owner, draft, 10*time.Minute)
	if strings.Contains(nextMessage().keys, "autobook:") {
		t.Fatal("pre-save toggle offered")
	}
	draft.Watch.AutoBook = true // A stale draft cannot grant consent.
	b.finishWatch(ctx, owner, draft.Confirmation)
	rows, err := b.db.WatchesByUser(ctx, owner.ID)
	requireNoError(t, err)
	if len(rows) != 1 || rows[0].AutoBook {
		t.Fatal("save must leave the watch disarmed")
	}
	watch := rows[0]
	if !strings.Contains(nextMessage().keys, statusAction("auto", watch.ID, watch.ConfigVersion)) {
		t.Fatal("missing post-save review button")
	}
	watch.DoctorRules.Favorites = []int{9}
	watch.DoctorRules.OnlyFavorites = true
	watch.DoctorRules.Excluded = []int{13}
	watch.TimeWindows = []domain.TimeWindow{{Weekday: 1, From: "07:00", To: "09:00"}, {Weekday: 2, From: "13:00", To: "15:00"}}
	requireNoError(t, b.watchService().UpdateFilters(ctx, owner, watch))
	read := func() domain.Watch {
		t.Helper()
		w, err := b.db.Watch(ctx, watch.ID)
		requireNoError(t, err)
		return w
	}
	review := func() string {
		action := statusAction("auto", watch.ID, read().ConfigVersion)
		if !validWidgetAction(action) {
			t.Fatal("review not available in watch widget")
		}
		b.handleAction(ctx, owner.TelegramUserID, action, nil)
		msg := nextMessage()
		callback := regexp.MustCompile(`watch:enable:[^"]+`).FindString(msg.keys)
		if callback == "" || len(callback) > 64 || !strings.Contains(msg.body, "#9") || !strings.Contains(msg.body, "#13") || !strings.Contains(msg.body, "13:00") {
			t.Fatal("missing versioned prompt or doctor list")
		}
		return callback
	}
	consent := review()
	b.handleAction(ctx, other.TelegramUserID, consent, nil)
	nextMessage()
	if read().AutoBook {
		t.Fatal("foreign confirmation")
	}
	requireNoError(t, b.watchService().UpdateFilters(ctx, owner, read()))
	b.handleAction(ctx, owner.TelegramUserID, consent, nil)
	nextMessage()
	if read().AutoBook {
		t.Fatal("stale confirmation")
	}
	consent = review()
	b.handleUpdate(ctx, tgbotapi.Update{Message: &tgbotapi.Message{
		From: &tgbotapi.User{ID: owner.TelegramUserID}, Chat: &tgbotapi.Chat{ID: owner.TelegramUserID, Type: "private"},
		Text: "/cancel", Entities: []tgbotapi.MessageEntity{{Type: "bot_command", Length: 7}},
	}})
	nextMessage()
	b.handleAction(ctx, owner.TelegramUserID, consent, nil)
	nextMessage()
	if read().AutoBook {
		t.Fatal("canceled confirmation")
	}
	consent = review()
	b.handleAction(ctx, owner.TelegramUserID, consent, nil)
	if !read().AutoBook {
		t.Fatal("current consent rejected")
	}
	b.handleAction(ctx, owner.TelegramUserID, consent, nil)
	if !read().AutoBook {
		t.Fatal("duplicate callback toggled consent")
	}
	b.handleAction(ctx, owner.TelegramUserID, statusAction("auto", watch.ID, read().ConfigVersion), nil)
	if read().AutoBook {
		t.Fatal("could not disable auto-booking")
	}
}
