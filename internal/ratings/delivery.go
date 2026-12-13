package ratings

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

// Preview reserves the delivery and fallback budget. Never modify a shared batch.
func (s *Service) Preview(ctx context.Context, user model.User, items []model.AppointmentHistory, limit int) []model.AppointmentHistory {
	deadline, bounded := ctx.Deadline()
	if s == nil || limit <= 0 || !user.IsActive() || !user.Ratings.UsesZnanyLekarz() || bounded && time.Until(deadline) < 20*time.Second+DisplayTimeout {
		return items
	}
	out := slices.Clone(items)
	s.EnrichPreview(ctx, user, out, limit)
	return out
}

type previewSender struct {
	service *Service
	next    delivery.RatingPreview
}

func (p previewSender) Deliver(ctx context.Context, to delivery.Destination, msg delivery.Message) delivery.Result {
	if msg.Kind == delivery.SlotsFound && msg.Watch.UserID == to.UserID && len(msg.Slots) > 0 {
		if limit := p.next.RatingPreviewLimit(len(msg.Slots)); limit > 0 {
			// A slow consent check may not consume the network budget.
			read, stop := context.WithTimeout(ctx, 200*time.Millisecond)
			user, err := p.service.db.UserByID(read, to.UserID)
			stop()
			if err == nil && user.ID == to.UserID {
				msg.Slots = p.service.Preview(ctx, user, msg.Slots, limit)
			}
		}
	}
	return p.next.Deliver(ctx, to, msg)
}

func (s *Service) WrapSenders(senders map[delivery.Route]delivery.Sender) map[delivery.Route]delivery.Sender {
	if s == nil {
		return senders
	}
	out := maps.Clone(senders)
	for route, sender := range senders {
		if next, ok := sender.(delivery.RatingPreview); ok {
			out[route] = previewSender{s, next}
		}
	}
	return out
}
