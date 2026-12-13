package bot

import (
	"context"
	"strconv"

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
		to.Channel != "telegram" || to.Address != strconv.FormatInt(user.TelegramChatID, 10) {
		return delivery.Result{Outcome: delivery.Rejected}
	}
	var receipt string
	if msg.Kind == delivery.SlotsFound {
		var id int
		id, err = b.NotifyAppointments(ctx, user, msg.Watch, msg.Slots[:min(10, len(msg.Slots))], len(msg.Slots))
		if id > 0 {
			receipt = strconv.Itoa(id)
		}
	} else {
		err = b.NotifyBooking(ctx, user, msg.Booking, msg.Kind)
	}
	if err != nil {
		// The legacy widget transport cannot prove that a failed request did not
		// reach Telegram. An automatic retry could duplicate a medical notice.
		return delivery.Result{Outcome: delivery.Unknown}
	}
	return delivery.Result{Outcome: delivery.Accepted, Receipt: receipt}
}
