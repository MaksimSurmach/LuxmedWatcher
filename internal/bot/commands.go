package bot

import (
	"context"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/access"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
)

// Commands is the account coordinator shared by all authenticated adapters.
type Commands interface {
	ManualCheck(context.Context, model.Watch) (int, error)
	BookSlot(context.Context, model.User, int64) (model.Booking, bool, error)
	CheckWatchAccount(context.Context, model.User) error
	VerifyCredentialAttempt(model.User, portal.Credentials, *access.CredentialAttempt) error
	WithLuxMedClient(context.Context, model.User, func(portal.Client) error) error
	ResumeLuxMedReconnectDelivery(context.Context, int64) error
}

type Sender struct{ bot *Bot }

func (s *Sender) Deliver(ctx context.Context, to delivery.Destination, msg delivery.Message) delivery.Result {
	if !s.bot.enabled("telegram") {
		return delivery.Result{Outcome: delivery.ProvenUnsent, RetryAfter: time.Minute}
	}
	return s.bot.Deliver(ctx, to, msg)
}
func (s *Sender) NotifyLuxMedReconnect(ctx context.Context, u model.User) error {
	if !s.bot.enabled("telegram") {
		return &delivery.ReconnectDeliveryRejected{BeforeSend: true}
	}
	return s.bot.NotifyLuxMedReconnect(ctx, u)
}
