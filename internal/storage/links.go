package storage

import (
	"context"
	"database/sql"
	"errors"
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

func (db *DB) StartLink(ctx context.Context, owner int64, src, sub, issuer, subject, digest string) error {
	res, err := db.sql.ExecContext(ctx, `INSERT INTO link_challenges(user_id,issuer,subject,digest,expires_unix)
 SELECT id,$4,$5,$6,$7 FROM (`+primaryAccount+`) AS active
 WHERE $4<>'telegram' AND NOT EXISTS (SELECT 1 FROM user_identities WHERE issuer=$4 AND subject=$5)
 ON CONFLICT(user_id) DO UPDATE SET issuer=excluded.issuer,subject=excluded.subject,digest=excluded.digest,expires_unix=excluded.expires_unix`,
		owner, src, sub, issuer, subject, digest, time.Now().Add(5*time.Minute).Unix())
	return requireOneRow(res, err)
}

func (db *DB) AcceptLink(ctx context.Context, issuer, subject, digest string) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var owner int64
	now := time.Now().UTC()
	err = tx.QueryRowContext(ctx, `DELETE FROM link_challenges
 WHERE issuer=$1 AND subject=$2 AND digest=$3 AND expires_unix>$4 AND issuer<>'telegram'
 AND user_id IN (SELECT id FROM users WHERE status='active') RETURNING user_id`, issuer, subject, digest, now.Unix()).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return watches.ErrForbidden
	}
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO user_identities(issuer,subject,user_id,verified_at,secondary_login)
 VALUES($1,$2,$3,$4,TRUE) ON CONFLICT(issuer,subject) DO NOTHING`, issuer, subject, owner, now)
	if err = requireOneRow(res, err); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) RevokeLink(ctx context.Context, owner int64, src, sub, issuer, subject string) error {
	res, err := db.sql.ExecContext(ctx, `UPDATE user_identities SET revoked_at=$6
 WHERE user_id IN (`+primaryAccount+`) AND issuer=$4 AND subject=$5 AND secondary_login AND revoked_at IS NULL`,
		owner, src, sub, issuer, subject, time.Now().UTC())
	return requireOneRow(res, err)
}

// BindWebLogin is for an explicit operator mapping to an already verified
// private Telegram account. Merely choosing the same profile is insufficient.
func (db *DB) BindWebLogin(ctx context.Context, telegramID int64, issuer, subject string) (model.User, error) {
	user, err := db.UserByTelegramID(ctx, telegramID)
	if err != nil || telegramID <= 0 || user.TelegramChatID != telegramID || user.ProfileKey != telegramID || !user.IsActive() || issuer == "telegram" || issuer == "" || subject == "" {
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
