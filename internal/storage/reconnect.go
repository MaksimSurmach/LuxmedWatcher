package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
)

const reconnectRequiredQuery = `SELECT EXISTS (SELECT 1 FROM luxmed_reconnect WHERE user_id=$1)`
const reconnectEpisodeSQL = `COALESCE((SELECT episode_id FROM luxmed_reconnect WHERE user_id=$1), '')`
const signInErrorsSQL = `('luxmed_authentication', 'luxmed_account_missing')`
const watchSignInError = `last_error IN ` + signInErrorsSQL

func (db *DB) LuxMedReconnectRequired(ctx context.Context, userID int64) (bool, error) {
	var required bool
	err := db.sql.QueryRowContext(ctx, reconnectRequiredQuery, userID).Scan(&required)
	return required, err
}

func (db *DB) LuxMedReconnectEpisode(ctx context.Context, userID int64) (string, error) {
	var episodeID string
	err := db.sql.QueryRowContext(ctx, `SELECT `+reconnectEpisodeSQL, userID).Scan(&episodeID)
	return episodeID, err
}

type LuxMedAccessStatus = store.LuxMedAccessStatus
type LuxMedAccessSnapshot = store.LuxMedAccessSnapshot

const LuxMedAccessUnchecked = store.LuxMedAccessUnchecked
const LuxMedAccessConnected = store.LuxMedAccessConnected
const LuxMedAccessPending = store.LuxMedAccessPending
const LuxMedAccessRejected = store.LuxMedAccessRejected
const LuxMedAccessPaused = store.LuxMedAccessPaused
const LuxMedAccessNoSearches = store.LuxMedAccessNoSearches
const accessStatusSQL = `COALESCE((SELECT status FROM luxmed_access WHERE user_id=$1), '')`

func (db *DB) SetLuxMedAccessStatus(ctx context.Context, userID int64, status LuxMedAccessStatus, requiresTerms bool) error {
	return setLuxMedAccessStatus(ctx, db.sql, userID, status, requiresTerms)
}

func hasAccountTermsRequirement(userID string) string {
	return `EXISTS (SELECT 1 FROM luxmed_access WHERE user_id=` + userID + ` AND requires_terms)`
}

func setLuxMedAccessStatus(ctx context.Context, writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, userID int64, status LuxMedAccessStatus, requiresTerms bool) error {
	_, err := writer.ExecContext(ctx, `
		INSERT INTO luxmed_access (user_id, status, requires_terms, confirmed_unix)
		VALUES ($1, $2, $3 OR ($2<>$4 AND `+hasWatchSignInError("$5", "$6")+`), CASE WHEN $2=$4 THEN CAST($7 AS BIGINT) ELSE NULL END)
		ON CONFLICT (user_id) DO UPDATE SET
			status=excluded.status,
			confirmed_unix=COALESCE(excluded.confirmed_unix, luxmed_access.confirmed_unix),
			requires_terms=excluded.status<>$4 AND (luxmed_access.requires_terms OR excluded.requires_terms)
		WHERE excluded.status=$4 OR luxmed_access.status<>excluded.status OR (excluded.requires_terms AND NOT luxmed_access.requires_terms)
	`, userID, status, requiresTerms, LuxMedAccessConnected, domain.WatchStatusActive, domain.WatchStatusPaused, time.Now().Unix())
	return err
}

