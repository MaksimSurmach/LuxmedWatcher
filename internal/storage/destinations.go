package storage

import (
	"context"
	"database/sql"
	"errors"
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
var _ store.LinkedDestinationRegistrar = (*DB)(nil)

var routePart = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// RegisterDestination binds a verified custom-channel recipient to one owner.
// Re-registering the same address is idempotent and preserves previous opt-outs.
// A revoked address may only be re-verified by its original owner.
func (db *DB) RegisterDestination(ctx context.Context, userID int64, route delivery.Route, address string) (int64, error) {
	return db.registerDestination(ctx, userID, route, address, route.Channel, address, false, "")
}

// RegisterLinkedDestination binds a separately verified address to a login
// even when the channel or recipient differs from its issuer or subject.
func (db *DB) RegisterLinkedDestination(ctx context.Context, userID int64, route delivery.Route, address, issuer, subject string) (int64, error) {
	return db.registerDestination(ctx, userID, route, address, issuer, subject, true, "")
}

func (db *DB) registerDestination(ctx context.Context, userID int64, route delivery.Route, address, issuer, subject string, requireIdentity bool, pushSubscription string) (int64, error) {
	if route.Channel == "telegram" || route.Channel == "webhook" || !routePart.MatchString(route.Channel) || !routePart.MatchString(route.Instance) ||
		address == "" || len(address) > 1024 || !utf8.ValidString(address) || strings.TrimSpace(address) != address || strings.IndexFunc(address, unicode.IsControl) >= 0 {
		return 0, delivery.ErrInvalidDestination
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	// Lock before the upsert so revocation either follows this registration
	// or makes it fail. A known revoked identity is never an unbound address.
	if err := db.lockIdentity(ctx, tx, issuer, subject); err != nil {
		return 0, err
	}
	const query = "SELECT user_id,revoked_at IS NULL FROM user_identities WHERE issuer=$1 AND subject=$2"
	var owner int64
	var active bool
	var linkedIssuer, linkedSubject sql.NullString
	err = tx.QueryRowContext(ctx, query, issuer, subject).Scan(&owner, &active)
	switch {
	case errors.Is(err, sql.ErrNoRows) && !requireIdentity:
	case err != nil:
		return 0, err
	case !active || owner != userID:
		return 0, sql.ErrNoRows
	default:
		linkedIssuer = sql.NullString{String: issuer, Valid: true}
		linkedSubject = sql.NullString{String: subject, Valid: true}
	}

	var id int64
	err = tx.QueryRowContext(ctx, `
 INSERT INTO destinations(user_id,channel,instance,address,verified_at,identity_issuer,identity_subject)
 SELECT id,$2,$3,$4,$5,$6,$7 FROM users WHERE id=$1 AND status='active' AND role<>''
 ON CONFLICT(channel,instance,address) DO UPDATE SET enabled=TRUE,verified_at=excluded.verified_at,
 identity_issuer=excluded.identity_issuer,identity_subject=excluded.identity_subject
 WHERE destinations.user_id=excluded.user_id AND NOT destinations.managed_webhook
 AND (destinations.identity_issuer IS NULL OR
      (destinations.identity_issuer=excluded.identity_issuer AND destinations.identity_subject=excluded.identity_subject))
 RETURNING id`, userID, route.Channel, route.Instance, address, time.Now().UTC(), linkedIssuer, linkedSubject).Scan(&id)
	if err != nil {
		return 0, err
	}
	if pushSubscription != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO browser_push(destination_id,subscription) VALUES($1,$2)
         ON CONFLICT(destination_id) DO UPDATE SET subscription=excluded.subscription`, id, pushSubscription); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// The identity row has already been revoked by this transaction. Also cover
// exact-match destinations verified before their corresponding login existed.
func revokeLinkedDestinations(ctx context.Context, tx *sql.Tx, owner int64, issuer, subject string) error {
	_, err := tx.ExecContext(ctx, `UPDATE destinations SET enabled=FALSE, revision=revision+1
 WHERE user_id=$1 AND enabled AND ((identity_issuer=$2 AND identity_subject=$3)
 OR (identity_issuer IS NULL AND channel=$2 AND address=$3 AND channel NOT IN ('telegram','webhook')))`, owner, issuer, subject)
	return err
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
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = db.setSubscription(ctx, tx, userID, destinationID, kind, enabled); err != nil {
		return err
	}
	return tx.Commit()
}

// The destination exists even before the first opt-out creates a subscription.
// Read permissions in a separate statement after taking this lock so that a
// PostgreSQL waiter gets a fresh snapshot. SQLite starts immediate transactions.
func (db *DB) lockDestination(ctx context.Context, tx *sql.Tx, id int64) error {
	if !db.postgres {
		return nil
	}
	var locked int64
	return tx.QueryRowContext(ctx, "SELECT id FROM destinations WHERE id=$1 FOR NO KEY UPDATE", id).Scan(&locked)
}

func (db *DB) setSubscription(ctx context.Context, tx *sql.Tx, userID, destinationID int64, kind string, enabled bool) error {
	if err := db.lockDestination(ctx, tx, destinationID); err != nil {
		return err
	}
	// Only an actual change advances the kind's revision. This prevents a later
	// opt-in from reviving a stale delivery, without invalidating unrelated kinds.
	return requireOneRow(tx.ExecContext(ctx, `
 INSERT INTO subscriptions(destination_id,event_kind,enabled,revision)
 SELECT d.id,$3,$4,CASE WHEN $4 THEN 0 ELSE 1 END
 FROM destinations d JOIN users u ON u.id=d.user_id
 WHERE d.user_id=$1 AND d.id=$2 AND d.enabled AND d.verified_at IS NOT NULL AND u.status='active' AND u.role<>''
 ON CONFLICT(destination_id,event_kind) DO UPDATE SET
 revision=subscriptions.revision+CASE WHEN subscriptions.enabled=excluded.enabled THEN 0 ELSE 1 END,
 enabled=excluded.enabled`, userID, destinationID, kind, enabled))
}
