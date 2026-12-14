package storage

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

const identitySchema = `
CREATE TABLE user_identities (
 issuer TEXT NOT NULL, subject TEXT NOT NULL, user_id %[5]s NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 secondary_login BOOLEAN NOT NULL DEFAULT FALSE, username TEXT NOT NULL DEFAULT '', verified_at %[6]s NOT NULL, revoked_at %[6]s,
 PRIMARY KEY (issuer,subject), UNIQUE(user_id,issuer,subject)
);
CREATE INDEX identity_owner ON user_identities(user_id);
CREATE UNIQUE INDEX one_telegram_login ON user_identities(user_id) WHERE issuer='telegram' AND revoked_at IS NULL;
CREATE TABLE browser_bindings (
 user_id %[5]s PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 profile_key %[5]s NOT NULL UNIQUE CHECK(profile_key > 0 AND profile_key <= 9007199254740991)
);
CREATE TABLE destinations (
 id %[4]s, user_id %[5]s NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 channel TEXT NOT NULL, instance TEXT NOT NULL, address TEXT NOT NULL,
 verified_at %[6]s NOT NULL, enabled BOOLEAN NOT NULL DEFAULT TRUE, revision BIGINT NOT NULL DEFAULT 1,
 managed_webhook BOOLEAN NOT NULL DEFAULT FALSE CHECK(NOT managed_webhook OR (channel='webhook' AND instance='default')),
 identity_issuer TEXT, identity_subject TEXT,
 CHECK ((identity_issuer IS NULL) = (identity_subject IS NULL)),
 FOREIGN KEY(user_id,identity_issuer,identity_subject) REFERENCES user_identities(user_id,issuer,subject) ON DELETE CASCADE,
 UNIQUE(user_id,id), UNIQUE(channel,instance,address)
);
CREATE TABLE subscriptions (
 destination_id %[5]s NOT NULL REFERENCES destinations(id) ON DELETE CASCADE,
 event_kind TEXT NOT NULL, enabled BOOLEAN NOT NULL, revision BIGINT NOT NULL DEFAULT 0, PRIMARY KEY(destination_id,event_kind)
);
`

const userSelect = `SELECT u.id, COALESCE(CAST(t.subject AS BIGINT),0),
 CASE WHEN d.enabled THEN CAST(d.address AS BIGINT) ELSE 0 END, COALESCE(t.username,''),
 u.display_name,u.locale,u.preferred_city_id,u.preferred_city_name,u.status,u.role,
 u.created_at,u.updated_at,u.last_seen_at,u.credential_revision,u.credential_save_revision,
 u.ratings_enabled,u.ratings_znanylekarz,COALESCE(b.profile_key,0)
 FROM users u LEFT JOIN user_identities t ON t.user_id=u.id AND t.issuer='telegram' AND t.revoked_at IS NULL
 LEFT JOIN destinations d ON d.user_id=u.id AND d.channel='telegram' AND d.instance='default' AND d.address=t.subject
 LEFT JOIN browser_bindings b ON b.user_id=u.id`

func (db *DB) ResolveIdentity(ctx context.Context, issuer, subject string) (model.User, error) {
	return scanUser(db.sql.QueryRowContext(ctx, userSelect+` JOIN user_identities i ON i.user_id=u.id
 WHERE i.issuer=$1 AND i.subject=$2 AND i.revoked_at IS NULL`, issuer, subject))
}

func (db *DB) UserByID(ctx context.Context, id int64) (model.User, error) {
	return scanUser(db.sql.QueryRowContext(ctx, userSelect+" WHERE u.id=$1", id))
}

