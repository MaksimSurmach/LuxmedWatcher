package store

import (
	"context"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
)

// Destinations is the owner-scoped port used by authenticated sessions.
type Destinations interface {
	Destinations(context.Context, int64) ([]delivery.Subscription, error)
	SetSubscription(ctx context.Context, userID, destinationID int64, kind string, enabled bool) error
}

// DestinationRegistrar is a trusted host capability. The adapter verifies the
// address out of band. Never pass an unverified address from a session here.
// Telegram and managed webhooks use their own provisioning flows.
type DestinationRegistrar interface {
	RegisterDestination(ctx context.Context, userID int64, route delivery.Route, address string) (int64, error)
	RevokeDestination(ctx context.Context, userID, destinationID int64) error
}