func (db *DB) WatchesWithReconnectState(ctx context.Context, userID int64) ([]domain.Watch, LuxMedAccessSnapshot, error) {
	var access LuxMedAccessSnapshot
	tx, err := db.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, access, err
	}
	defer tx.Rollback()

	watches, err := watchesByUser(ctx, tx, userID)
	if err != nil {
		return nil, access, err
	}
	var requiresTerms, staleSignInError bool
	err = tx.QueryRowContext(ctx, `
		SELECT `+reconnectEpisodeSQL+`, `+accessStatusSQL+`,
			`+hasAccountTermsRequirement("$1")+`, `+hasWatchSignInError("$2", "$3")+`,
			EXISTS (SELECT 1 FROM luxmed_accounts WHERE user_id=$1 AND use_saved_login),
			EXISTS (SELECT 1 FROM luxmed_accounts WHERE user_id=$1),
			credential_revision, credential_save_revision, (SELECT confirmed_unix FROM luxmed_access WHERE user_id=$1)
		FROM users WHERE id=$1
		`,
		userID, domain.WatchStatusActive, domain.WatchStatusPaused,
	).Scan(
		&access.EpisodeID, &access.Status, &requiresTerms, &staleSignInError,
		&access.SavedLogin, &access.HasCredentials, &access.CredentialRevision, &access.CredentialSaveRevision, &access.ConfirmedUnix,
	)
	if err != nil {
		return nil, access, err
	}
	if err := tx.Commit(); err != nil {
		return nil, access, err
	}
	if len(watches) == 0 && (access.EpisodeID != "" || requiresTerms || access.Status == LuxMedAccessPending) {
		access.Status = LuxMedAccessNoSearches
	} else if access.Status != LuxMedAccessPending {
		switch {
		case access.EpisodeID != "":
			access.Status = LuxMedAccessPaused
		case staleSignInError:
			access.Status = LuxMedAccessRejected
		case access.Status == "":
			access.Status = LuxMedAccessUnchecked
		}
	}
	return watches, access, nil
}

func (db *DB) BeginLuxMedReconnect(ctx context.Context, userID int64) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := db.beginLuxMedReconnect(ctx, tx, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) BeginLuxMedReconnectForMode(ctx context.Context, owner domain.User) error {
	return db.withCredentialRevision(ctx, owner, func(tx *sql.Tx) error {
		return db.beginLuxMedReconnect(ctx, tx, owner.ID)
	})
}

func (db *DB) SetLuxMedAccessForMode(ctx context.Context, owner domain.User, status LuxMedAccessStatus, requiresTerms bool) error {
	return db.withCredentialRevision(ctx, owner, func(tx *sql.Tx) error {
		return setLuxMedAccessStatus(ctx, tx, owner.ID, status, requiresTerms)
	})
}

func (db *DB) beginLuxMedReconnect(ctx context.Context, tx *sql.Tx, userID int64) error {
	first, end := model.SearchDateBounds(time.Now())
	_, err := tx.ExecContext(ctx, `
		INSERT INTO luxmed_reconnect (user_id, episode_id)
		SELECT $1, $3
		WHERE `+db.hasCurrentReconnectSearch("$2", "$4", "$5")+`
		ON CONFLICT (user_id) DO NOTHING
	`, userID, domain.WatchStatusActive, rand.Text(), first.UTC(), end.UTC())
	if err != nil {
		return err
	}
	if err = queueReconnectEvent(ctx, tx, userID); err != nil {
		return err
	}
	return setLuxMedAccessStatus(ctx, tx, userID, LuxMedAccessRejected, true)
}

func (db *DB) hasCurrentReconnectSearch(status, first, end string) string {
	return `EXISTS (SELECT 1 FROM watches WHERE user_id=$1 AND status=` + status +
		` AND ` + db.currentSearchWindow(first, end) + `)`
}

func (db *DB) currentSearchWindow(first, end string) string {
	from, to := db.dateTimeSQL("date_from"), db.dateTimeSQL("date_to")
	return `(date_to IS NULL OR ` + to + ` >= ` + db.dateTimeSQL(first) + `)
		AND (date_from IS NULL OR ` + from + ` < ` + db.dateTimeSQL(end) + `)
		AND (date_from IS NULL OR date_to IS NULL OR ` + from + ` <= ` + to + `)`
}

func hasWatchSignInError(active, paused string) string {
	return `EXISTS (SELECT 1 FROM watches WHERE user_id=$1 AND status IN (` + active + `, ` + paused + `)
		AND ` + watchSignInError + `)`
}

type LuxMedVerification = store.LuxMedVerification

func (db *DB) LuxMedReconnectVerification(ctx context.Context, userID int64) (LuxMedVerification, error) {
	return luxMedReconnectVerification(ctx, db.sql.DB, userID)
}

