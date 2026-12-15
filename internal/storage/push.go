package storage

import (
	"context"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
)

const pushSchema = `
CREATE TABLE IF NOT EXISTS browser_push (
    destination_id BIGINT PRIMARY KEY REFERENCES destinations(id) ON DELETE CASCADE,
    subscription TEXT NOT NULL
);
`

// RegisterBrowserPush commits encrypted credentials and their destination atomically.
func (db *DB) RegisterBrowserPush(ctx context.Context, userID int64, issuer, subject, address, sealed string) (int64, error) {
	if sealed == "" {
		return 0, delivery.ErrInvalidDestination
	}
	return db.registerDestination(ctx, userID, delivery.Route{Channel: "webpush", Instance: "browser"}, address, issuer, subject, true, sealed)
}

func (db *DB) BrowserPush(ctx context.Context, d delivery.Destination) (string, error) {
	var encrypted string
	err := db.sql.QueryRowContext(ctx, `SELECT p.subscription FROM browser_push p JOIN destinations d ON d.id=p.destination_id
 WHERE d.id=$1 AND d.user_id=$2 AND d.address=$3 AND d.enabled AND d.channel='webpush'`, d.ID, d.UserID, d.Address).Scan(&encrypted)
	return encrypted, err
}

// ExpireBrowserPush handles a provider's 410 after network I/O. Lock the
// destination first, as registration does, then compare the exact ciphertext
// in a fresh snapshot so a concurrent re-enrollment always survives.
func (db *DB) ExpireBrowserPush(ctx context.Context, d delivery.Destination, sealed string) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := db.lockDestination(ctx, tx, d.ID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM browser_push WHERE destination_id=$1 AND subscription=$2
 AND EXISTS (SELECT 1 FROM destinations WHERE id=$1 AND user_id=$3 AND address=$4
 AND channel='webpush' AND instance='browser' AND enabled)`, d.ID, sealed, d.UserID, d.Address)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if err := requireOneRow(tx.ExecContext(ctx, "UPDATE destinations SET enabled=FALSE, revision=revision+1 WHERE id=$1", d.ID)); err != nil {
		return err
	}
	return tx.Commit()
}

// DisconnectNotification is narrower than RevokeDestination: only user-created
// routes of the bundled dashboard are eligible. Device credentials are erased.
func (db *DB) DisconnectNotification(ctx context.Context, userID, id int64) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireOneRow(tx.ExecContext(ctx, `UPDATE destinations SET enabled=FALSE, revision=revision+1
 WHERE user_id=$1 AND id=$2 AND enabled AND ((instance='browser' AND channel='webpush') OR
 (instance='configured' AND address LIKE 'watcher:%' AND channel NOT IN ('telegram','webhook')))`, userID, id)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM browser_push WHERE destination_id=$1`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ReconcileNotificationTargets runs before dispatch. A configured recipient
// cannot outlive its authorizing login, even if the address is unchanged.
// Temporary UI or sender switches do not constitute withdrawal of consent.
func (db *DB) ReconcileNotificationTargets(ctx context.Context, bindings map[[2]string]bool, refs map[string]bool) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id,identity_issuer,identity_subject,instance,address FROM destinations
 WHERE enabled AND identity_issuer IS NOT NULL AND (
   (instance='configured' AND address LIKE 'watcher:%' AND channel NOT IN ('telegram','webhook')) OR
   (instance='browser' AND channel='webpush' AND id IN (SELECT destination_id FROM browser_push)))`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var revoke []int64
	for rows.Next() {
		var id int64
		var issuer, subject, instance, address string
		if err := rows.Scan(&id, &issuer, &subject, &instance, &address); err != nil {
			return err
		}
		if !bindings[[2]string{issuer, subject}] || instance == "configured" && !refs[address] {
			revoke = append(revoke, id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range revoke {
		if _, err := tx.ExecContext(ctx, "UPDATE destinations SET enabled=FALSE, revision=revision+1 WHERE id=$1 AND enabled", id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM browser_push WHERE destination_id IN (SELECT id FROM destinations WHERE NOT enabled)"); err != nil {
		return err
	}
	return tx.Commit()
}
