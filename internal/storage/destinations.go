package storage

import (
	"context"
	"database/sql"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
)

var _ store.DestinationRegistrar = (*DB)(nil)

var routePart = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// RegisterDestination binds a verified custom-channel recipient to one owner.
// Re-registering the same address is idempotent and preserves previous opt-outs.
// A revoked address may only be re-verified by its original owner.
func (db *DB) RegisterDestination(ctx context.Context, userID int64, route delivery.Route, address string) (int64, error) {
	if route.Channel == "telegram" || route.Channel == "webhook" || !routePart.MatchString(route.Channel) || !routePart.MatchString(route.Instance) ||
		address == "" || len(address) > 1024 || !utf8.ValidString(address) || strings.TrimSpace(address) != address || strings.IndexFunc(address, unicode.IsControl) >= 0 {
		return 0, delivery.ErrInvalidDestination
	}
	var id int64
	err := db.sql.QueryRowContext(ctx, `
 INSERT INTO destinations(user_id,channel,instance,address,verified_at)
 SELECT id,$2,$3,$4,$5 FROM users WHERE id=$1 AND status='active' AND role<>''
 ON CONFLICT(channel,instance,address) DO UPDATE SET enabled=TRUE,verified_at=excluded.verified_at
 WHERE destinations.user_id=excluded.user_id AND NOT destinations.managed_webhook
 RETURNING id`, userID, route.Channel, route.Instance, address, time.Now().UTC()).Scan(&id)
	return id, err
}

// RevokeDestination invalidates queued and leased snapshots. A later
// registration cannot authorize delivery of the owner's earlier events.
func (db *DB) RevokeDestination(ctx context.Context, userID, destinationID int64) error {
	return requireOneRow(db.sql.ExecContext(ctx, `
 UPDATE destinations SET enabled=FALSE,revision=revision+1
 WHERE user_id=$1 AND id=$2 AND channel NOT IN ('telegram','webhook')`, userID, destinationID))
}

func (db *DB) Destinations(ctx context.Context, userID int64) ([]delivery.Subscription, error) {
	rows, err := db.sql.QueryContext(ctx, `
 SELECT d.id,d.channel,d.instance,s.event_kind,s.enabled FROM destinations d
 JOIN users u ON u.id=d.user_id
 LEFT JOIN subscriptions s ON s.destination_id=d.id
 WHERE d.user_id=$1 AND u.status='active' AND u.role<>'' AND d.enabled AND d.verified_at IS NOT NULL
 ORDER BY d.id,s.event_kind`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []delivery.Subscription
	for rows.Next() {
		var recipient delivery.Subscription
		var kind sql.NullString
		var enabled sql.NullBool
		if err := rows.Scan(&recipient.ID, &recipient.Channel, &recipient.Instance, &kind, &enabled); err != nil {
			return nil, err
		}
		if len(result) == 0 || result[len(result)-1].ID != recipient.ID {
			recipient.Enabled = make(map[string]bool)
			for _, k := range delivery.EventKinds() {
				recipient.Enabled[k] = true
			}
			result = append(result, recipient)
		}
		if kind.Valid {
			result[len(result)-1].Enabled[kind.String] = enabled.Bool
		}
	}
	return result, rows.Err()
}

func (db *DB) SetSubscription(ctx context.Context, userID, destinationID int64, kind string, enabled bool) error {
	if !slices.Contains(delivery.EventKinds(), kind) {
		return delivery.ErrInvalidKind
	}
	// Only an actual change advances the kind's revision. This prevents a later
	// opt-in from reviving a stale delivery, without invalidating unrelated kinds.
	return requireOneRow(db.sql.ExecContext(ctx, `
 INSERT INTO subscriptions(destination_id,event_kind,enabled,revision)
 SELECT d.id,$3,$4,CASE WHEN $4 THEN 0 ELSE 1 END
 FROM destinations d JOIN users u ON u.id=d.user_id
 WHERE d.user_id=$1 AND d.id=$2 AND d.enabled AND d.verified_at IS NOT NULL AND u.status='active' AND u.role<>''
 ON CONFLICT(destination_id,event_kind) DO UPDATE SET
 revision=subscriptions.revision+CASE WHEN subscriptions.enabled=excluded.enabled THEN 0 ELSE 1 END,
 enabled=excluded.enabled`, userID, destinationID, kind, enabled))
}