func luxMedReconnectVerification(ctx context.Context, reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, userID int64) (LuxMedVerification, error) {
	var verification LuxMedVerification
	err := reader.QueryRowContext(ctx, `
		SELECT `+reconnectEpisodeSQL+`,
		    `+hasAccountTermsRequirement("$1")+` OR `+hasWatchSignInError("$2", "$3")+`,
		    EXISTS (SELECT 1 FROM watches WHERE user_id=$1 AND status IN ($2, $3))
	`, userID, domain.WatchStatusActive, domain.WatchStatusPaused).Scan(
		&verification.EpisodeID, &verification.RequiresTerms, &verification.HasSavedWatches,
	)
	verification.RequiresTerms = verification.RequiresTerms || verification.EpisodeID != ""
	return verification, err
}

type ReconnectDeliveryClaim = store.ReconnectDeliveryClaim

const blockedReconnectRetry = 7 * 24 * time.Hour

// On a database error the returned ID identifies the attempted reservation, even if it committed.
func (db *DB) ClaimLuxMedReconnectDelivery(ctx context.Context, userID int64, now time.Time) (ReconnectDeliveryClaim, error) {
	return db.claimLuxMedReconnectDelivery(ctx, userID, now, nil)
}

func (db *DB) ClaimLuxMedReconnectDeliveryForMode(ctx context.Context, owner domain.User, now time.Time) (ReconnectDeliveryClaim, error) {
	return db.claimLuxMedReconnectDelivery(ctx, owner.ID, now, &owner)
}

func (db *DB) claimLuxMedReconnectDelivery(ctx context.Context, userID int64, now time.Time, owner *domain.User) (ReconnectDeliveryClaim, error) {
	claim := ReconnectDeliveryClaim{ID: rand.Text()}
	first, end := model.SearchDateBounds(now)
	args := []any{userID, now.UTC(), claim.ID, domain.WatchStatusActive, first.UTC(), end.UTC()}
	guard := ""
	if owner != nil {
		// Keep the revision check inside the reservation statement. Its claim ID
		// remains journalable if the database applies the write but reports an error.
		guard = ` AND EXISTS (SELECT 1 FROM users WHERE id=$1 AND credential_revision=$7 AND status=$8 AND role <> ''`
		if db.postgres {
			guard += ` FOR SHARE`
		}
		guard += `)`
		// The legacy reconnect journal is specific to the default private chat.
		// A stale caller must not bypass revocation or a changed subscription.
		guard += ` AND EXISTS (SELECT 1 FROM destinations d
 JOIN user_identities i ON i.user_id=d.user_id AND i.issuer=d.channel AND i.subject=d.address
 JOIN deliveries l ON l.destination_id=d.id AND l.destination_revision=d.revision AND l.status='journal'
 JOIN events e ON e.id=l.event_id AND e.episode_id=luxmed_reconnect.episode_id
 LEFT JOIN subscriptions s ON s.destination_id=d.id AND s.event_kind='reconnect_required'
 WHERE d.user_id=$1 AND d.channel='telegram' AND d.instance='default' AND d.address=$9
 AND l.subscription_revision=COALESCE(s.revision,0)
 AND d.verified_at IS NOT NULL AND d.enabled AND i.revoked_at IS NULL AND COALESCE(s.enabled,TRUE))`
		args = append(args, owner.CredentialRevision, domain.UserStatusActive, strconv.FormatInt(owner.TelegramChatID, 10))
	}
	// SQLite serializes the single write statement. PostgreSQL needs the
	// same destination lock as BeginDelivery, followed by a fresh snapshot.
	queryRow := db.sql.DB.QueryRowContext
	var tx *sql.Tx
	if owner != nil && db.postgres {
		var err error
		tx, err = db.sql.BeginTx(ctx, nil)
		if err != nil {
			return claim, err
		}
		defer tx.Rollback()
		var id int64
		err = tx.QueryRowContext(ctx, `SELECT d.id FROM users u JOIN destinations d ON d.user_id=u.id
  WHERE u.id=$1 AND d.channel='telegram' AND d.instance='default' AND d.address=$2
  FOR SHARE OF u,d`, userID, strconv.FormatInt(owner.TelegramChatID, 10)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ReconnectDeliveryClaim{}, nil
		}
		if err != nil {
			return claim, err
		}
		queryRow = tx.QueryRowContext
	} else {
		guard += db.sql.claimFence(&args)
	}
	err := queryRow(ctx, `
		INSERT INTO luxmed_reconnect_delivery (user_id, attempts, claim_id)
		SELECT user_id, 1, $3 FROM luxmed_reconnect WHERE user_id=$1 AND NOT notified
		    AND `+db.hasCurrentReconnectSearch("$4", "$5", "$6")+guard+`
		ON CONFLICT (user_id) DO UPDATE SET attempts=luxmed_reconnect_delivery.attempts+1,
		    retry_at=NULL, claim_id=excluded.claim_id, last_failure_forbidden=FALSE
		WHERE `+db.dateTimeSQL("luxmed_reconnect_delivery.retry_at")+` <= `+db.dateTimeSQL("$2")+`
		RETURNING attempts
	`, args...).Scan(&claim.Attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return ReconnectDeliveryClaim{}, nil
	}
	if err == nil && tx != nil {
		err = tx.Commit()
	}
	return claim, err
}

