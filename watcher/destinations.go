package watcher

import (
	"context"
	"slices"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
)

// Destinations lists only the session owner's verified, enabled destinations.
// Addresses, device tokens and external account identifiers are not exposed.
func (s *Session) Destinations(ctx context.Context) ([]delivery.Subscription, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	return s.h.DB.Destinations(ctx, u.ID)
}

// SetSubscription changes one event kind on an existing destination. Opting
// back in only authorizes future events. An in-flight send cannot be recalled.
func (s *Session) SetSubscription(ctx context.Context, destinationID int64, kind string, enabled bool) error {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	if !slices.Contains(delivery.EventKinds(), kind) {
		return delivery.ErrInvalidKind
	}
	return s.h.DB.SetSubscription(ctx, u.ID, destinationID, kind, enabled)
}