// ActiveTelegramProfiles checks deployment coverage without exposing chat identities.
func (db *DB) ActiveTelegramProfiles(ctx context.Context) ([]int64, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT COALESCE(b.profile_key,0) FROM users u
 JOIN user_identities i ON i.user_id=u.id AND i.issuer='telegram' AND i.revoked_at IS NULL
 LEFT JOIN browser_bindings b ON b.user_id=u.id WHERE u.status=$1 AND u.role<>''`, model.UserStatusActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (db *DB) UserByProfileKey(ctx context.Context, key int64) (model.User, error) {
	return scanUser(db.sql.QueryRowContext(ctx, userSelect+" WHERE b.profile_key=$1", key))
}

func (db *DB) UserByTelegramID(ctx context.Context, id int64) (model.User, error) {
	return db.ResolveIdentity(ctx, "telegram", strconv.FormatInt(id, 10))
}

// ProvisionIdentity is a trusted bootstrap operation. A matching address, name or
// profile never authorizes linking a new subject to an existing account.
func (db *DB) ProvisionIdentity(ctx context.Context, issuer, subject string, profile int64, locale string) (model.User, error) {
	if issuer == "telegram" || profile < 0 || profile > 9007199254740991 {
		return model.User{}, errors.New("reserved identity or invalid profile")
	}
	return db.provision(ctx, issuer, subject, model.User{ProfileKey: profile, Locale: locale, Status: model.UserStatusActive, Role: model.UserRoleUser})
}

func (db *DB) UpsertTelegramUser(ctx context.Context, user model.User) (model.User, error) {
	if user.TelegramUserID <= 0 {
		return model.User{}, errors.New("invalid Telegram subject")
	}
	user.ProfileKey = user.TelegramUserID
	return db.provision(ctx, "telegram", strconv.FormatInt(user.TelegramUserID, 10), user)
}

// PostgreSQL cannot row-lock an identity before its first appearance. Use
// this same key when a first login races confirmation or revocation.
func (db *DB) lockIdentity(ctx context.Context, tx *sql.Tx, issuer, subject string) error {
	if !db.postgres {
		return nil
	}
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1),hashtext($2))", issuer, subject)
	return err
}

func (db *DB) provision(ctx context.Context, issuer, subject string, u model.User) (model.User, error) {
	if strings.TrimSpace(issuer) == "" || strings.TrimSpace(subject) == "" {
		return model.User{}, errors.New("empty identity")
	}
	if u.Locale == "" {
		u.Locale = "ru"
	}
	if u.Status == "" {
		u.Status = model.UserStatusPendingInvite
	}
	if u.Role == "" {
		u.Role = model.UserRoleUser
	}
	now := time.Now().UTC()
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return model.User{}, err
	}
	defer tx.Rollback()
	if err := db.lockIdentity(ctx, tx, issuer, subject); err != nil {
		return model.User{}, err
	}
	var secondary, revoked bool
	var id, profile int64
	err = tx.QueryRowContext(ctx, `SELECT i.user_id,COALESCE(b.profile_key,0),i.secondary_login,i.revoked_at IS NOT NULL
 FROM user_identities i LEFT JOIN browser_bindings b ON b.user_id=i.user_id
 WHERE i.issuer=$1 AND i.subject=$2`, issuer, subject).Scan(&id, &profile, &secondary, &revoked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		err = tx.QueryRowContext(ctx, `INSERT INTO users(display_name,locale,status,role,created_at,updated_at,last_seen_at)
 VALUES($1,$2,$3,$4,$5,$5,$5) RETURNING id`, u.DisplayName, u.Locale, u.Status, u.Role, now).Scan(&id)
		if err != nil {
			return model.User{}, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO user_identities(issuer,subject,user_id,username,verified_at) VALUES($1,$2,$3,$4,$5)", issuer, subject, id, u.Username, now); err != nil {
			return model.User{}, err
		}
		if u.ProfileKey > 0 {
			if _, err = tx.ExecContext(ctx, "INSERT INTO browser_bindings(user_id,profile_key) VALUES($1,$2)", id, u.ProfileKey); err != nil {
				return model.User{}, err
			}
		}
	case err != nil:
		return model.User{}, err
	case revoked:
		return model.User{}, sql.ErrNoRows
	case secondary && issuer == "telegram":
		// A secondary login must not reset its web owner's name, profile or
		// privileges. Only the authenticated Telegram handle can be refreshed.
		if _, err = tx.ExecContext(ctx, "UPDATE user_identities SET username=$1 WHERE issuer=$2 AND subject=$3", u.Username, issuer, subject); err != nil {
			return model.User{}, err
		}
	case profile != u.ProfileKey:
		return model.User{}, errors.New("refusing to reassign an identity's browser profile")
	default:
		if _, err = tx.ExecContext(ctx, "UPDATE users SET last_seen_at=$1,display_name=CASE WHEN $2='' THEN display_name ELSE $2 END WHERE id=$3", now, u.DisplayName, id); err != nil {
			return model.User{}, err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE user_identities SET username=$1 WHERE issuer=$2 AND subject=$3", u.Username, issuer, subject); err != nil {
			return model.User{}, err
		}
	}
	if !secondary && issuer == "telegram" && u.TelegramChatID > 0 && u.TelegramChatID == u.TelegramUserID {
		if _, err = tx.ExecContext(ctx, `INSERT INTO destinations(user_id,channel,instance,address,verified_at,identity_issuer,identity_subject)
 VALUES($1,'telegram','default',$2,$3,'telegram',$2) ON CONFLICT(channel,instance,address) DO NOTHING`, id, subject, now); err != nil {
			return model.User{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return model.User{}, err
	}
	current, err := db.ResolveIdentity(ctx, issuer, subject)
	if err == nil && current.ID != id {
		return model.User{}, sql.ErrNoRows
	}
	return current, err
}

// SetWebhook provisions a verified operator-managed destination. An address
// change revokes old snapshots, including scheduled messages.
func (db *DB) SetWebhook(ctx context.Context, userID int64, address string) error {
	return db.updateWebhooks(ctx, map[int64]string{userID: address}, false)
}

// ReconcileWebhooks applies a complete operator configuration atomically.
// Empty or omitted addresses disable managed destinations. Existing subscriptions
// and destinations provisioned by other adapters are never adopted or modified.
func (db *DB) ReconcileWebhooks(ctx context.Context, byUser map[int64]string) error {
	return db.updateWebhooks(ctx, byUser, true)
}

func (db *DB) updateWebhooks(ctx context.Context, byUser map[int64]string, complete bool) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if db.postgres {
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext('watcher:managed-webhooks'))"); err != nil {
			return err
		}
	}
	if complete {
		query := "UPDATE destinations SET enabled=FALSE, revision=revision+1 WHERE managed_webhook AND enabled"
		args := make([]any, 0, len(byUser))
		params := make([]string, 0, len(byUser))
		for id := range byUser {
			args = append(args, id)
			params = append(params, "$"+strconv.Itoa(len(args)))
		}
		if len(args) != 0 {
			query += " AND user_id NOT IN (" + strings.Join(params, ",") + ")"
		}
		if _, err = tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	now := time.Now().UTC()
	for userID, address := range byUser {
		if _, err = tx.ExecContext(ctx, `UPDATE destinations SET enabled=FALSE, revision=revision+1
 WHERE user_id=$1 AND managed_webhook AND address<>$2 AND enabled`, userID, address); err != nil {
			return err
		}
		if address == "" {
			continue
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO destinations(user_id,channel,instance,address,verified_at,managed_webhook)
 VALUES($1,'webhook','default',$2,$3,TRUE)
 ON CONFLICT(channel,instance,address) DO UPDATE SET enabled=TRUE,verified_at=excluded.verified_at
 WHERE destinations.user_id=excluded.user_id AND destinations.managed_webhook`, userID, address, now)
		if err = requireOneRow(res, err); err != nil {
			return err
		}
	}
	return tx.Commit()
}
