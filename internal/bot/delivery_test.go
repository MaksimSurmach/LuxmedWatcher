package bot

import (
	"net/http"
	"testing"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func TestTelegramDeliveryRejectsInvalidRecipientsBeforeNetwork(t *testing.T) {
	ctx := t.Context()
	bot := testBotWithTelegram(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected Telegram request")
		w.WriteHeader(http.StatusBadRequest)
	})
	web, err := bot.testDB().ProvisionIdentity(ctx, "site", "web-only", 0, "en")
	if err != nil {
		t.Fatal(err)
	}
	tg := createUser(t, bot, 12, model.UserStatusActive)
	route := delivery.Route{Channel: "telegram", Instance: "default"}
	for _, to := range []delivery.Destination{
		{Route: route, UserID: web.ID, Address: "0"},
		{Route: route, UserID: web.ID, Address: "12"},
		{Route: route, UserID: tg.ID, Address: "13"},
		{Route: delivery.Route{Channel: "telegram", Instance: "other"}, UserID: tg.ID, Address: "12"},
	} {
		msg := delivery.Message{Kind: delivery.BookingConfirmed, Booking: model.Booking{UserID: to.UserID}}
		if got := bot.Deliver(ctx, to, msg).Outcome; got != delivery.Rejected {
			t.Fatalf("invalid recipient: %v", got)
		}
	}
	to := delivery.Destination{Route: route, UserID: tg.ID, Address: "12"}
	for _, msg := range []delivery.Message{
		{Kind: delivery.ReconnectRequired},
		{Kind: delivery.BookingConfirmed, Booking: model.Booking{UserID: web.ID}},
		{Kind: delivery.SlotsFound, Watch: model.Watch{UserID: web.ID}, Slots: []model.AppointmentHistory{{ID: 1}}},
	} {
		if got := bot.Deliver(ctx, to, msg).Outcome; got != delivery.Rejected {
			t.Fatalf("invalid message: %v", got)
		}
	}
}