func (db *DB) LuxMedReconnectDeliveryDue(ctx context.Context, userID int64, now time.Time) (bool, error) {
	var due bool
	first, end := model.SearchDateBounds(now)
	err := db.sql.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM luxmed_reconnect r
			LEFT JOIN luxmed_reconnect_delivery d ON d.user_id=r.user_id
			WHERE r.user_id=$1 AND NOT r.notified
			    AND (d.user_id IS NULL OR `+db.dateTimeSQL("d.retry_at")+` <= `+db.dateTimeSQL("$2")+`)
			    AND `+db.hasCurrentReconnectSearch("$3", "$4", "$5")+`
		)
	`, userID, now.UTC(), domain.WatchStatusActive, first.UTC(), end.UTC()).Scan(&due)
	return due, err
}

// A nonzero forbidden limit records a 403 and switches to weekly retries at the limit.
func (db *DB) RecordLuxMedReconnectRejection(
	ctx context.Context,
	userID int64,
	claim ReconnectDeliveryClaim,
	retryAt time.Time,
	forbiddenLimit int,
) error {
	_, err := db.recordLuxMedReconnectRejection(ctx, userID, claim, retryAt, forbiddenLimit)
	return err
}

func (db *DB) recordLuxMedReconnectRejection(ctx context.Context, userID int64, claim ReconnectDeliveryClaim, retryAt time.Time, forbiddenLimit int) (bool, error) {
	if claim.ID == "" {
		return false, errors.New("missing reconnect delivery claim ID")
	}
	blockedRetryAt := time.Now().UTC().Add(blockedReconnectRetry)
	if retryAt.After(blockedRetryAt) {
		blockedRetryAt = retryAt.UTC()
	}
	res, err := db.sql.ExecContext(ctx, `
		UPDATE luxmed_reconnect_delivery
		SET forbidden_failures=forbidden_failures + CASE WHEN $3 > 0 AND forbidden_failures < $3 THEN 1 ELSE 0 END,
		    last_failure_forbidden=($3 > 0),
		    retry_at=CASE WHEN $3 > 0 AND forbidden_failures + 1 >= $3
		                  THEN COALESCE($5, retry_at) ELSE COALESCE($2, retry_at) END
		WHERE user_id=$1 AND claim_id=$4 AND retry_at IS NULL
	`, userID, retryAt.UTC(), forbiddenLimit, claim.ID, blockedRetryAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n != 0, err
}

// ResumeLuxMedReconnectDelivery accelerates the latest confirmed 403.
func (db *DB) ResumeLuxMedReconnectDelivery(ctx context.Context, userID int64, now time.Time) error {
	_, err := db.sql.ExecContext(ctx, `
		UPDATE luxmed_reconnect_delivery
		SET forbidden_failures=0, retry_at=$2, last_failure_forbidden=FALSE
		WHERE user_id=$1 AND last_failure_forbidden
		    AND EXISTS (SELECT 1 FROM luxmed_reconnect WHERE user_id=$1 AND NOT notified)
	`, userID, now.UTC())
	return err
}

func (db *DB) ReserveLuxMedSearch(ctx context.Context, userID int64, started time.Time, interval time.Duration) (bool, error) {
	res, err := db.sql.ExecContext(ctx, `
		INSERT INTO luxmed_search_cooldown (user_id, started_at) VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET started_at=excluded.started_at
		WHERE `+db.dateTimeSQL("luxmed_search_cooldown.started_at")+` <= `+db.dateTimeSQL("$3")+`
	`, userID, started.UTC(), started.Add(-interval).UTC())
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	return rows > 0, err
}

func (db *DB) ReleaseLuxMedSearch(ctx context.Context, userID int64, started time.Time) error {
	_, err := db.sql.ExecContext(ctx, `
		DELETE FROM luxmed_search_cooldown WHERE user_id=$1 AND started_at=$2
	`, userID, started.UTC())
	return err
}

func (db *DB) MarkLuxMedReconnectNotified(ctx context.Context, userID int64) error {
	_, err := db.sql.ExecContext(ctx, `UPDATE luxmed_reconnect SET notified=TRUE WHERE user_id=$1`, userID)
	return err
}

func (db *DB) ResolveLuxMedReconnect(ctx context.Context, userID int64) error {
	return db.resolveLuxMedReconnect(ctx, userID, true)
}

func (db *DB) ResolveLuxMedReconnectForMode(ctx context.Context, owner domain.User, requeue bool) error {
	err := db.withCredentialRevision(ctx, owner, func(tx *sql.Tx) error {
		return db.resolveLuxMedReconnectTx(ctx, tx, owner.ID, requeue)
	})
	if err == nil {
		db.clearPendingReconnectRejections(owner.ID)
	}
	return err
}

func (db *DB) resolveLuxMedReconnect(ctx context.Context, userID int64, requeue bool) error {
	var pending bool
	err := db.sql.QueryRowContext(ctx, reconnectRequiredQuery+`
		OR EXISTS (SELECT 1 FROM watches WHERE user_id=$1 AND status IN ($2, $3) AND `+watchSignInError+`)
		OR `+accessStatusSQL+`<>$4`,
		userID, domain.WatchStatusActive, domain.WatchStatusPaused, LuxMedAccessConnected).Scan(&pending)
	if err != nil {
		return err
	}
	if !pending {
		db.clearPendingReconnectRejections(userID)
		return nil
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := db.resolveLuxMedReconnectTx(ctx, tx, userID, requeue); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	db.clearPendingReconnectRejections(userID)
	return nil
}

func (db *DB) resolveLuxMedReconnectTx(ctx context.Context, tx *sql.Tx, userID int64, requeue bool) error {
	result, err := tx.ExecContext(ctx, `DELETE FROM luxmed_reconnect WHERE user_id=$1`, userID)
	if err != nil {
		return err
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if removed > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM luxmed_reconnect_unsent WHERE user_id=$1`, userID); err != nil {
			return err
		}
	}
	// Sign-in errors can outlive a search that was paused before an episode opened.
	first, end := model.SearchDateBounds(time.Now())
	current := `status=$2 AND ` + db.currentSearchWindow("$6", "$7")
	_, err = tx.ExecContext(ctx, `
		UPDATE watches
		SET last_checked_at=CASE WHEN $4 AND `+current+` THEN NULL ELSE last_checked_at END, last_error=''
		WHERE user_id=$1 AND status IN ($2, $3) AND (($4 AND $5 AND `+current+`) OR `+watchSignInError+`)
	`, userID, domain.WatchStatusActive, domain.WatchStatusPaused, requeue, removed > 0, first.UTC(), end.UTC())
	if err != nil {
		return err
	}
	return setLuxMedAccessStatus(ctx, tx, userID, LuxMedAccessConnected, false)
}
