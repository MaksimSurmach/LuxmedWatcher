package bot

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func TestPrivateLocationRequiresOneTimeRequestAndVisibleSlot(t *testing.T) {
	ctx := t.Context()
	type reply struct{ body, keys, preview string }
	replies := make(chan reply, 8)
	b := testBotWithTelegram(t, func(w http.ResponseWriter, r *http.Request) {
		replies <- reply{r.FormValue("text"), r.FormValue("reply_markup"), r.FormValue("disable_web_page_preview")}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":12}}`)
	})
	owner := createUser(t, b, 17, model.UserStatusActive)
	db := b.testDB()
	id, err := db.CreateWatch(ctx, model.Watch{UserID: owner.ID, CityID: 1, ServiceID: 1, NextDays: 10, CheckIntervalSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	slot, _, err := db.UpsertAppointmentHistory(ctx, id, model.Appointment{Fingerprint: "clinic", FacilityName: "Clinic", Address: "Street 12", CityName: "City", DateTime: time.Now().Add(10 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	engine, err := watcher.Open(ctx, db, watcher.Config{MasterKey: make([]byte, 32), MinimumInterval: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	b.cfg.Engine = engine
	msg := &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: 17, Type: "private"}, From: &tgbotapi.User{ID: 17}, Text: "/places distance apple", Entities: []tgbotapi.MessageEntity{{Type: "bot_command", Length: 7}}}
	location := &tgbotapi.Message{Chat: msg.Chat, From: msg.From, Location: &tgbotapi.Location{Latitude: 52.231915, Longitude: 21.006775}}
	if b.sharedLocation(ctx, owner, location) {
		t.Fatal("accepted unsolicited location")
	}
	b.placesCommand(ctx, owner, msg)
	if len(replies) != 1 || !strings.Contains((<-replies).keys, "request_location") {
		t.Fatal("missing consent prompt")
	}
	if err := db.HideAppointmentHistory(ctx, owner.ID, slot.ID); err != nil {
		t.Fatal(err)
	}
	if !b.sharedLocation(ctx, owner, location) || len(replies) != 1 || !strings.Contains((<-replies).body, "expired") {
		t.Fatal("stale address used after consent")
	}
	if b.sharedLocation(ctx, owner, location) {
		t.Fatal("consent reused")
	}
	results := rankPlaces(ctx, model.Point{Lat: location.Location.Latitude, Lon: location.Location.Longitude},
		[]clinicPlace{{address: "City, Street 12", soonest: slot.DateTime}}, func(_ context.Context, address string) (model.Point, error) {
			if address != "City, Street 12" {
				t.Fatal("private details forwarded")
			}
			return model.Point{Lat: 52.21, Lon: 21.02}, nil
		})
	b.sendPlaces(owner, "places.distance_title", "apple", results, nil)
	out := <-replies
	if out.preview != "true" || !strings.Contains(out.body, "maps.apple.com") || strings.Contains(out.body, "52.231915") || strings.Contains(out.body, "21.006775") {
		t.Fatal("map should show only destination without preview")
	}
}

func TestPlacesAndPasswordPromptsAreExclusive(t *testing.T) {
	ctx := t.Context()
	b := testBot(t)
	user := createUser(t, b, 17, model.UserStatusActive)
	engine, err := watcher.Open(ctx, b.testDB(), watcher.Config{MasterKey: make([]byte, 32), MinimumInterval: time.Minute})
	requireNoError(t, err)
	defer engine.Close()
	b.cfg.Engine = engine
	id, err := b.db.CreateWatch(ctx, model.Watch{UserID: user.ID, CityID: 1, ServiceID: 1, NextDays: 10, CheckIntervalSeconds: 300})
	requireNoError(t, err)
	_, _, err = b.testDB().UpsertAppointmentHistory(ctx, id, model.Appointment{Fingerprint: "clinic", Address: "Street 12", DateTime: time.Now().Add(time.Hour)})
	requireNoError(t, err)
	send := func(command string) {
		b.handleUpdate(ctx, tgbotapi.Update{Message: &tgbotapi.Message{
			Chat: &tgbotapi.Chat{ID: 17, Type: "private"}, From: &tgbotapi.User{ID: 17}, Text: command,
			Entities: []tgbotapi.MessageEntity{{Type: "bot_command", Length: len(strings.Fields(command)[0])}},
		}})
	}
	send("/connect")
	send("/places distance")
	if _, ok := b.placeRequests.Load(user.TelegramUserID); ok {
		t.Fatal("bot asked for location during login")
	}
	send("/cancel")
	send("/places distance")
	if _, ok := b.placeRequests.Load(user.TelegramUserID); !ok {
		t.Fatal("location unavailable after cancellation")
	}
	b.handleAction(ctx, user.TelegramUserID, "connect:password", nil)
	if _, ok := b.placeRequests.Load(user.TelegramUserID); ok {
		t.Fatal("stale location request survived a password prompt")
	}
}
