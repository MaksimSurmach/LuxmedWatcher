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
 username TEXT NOT NULL DEFAULT '', verified_at %[6]s NOT NULL, revoked_at %[6]s,
 PRIMARY KEY (issuer,subject)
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
 UNIQUE(user_id,id), UNIQUE(channel,instance,address)
);
CREATE TABLE subscriptions (
 destination_id %[5]s NOT NULL REFERENCES destinations(id) ON DELETE CASCADE,
 event_kind TEXT NOT NULL, enabled BOOLEAN NOT NULL, PRIMARY KEY(destination_id,event_kind)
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

func (db *DB) UserByProfileKey(ctx context.Context, key int64) (model.User, error) {
	return scanUser(db.sql.QueryRowContext(ctx, userSelect+" WHERE b.profile_key=$1", key))
}

func (db *DB) UserByTelegramID(ctx context.Context, id int64) (model.User, error) {
	return db.ResolveIdentity(ctx, "telegram", strconv.FormatInt(id, 10))
}

// ProvisionIdentity is a trusted bootstrap operation. A matching address, name or
// profile never authorizes linking a new subject to an existing account.
func (db *DB) ProvisionIdentity(ctx context.Context, issuer, subject string, profile int64, locale string) (model.User, error) {
	if issuer == "telegram" || profile < 0 {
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
	var id int64
	err = tx.QueryRowContext(ctx, "SELECT user_id FROM user_identities WHERE issuer=$1 AND subject=$2 AND revoked_at IS NULL", issuer, subject).Scan(&id)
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
	default:
		if _, err = tx.ExecContext(ctx, "UPDATE users SET last_seen_at=$1,display_name=CASE WHEN $2='' THEN display_name ELSE $2 END WHERE id=$3", now, u.DisplayName, id); err != nil {
			return model.User{}, err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE user_identities SET username=$1 WHERE issuer=$2 AND subject=$3", u.Username, issuer, subject); err != nil {
			return model.User{}, err
		}
	}
	if issuer == "telegram" && u.TelegramChatID > 0 && u.TelegramChatID == u.TelegramUserID {
		if _, err = tx.ExecContext(ctx, `INSERT INTO destinations(user_id,channel,instance,address,verified_at)
 VALUES($1,'telegram','default',$2,$3) ON CONFLICT(channel,instance,address) DO NOTHING`, id, subject, now); err != nil {
			return model.User{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return model.User{}, err
	}
	return db.UserByID(ctx, id)
}
