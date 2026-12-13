package bot

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
)

// Deliver renders the Telegram preview only after confirming the bound address
// still belongs to this user. Neither a chat id nor a preview limit is a portal rule.
func (b *Bot) Deliver(ctx context.Context, to delivery.Destination, msg delivery.Message) delivery.Result {
	user, err := b.db.UserByID(ctx, to.UserID)
	if err != nil {
		return delivery.Result{Outcome: delivery.ProvenUnsent}
	}
	if !user.IsActive() || user.TelegramUserID <= 0 || user.TelegramChatID != user.TelegramUserID ||
		to.Channel != "telegram" || to.Instance != "default" || to.Address != strconv.FormatInt(user.TelegramChatID, 10) {
		return delivery.Result{Outcome: delivery.Rejected}
	}
	var id int
	switch msg.Kind {
	case delivery.SlotsFound:
		if len(msg.Slots) == 0 || msg.Watch.UserID != user.ID {
			return delivery.Result{Outcome: delivery.Rejected}
		}
		id, err = b.NotifyAppointments(ctx, user, msg.Watch, msg.Slots[:min(10, len(msg.Slots))], len(msg.Slots))
	case delivery.BookingConfirmed, delivery.BookingWatchKept, delivery.BookingUnknown, delivery.ReminderDay, delivery.ReminderTwoHours:
		if msg.Booking.UserID != user.ID {
			return delivery.Result{Outcome: delivery.Rejected}
		}
		id, err = b.notifyBooking(ctx, user, msg.Booking, msg.Kind)
	default:
		// Reconnect warnings can only be sent by the dedicated journal.
		return delivery.Result{Outcome: delivery.Rejected}
	}
	if failure, ok := errors.AsType[*widgetFailure](err); ok {
		return failure.result
	}
	if err != nil || id <= 0 {
		return delivery.Result{Outcome: delivery.Unknown}
	}
	return delivery.Result{Outcome: delivery.Accepted, Receipt: strconv.Itoa(id)}
}

// Retain the delivery decision without exposing request URLs, tokens or body.
type widgetFailure struct{ result delivery.Result }

func (*widgetFailure) Error() string { return "Telegram notification delivery failed" }

// A 4xx HTTP rejection is authoritative even when its JSON was truncated.
// A gateway 5xx, a lost response and an accepted response without a receipt
// are ambiguous. Never retry them or downgrade them to plain text.
func (c *reconnectHTTP) widgetFailure(err error) error {
	code, delay := c.status, c.retryAfter
	if apiErr, ok := errors.AsType[*tgbotapi.Error](err); ok {
		if code >= 200 && code < 300 {
			code = apiErr.Code
		}
		if code == apiErr.Code {
			delay = max(delay, time.Duration(apiErr.RetryAfter)*time.Second)
		}
	}
	result := delivery.Result{Outcome: delivery.Unknown}
	switch {
	case code == http.StatusTooManyRequests:
		result = delivery.Result{Outcome: delivery.ProvenUnsent, RetryAfter: delay}
	case code == http.StatusForbidden:
		result = delivery.Result{Outcome: delivery.ProvenUnsent, RetryAfter: max(6*time.Hour, delay)}
	case code >= 400 && code < 500 && code != http.StatusRequestTimeout:
		result.Outcome = delivery.Rejected
	case c.failedBeforeConnection && c.connectionAttempted:
		// A custom transport that emitted no trace may already have sent it.
		result.Outcome = delivery.ProvenUnsent
	}
	return &widgetFailure{result}
}
