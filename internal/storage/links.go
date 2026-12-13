package storage

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

const linkSchema = `
CREATE TABLE link_challenges (
 user_id %[5]s PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 issuer TEXT NOT NULL,subject TEXT NOT NULL,digest TEXT NOT NULL UNIQUE,
 expires_unix BIGINT NOT NULL
);`

// A secondary login cannot create further logins or revoke the primary.
const primaryAccount = `SELECT u.id FROM users u JOIN user_identities i ON i.user_id=u.id
 WHERE u.id=$1 AND i.issuer=$2 AND i.subject=$3 AND NOT i.secondary_login
 AND i.revoked_at IS NULL AND u.status='active'`

// IsPrimaryIdentity distinguishes an operator-provisioned account from
// secondary logins, irrespective of how many channels the owner has linked.
func (db *DB) IsPrimaryIdentity(ctx context.Context, owner int64, src, sub string) (bool, error) {
	var ok bool
	err := db.sql.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM user_identities
 WHERE user_id=$1 AND issuer=$2 AND subject=$3 AND NOT secondary_login AND revoked_at IS NULL)`, owner, src, sub).Scan(&ok)
	return ok, err
}

func (db *DB) LinkedTelegram(ctx context.Context, owner int64, src, sub string) (int64, error) {
	var id int64
	err := db.sql.QueryRowContext(ctx, `SELECT COALESCE((SELECT CAST(subject AS BIGINT) FROM user_identities
 WHERE user_id IN (`+primaryAccount+`) AND issuer='telegram' AND secondary_login AND revoked_at IS NULL),0)`, owner, src, sub).Scan(&id)
	return id, err
}

func validLinkTarget(issuer, subject string) bool {
	if issuer == "telegram" {
		id, err := strconv.ParseInt(subject, 10, 64)
		return err == nil && id > 0 && id <= 1<<53-1 && strconv.FormatInt(id, 10) == subject
	}
	return issuer != "" && strings.TrimSpace(issuer) == issuer && strings.TrimSpace(subject) != ""
}

// A /start message can create an empty pending Telegram stub. It is never
// an account merge. Reject even pending accounts with a preference change,
// activity, another login, subscription or non-default destination.
const pristineTelegram = `SELECT u.id FROM users u JOIN user_identities i ON i.user_id=u.id
 WHERE i.issuer='telegram' AND i.subject=$1 AND NOT i.secondary_login AND i.revoked_at IS NULL
 AND u.status='pending_invite' AND u.role='user' AND u.updated_at=u.created_at
 AND u.credential_revision=0 AND u.credential_save_revision=0 AND u.preferred_city_id IS NULL
 AND NOT u.ratings_enabled AND u.ratings_znanylekarz
 AND NOT EXISTS (SELECT 1 FROM user_identities x WHERE x.user_id=u.id AND (x.issuer<>'telegram' OR x.subject<>$1))
 AND NOT EXISTS (SELECT 1 FROM destinations d WHERE d.user_id=u.id AND
    (d.channel<>'telegram' OR d.instance<>'default' OR d.address<>$1 OR NOT d.enabled OR d.revision<>1
     OR EXISTS(SELECT 1 FROM subscriptions s WHERE s.destination_id=d.id)))
 AND NOT EXISTS (SELECT 1 FROM luxmed_accounts WHERE user_id=u.id)
 AND NOT EXISTS (SELECT 1 FROM luxmed_access WHERE user_id=u.id)
 AND NOT EXISTS (SELECT 1 FROM luxmed_reconnect WHERE user_id=u.id)
 AND NOT EXISTS (SELECT 1 FROM luxmed_reconnect_unsent WHERE user_id=u.id)
 AND NOT EXISTS (SELECT 1 FROM luxmed_search_cooldown WHERE user_id=u.id)
 AND NOT EXISTS (SELECT 1 FROM watches WHERE user_id=u.id)
 AND NOT EXISTS (SELECT 1 FROM bookings WHERE user_id=u.id)
 AND NOT EXISTS (SELECT 1 FROM booking_exclusions WHERE user_id=u.id)
 AND NOT EXISTS (SELECT 1 FROM favorite_facilities WHERE user_id=u.id)
 AND NOT EXISTS (SELECT 1 FROM events WHERE user_id=u.id)
 AND NOT EXISTS (SELECT 1 FROM invite_codes WHERE created_by_user_id=u.id)
 AND NOT EXISTS (SELECT 1 FROM link_challenges WHERE user_id=u.id)`

// Lock any pending stub before checking its dependencies. The same lock order
// is used by provisioning. A competing activation must win or lose atomically.
func (db *DB) linkTarget(ctx context.Context, tx *sql.Tx, issuer, subject string) (int64, error) {
	if !validLinkTarget(issuer, subject) {
		return 0, watches.ErrInvalid
	}
	q := `SELECT u.id FROM user_identities i JOIN users u ON u.id=i.user_id WHERE i.issuer=$1 AND i.subject=$2`
	if db.postgres {
		q += " FOR UPDATE OF u,i"
	}
	var id int64
	err := tx.QueryRowContext(ctx, q, issuer, subject).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if issuer != "telegram" {
		return 0, watches.ErrForbidden
	}
	err = tx.QueryRowContext(ctx, pristineTelegram, subject).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, watches.ErrForbidden
	}
	return id, err
}

func (db *DB) StartLink(ctx context.Context, owner int64, src, sub, issuer, subject, digest string) error {
	if digest == "" {
		return watches.ErrInvalid
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := db.lockIdentity(ctx, tx, issuer, subject); err != nil {
		return err
	}
	if _, err := db.linkTarget(ctx, tx, issuer, subject); err != nil {
		return err
	}
	err = requireOneRow(tx.ExecContext(ctx, `INSERT INTO link_challenges(user_id,issuer,subject,digest,expires_unix)
 SELECT id,$4,$5,$6,$7 FROM (`+primaryAccount+`) AS active
 WHERE $4<>'telegram' OR ($2<>'telegram' AND NOT EXISTS (SELECT 1 FROM user_identities
 WHERE user_id=$1 AND issuer='telegram' AND revoked_at IS NULL))
 ON CONFLICT(user_id) DO UPDATE SET issuer=excluded.issuer,subject=excluded.subject,digest=excluded.digest,expires_unix=excluded.expires_unix`,
		owner, src, sub, issuer, subject, digest, time.Now().Add(5*time.Minute).Unix()))
	if errors.Is(err, sql.ErrNoRows) {
		return watches.ErrForbidden
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) AcceptLink(ctx context.Context, issuer, subject, digest string) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := db.lockIdentity(ctx, tx, issuer, subject); err != nil {
		return err
	}
	var owner int64
	now := time.Now().UTC()
	err = tx.QueryRowContext(ctx, `DELETE FROM link_challenges
 WHERE issuer=$1 AND subject=$2 AND digest=$3 AND expires_unix>$4
 RETURNING user_id`, issuer, subject, digest, now.Unix()).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return watches.ErrForbidden
	}
	if err != nil {
		return err
	}
	stub, err := db.linkTarget(ctx, tx, issuer, subject)
	if err != nil {
		return err
	}
	q := `SELECT id FROM users WHERE id=$1 AND status='active' AND role<>''`
	if db.postgres {
		q += " FOR UPDATE"
	}
	if err := tx.QueryRowContext(ctx, q, owner).Scan(&owner); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return watches.ErrForbidden
		}
		return err
	}
	if stub != 0 {
		if err := requireOneRow(tx.ExecContext(ctx, "DELETE FROM users WHERE id=$1 AND status='pending_invite'", stub)); err != nil {
			return err
		}
	}
	err = requireOneRow(tx.ExecContext(ctx, `INSERT INTO user_identities(issuer,subject,user_id,verified_at,secondary_login)
 VALUES($1,$2,$3,$4,TRUE) ON CONFLICT DO NOTHING`, issuer, subject, owner, now))
	if errors.Is(err, sql.ErrNoRows) {
		return watches.ErrForbidden
	}
	if err != nil {
		return err
	}
	if issuer == "telegram" {
		err = requireOneRow(tx.ExecContext(ctx, `INSERT INTO destinations(user_id,channel,instance,address,verified_at,identity_issuer,identity_subject)
 VALUES($1,'telegram','default',$2,$3,'telegram',$2) ON CONFLICT DO NOTHING`, owner, subject, now))
		if errors.Is(err, sql.ErrNoRows) {
			return watches.ErrForbidden
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) RevokeLink(ctx context.Context, owner int64, src, sub, issuer, subject string) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := db.lockIdentity(ctx, tx, issuer, subject); err != nil {
		return err
	}
	err = requireOneRow(tx.ExecContext(ctx, `UPDATE user_identities SET revoked_at=$6
 WHERE user_id IN (`+primaryAccount+`) AND issuer=$4 AND subject=$5 AND secondary_login AND revoked_at IS NULL`,
		owner, src, sub, issuer, subject, time.Now().UTC()))
	if errors.Is(err, sql.ErrNoRows) {
		return watches.ErrForbidden
	}
	if err != nil {
		return err
	}
	if err := revokeLinkedDestinations(ctx, tx, owner, issuer, subject); err != nil {
		return err
	}
	return tx.Commit()
}

// BindWebLogin is for an explicit operator mapping to an already verified
// private Telegram account. Merely choosing the same profile is insufficient.
func (db *DB) BindWebLogin(ctx context.Context, telegramID int64, issuer, subject string) (model.User, error) {
	user, err := db.UserByTelegramID(ctx, telegramID)
	if err != nil || telegramID <= 0 || user.TelegramChatID != telegramID || user.ProfileKey != telegramID || !user.IsActive() || issuer == "telegram" || issuer == "" || subject == "" {
		return model.User{}, watches.ErrForbidden
	}
	primary, err := db.IsPrimaryIdentity(ctx, user.ID, "telegram", strconv.FormatInt(telegramID, 10))
	if err != nil || !primary {
		return model.User{}, watches.ErrForbidden
	}
	_, err = db.sql.ExecContext(ctx, `INSERT INTO user_identities(issuer,subject,user_id,verified_at,secondary_login)
 VALUES($1,$2,$3,$4,TRUE) ON CONFLICT(issuer,subject) DO NOTHING`, issuer, subject, user.ID, time.Now().UTC())
	if err != nil {
		return model.User{}, err
	}
	linked, err := db.ResolveIdentity(ctx, issuer, subject)
	if err != nil || linked.ID != user.ID {
		return model.User{}, watches.ErrForbidden
	}
	return linked, nil
}
