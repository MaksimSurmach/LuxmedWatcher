package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func (db *DB) SetUserActive(ctx context.Context, userID int64, role domain.UserRole) error {
	if role != domain.UserRoleUser && role != domain.UserRoleAdmin {
		return sql.ErrNoRows
	}
	return requireOneRow(db.sql.ExecContext(ctx, `UPDATE users SET status=$1, role=$2, updated_at=$3
 WHERE id=$4 AND status IN ('pending_invite','active')`, domain.UserStatusActive, role, time.Now().UTC(), userID))
}

func (db *DB) SetUserLocale(ctx context.Context, userID int64, locale string) error {
	_, err := db.sql.ExecContext(ctx, `UPDATE users SET locale=$1, updated_at=$2 WHERE id=$3`, locale, time.Now().UTC(), userID)
	return err
}

func (db *DB) SetUserPreferredCity(ctx context.Context, userID int64, city domain.City) error {
	_, err := db.sql.ExecContext(ctx, `UPDATE users SET preferred_city_id=$1, preferred_city_name=$2, updated_at=$3 WHERE id=$4`, city.ID, city.Name, time.Now().UTC(), userID)
	return err
}

func (db *DB) SetUserPreferences(ctx context.Context, userID int64, locale string, city domain.City) error {
	return db.SavePreferences(ctx, userID, locale, city, domain.RatingChanges{})
}

// An older client saving its city or language must leave rating settings alone.
func (db *DB) SavePreferences(ctx context.Context, userID int64, locale string, city domain.City, ratings domain.RatingChanges) error {
	res, err := db.sql.ExecContext(ctx, `
		UPDATE users SET locale=$1, preferred_city_id=NULLIF($2, 0), preferred_city_name=$3, updated_at=$4,
			ratings_enabled=COALESCE($5,ratings_enabled), ratings_znanylekarz=COALESCE($6,ratings_znanylekarz)
		WHERE id=$7
	`, locale, city.ID, city.Name, time.Now().UTC(), ratings.Enabled, ratings.ZnanyLekarz, userID)
	return requireOneRow(res, err)
}

func (db *DB) UpdateRatings(ctx context.Context, userID int64, changes domain.RatingChanges) (domain.RatingSettings, error) {
	var saved domain.RatingSettings
	err := db.sql.QueryRowContext(ctx, `
		UPDATE users SET ratings_enabled=COALESCE($1,ratings_enabled),
			ratings_znanylekarz=COALESCE($2,ratings_znanylekarz), updated_at=$3
		WHERE id=$4 RETURNING ratings_enabled,ratings_znanylekarz`,
		changes.Enabled, changes.ZnanyLekarz, time.Now().UTC(), userID).Scan(&saved.Enabled, &saved.ZnanyLekarz)
	return saved, err
}

func (db *DB) CreateInvite(ctx context.Context, code string, createdBy int64, maxUses int, expiresAt *time.Time) error {
	_, err := db.sql.ExecContext(ctx, `
		INSERT INTO invite_codes (code_hash, created_by_user_id, max_uses, used_count, expires_at, created_at)
		VALUES ($1, $2, $3, 0, $4, $5)
	`, HashInviteCode(code), createdBy, maxUses, expiresAt, time.Now().UTC())
	return err
}

// RedeemInviteForUser consumes an invitation only if the same transaction
// can activate its intended pending account.
func (db *DB) RedeemInviteForUser(ctx context.Context, code string, userID int64) (bool, error) {
	if userID <= 0 {
		return false, nil
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	res, err := tx.ExecContext(ctx, `
		UPDATE invite_codes SET used_count=used_count+1
		WHERE code_hash=$1 AND used_count < max_uses AND disabled_at IS NULL
		AND (expires_at IS NULL OR `+db.dateTimeSQL("expires_at")+` > `+db.dateTimeSQL("$2")+`)
	`, HashInviteCode(code), now)
	if err := requireOneRow(res, err); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	res, err = tx.ExecContext(ctx, `UPDATE users SET status=$1, updated_at=$2 WHERE id=$3 AND status=$4`,
		domain.UserStatusActive, now, userID, domain.UserStatusPendingInvite)
	if err := requireOneRow(res, err); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func requireOneRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}

func HashInviteCode(code string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(strings.ToLower(code))))
	return hex.EncodeToString(sum[:])
}

func (db *DB) SaveVerifiedLuxMedAccount(ctx context.Context, account domain.LuxMedAccount) error {
	return db.saveLuxMedAccount(ctx, account, true)
}

// SavePendingLuxMedAccount saves encrypted credentials and schedules access verification.
func (db *DB) SavePendingLuxMedAccount(ctx context.Context, account domain.LuxMedAccount) error {
	return db.saveLuxMedAccount(ctx, account, false)
}

func (db *DB) saveLuxMedAccount(ctx context.Context, account domain.LuxMedAccount, verified bool) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := upsertLuxMedAccount(ctx, tx, account); err != nil {
		return err
	}
	if err := db.finalizeLuxMedAccountSave(ctx, tx, account.UserID, verified); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if verified {
		db.clearPendingReconnectRejections(account.UserID)
	}
	return nil
}

func (db *DB) UpsertLuxMedAccount(ctx context.Context, account domain.LuxMedAccount) error {
	return upsertLuxMedAccount(ctx, db.sql, account)
}

type sqlExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

type sqlRowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func upsertLuxMedAccount(ctx context.Context, exec sqlExecutor, account domain.LuxMedAccount) error {
	_, err := exec.ExecContext(ctx, `
        INSERT INTO luxmed_accounts (user_id, login, encrypted_password, encrypted_session_data, session_expires_at, last_login_at, last_login_error, status, use_saved_login)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT(user_id) DO UPDATE SET
			login=excluded.login,
			use_saved_login=excluded.use_saved_login,
			encrypted_password=excluded.encrypted_password,
			encrypted_session_data=excluded.encrypted_session_data,
			session_expires_at=excluded.session_expires_at,
			last_login_at=excluded.last_login_at,
			last_login_error=excluded.last_login_error,
			status=excluded.status
	`, account.UserID, account.Login, account.EncryptedPassword, account.EncryptedSessionData, account.SessionExpiresAt, account.LastLoginAt, account.LastLoginError, account.Status, account.UseSavedLogin)
	return err
}

func (db *DB) finalizeLuxMedAccountSave(ctx context.Context, tx *sql.Tx, userID int64, verified bool) error {
	if verified {
		return db.resolveLuxMedReconnectTx(ctx, tx, userID, true)
	}
	first, end := model.SearchDateBounds(time.Now())
	_, err := tx.ExecContext(ctx, `
		UPDATE watches SET last_checked_at=NULL WHERE user_id=$1 AND status=$2
			AND `+db.currentSearchWindow("$3", "$4")+`
	`, userID, domain.WatchStatusActive, first.UTC(), end.UTC())
	return err
}

func (db *DB) LuxMedAccount(ctx context.Context, userID int64) (domain.LuxMedAccount, error) {
	return db.LoginAccount(ctx, userID, false)
}

// Browser installations use saved credentials only after the user explicitly opts in.
func (db *DB) LoginAccount(ctx context.Context, userID int64, browserConfigured bool) (domain.LuxMedAccount, error) {
	row := db.sql.QueryRowContext(ctx, `
		SELECT id, user_id, login, encrypted_password, encrypted_session_data, session_expires_at, last_login_at, last_login_error, status, use_saved_login
		FROM luxmed_accounts WHERE user_id=$1 AND (NOT $2 OR use_saved_login)
	`, userID, browserConfigured)
	var account domain.LuxMedAccount
	err := row.Scan(&account.ID, &account.UserID, &account.Login, &account.EncryptedPassword, &account.EncryptedSessionData, &account.SessionExpiresAt, &account.LastLoginAt, &account.LastLoginError, &account.Status, &account.UseSavedLogin)
	return account, err
}

func (db *DB) UpdateLuxMedAccountAuth(ctx context.Context, account domain.LuxMedAccount) error {
	if account.Status != domain.AccountStatusAuthFailed {
		return updateLuxMedAccountAuth(ctx, db.sql, account)
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := updateLuxMedAccountAuth(ctx, tx, account); err != nil {
		return err
	}
	if err := setLuxMedAccessStatus(ctx, tx, account.UserID, LuxMedAccessRejected, false); err != nil {
		return err
	}
	return tx.Commit()
}

func updateLuxMedAccountAuth(ctx context.Context, exec interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, account domain.LuxMedAccount) error {
	res, err := exec.ExecContext(ctx, `
		UPDATE luxmed_accounts SET last_login_at=$1, last_login_error=$2, status=$3
		WHERE user_id=$4 AND login=$5 AND encrypted_password=$6
	`, account.LastLoginAt, account.LastLoginError, account.Status, account.UserID, account.Login, account.EncryptedPassword)
	return requireOneRow(res, err)
}

func (db *DB) ForgetCredentials(ctx context.Context, owner domain.User) error {
	revisions := owner.CredentialRevisions()
	return db.removeCredentials(ctx, owner.ID, &revisions)
}

func (db *DB) DeleteLuxMedAccount(ctx context.Context, userID int64) error {
	return db.removeCredentials(ctx, userID, nil)
}

func (db *DB) removeCredentials(ctx context.Context, userID int64, revisions *domain.CredentialRevisions) error {
	pauseWatches := revisions == nil
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const invalidate = "UPDATE users SET credential_save_revision=credential_save_revision+1 WHERE id=$1"
	if revisions == nil {
		_, err = tx.ExecContext(ctx, invalidate, userID)
	} else {
		err = requireOneRow(tx.ExecContext(ctx, invalidate+`
			AND credential_revision=$2 AND credential_save_revision=$3 AND status=$4 AND role <> ''
		`, userID, revisions.CredentialRevision, revisions.CredentialSaveRevision, domain.UserStatusActive))
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCredentialsChanged
	}
	if err != nil {
		return err
	}
	var usedSavedLogin bool
	err = tx.QueryRowContext(ctx, `
		DELETE FROM luxmed_accounts WHERE user_id=$1 RETURNING use_saved_login
	`, userID).Scan(&usedSavedLogin)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !pauseWatches && !usedSavedLogin {
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, "UPDATE users SET credential_revision=credential_revision+1 WHERE id=$1", userID); err != nil {
		return err
	}
	if !pauseWatches {
		if err := db.finalizeLuxMedAccountSave(ctx, tx, userID, false); err != nil {
			return err
		}
		if err := db.setModeAccessStatus(ctx, tx, userID, LuxMedAccessUnchecked); err != nil {
			return err
		}
	}
	if pauseWatches {
		if _, err := tx.ExecContext(ctx, `UPDATE watches SET status=$1, updated_at=$2, config_version=config_version+1 WHERE user_id=$3 AND status=$4`, domain.WatchStatusPaused, time.Now().UTC(), userID, domain.WatchStatusActive); err != nil {
			return err
		}
		if err := setLuxMedAccessStatus(ctx, tx, userID, LuxMedAccessUnchecked, false); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) CreateWatch(ctx context.Context, watch domain.Watch) (int64, error) {
	now := time.Now().UTC()
	var id int64
	err := db.sql.QueryRowContext(ctx, `
		INSERT INTO watches (
			name, city_id, city_name, service_id, service_name, doctor_id, doctor_name, doctor_mode,
			facility_mode, facility_ids, facility_names, date_from, date_to, next_days, time_windows,
			check_interval_seconds, doctor_rules, user_id, status, created_at, updated_at, auto_book
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $20, $21)
		RETURNING id
	`, append(watchParameters(watch), watch.UserID, domain.WatchStatusActive, now, watch.AutoBook)...).Scan(&id)
	return id, err
}

func watchWriteError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return errors.Join(model.ErrWatchChanged, err)
	}
	return err
}

func (db *DB) UpdateWatch(ctx context.Context, watch domain.Watch) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Preserve a legacy sign-in error until the account has its own verification requirement.
	res, err := tx.ExecContext(ctx, `
		UPDATE watches SET name=$1, city_id=$2, city_name=$3, service_id=$4, service_name=$5, doctor_id=$6,
			doctor_name=$7, doctor_mode=$8, facility_mode=$9, facility_ids=$10, facility_names=$11, date_from=$12,
			date_to=$13, next_days=$14, time_windows=$15, check_interval_seconds=$16, doctor_rules=$17, updated_at=$18,
			last_checked_at=NULL, last_success_at=NULL, auto_book=FALSE, config_version=config_version+1,
			last_error=CASE WHEN `+watchSignInError+` AND NOT `+hasAccountTermsRequirement("$20")+`
				THEN last_error ELSE '' END
		WHERE id=$19 AND user_id=$20 AND status <> $21 AND config_version=$22
	`, append(watchParameters(watch), time.Now().UTC(), watch.ID, watch.UserID, domain.WatchStatusDeleted, watch.ConfigVersion)...)
	if err = requireOneRow(res, err); err != nil {
		return watchWriteError(err)
	}
	if err = invalidateWatchAvailability(ctx, tx, watch.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func invalidateWatchAvailability(ctx context.Context, tx *sql.Tx, watchID int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE appointment_history SET status=$1 WHERE watch_id=$2 AND status NOT IN ($1,$3)`,
		domain.HistoryStatusExpired, watchID, domain.HistoryStatusHidden)
	return err
}

func watchParameters(watch domain.Watch) []any {
	facilityIDs, _ := json.Marshal(watch.FacilityIDs)
	facilityNames, _ := json.Marshal(watch.FacilityNames)
	timeWindows, _ := json.Marshal(watch.TimeWindows)
	doctorRules, _ := json.Marshal(watch.DoctorRules)
	return []any{watch.Name, watch.CityID, watch.CityName, watch.ServiceID, watch.ServiceName,
		watch.DoctorID, watch.DoctorName, watch.DoctorMode, watch.FacilityMode, string(facilityIDs), string(facilityNames),
		watch.DateFrom, watch.DateTo, watch.NextDays, string(timeWindows), watch.CheckIntervalSeconds, string(doctorRules)}
}

func (db *DB) WatchesByUser(ctx context.Context, userID int64) ([]domain.Watch, error) {
	return watchesByUser(ctx, db.sql, userID)
}

type watchQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func watchesByUser(ctx context.Context, db watchQueryer, userID int64) ([]domain.Watch, error) {
	rows, err := db.QueryContext(ctx, watchSelect()+` WHERE user_id=$1 AND status <> $2 ORDER BY created_at DESC`, userID, domain.WatchStatusDeleted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWatches(rows, 0, true)
}

func (db *DB) ActiveBrowserWatchProfileKeys(ctx context.Context) ([]int64, error) {
	rows, err := db.sql.QueryContext(ctx, `
		SELECT b.profile_key FROM users u JOIN browser_bindings b ON b.user_id=u.id
		WHERE u.status=$1 AND u.role <> ''
			AND EXISTS (SELECT 1 FROM watches w WHERE w.user_id=u.id AND w.status=$2 AND w.`+watchFiltersUsable+`)
			AND NOT EXISTS (SELECT 1 FROM luxmed_accounts a WHERE a.user_id=u.id AND a.use_saved_login)
		ORDER BY b.profile_key`, domain.UserStatusActive, domain.WatchStatusActive)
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

// ReconnectWatchUsers includes password-only accounts without browser bindings.
// A profile key identifies a browser route, never an account or a login mode.
func (db *DB) ReconnectWatchUsers(ctx context.Context, browserIDs []int64) ([]domain.User, error) {
	args := []any{domain.UserStatusActive, domain.WatchStatusActive, domain.WatchStatusPaused, domain.AccountStatusActive}
	credentials := `EXISTS (SELECT 1 FROM luxmed_accounts a WHERE a.user_id=u.id AND a.status=$4)`
	if len(browserIDs) != 0 {
		params := make([]string, 0, len(browserIDs))
		for _, id := range browserIDs {
			args = append(args, id)
			params = append(params, "$"+strconv.Itoa(len(args)))
		}
		credentials += ` OR b.profile_key IN (` + strings.Join(params, ",") + `)`
	}
	rows, err := db.sql.QueryContext(ctx, userSelect+`
		WHERE u.status=$1 AND u.role <> ''
			AND EXISTS (SELECT 1 FROM watches w WHERE w.user_id=u.id AND w.status IN ($2,$3) AND w.`+watchFiltersUsable+`)
			AND (EXISTS (SELECT 1 FROM luxmed_reconnect r WHERE r.user_id=u.id)
				OR ((`+credentials+`)
					AND (`+hasAccountTermsRequirement("u.id")+`
						OR EXISTS (SELECT 1 FROM watches w WHERE w.user_id=u.id AND w.status IN ($2,$3) AND `+watchSignInError+`))))
		ORDER BY b.profile_key,u.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []domain.User
	for rows.Next() {
		user, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

func (db *DB) DueWatches(ctx context.Context, limit int) ([]domain.Watch, error) {
	now := time.Now()
	first, end := model.SearchDateBounds(now)
	due := db.dateTimeSQL("last_checked_at") + ` <= ` + db.dateTimeSQL("$2") + ` - check_interval_seconds / 86400.0`
	if db.postgres {
		due = `last_checked_at + check_interval_seconds * interval '1 second' <= $2`
	}
	query := watchSelect() + `
		WHERE status=$1 AND (last_checked_at IS NULL OR ` + due + `)
		AND user_id IN (SELECT id FROM users WHERE status=$3)
		AND ` + db.currentSearchWindow("$4", "$5") + `
		ORDER BY COALESCE(last_checked_at, created_at), id`
	rows, err := db.sql.QueryContext(ctx, query, domain.WatchStatusActive, now.UTC(), domain.UserStatusActive, first.UTC(), end.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWatches(rows, limit, false)
}

func (db *DB) dateTimeSQL(value string) string {
	if db.postgres {
		return value
	}
	// Legacy SQLite rows use Go's Time.String format, which julianday cannot read directly.
	offset := `instr(substr(` + value + `, 12), ' ') + 12`
	legacy := `substr(` + value + `, 1, ` + offset + ` - 2) || substr(` + value + `, ` + offset + `, 3) || ':' || substr(` + value + `, ` + offset + ` + 3, 2)`
	return `COALESCE(julianday(` + value + `), julianday(` + legacy + `))`
}

func (db *DB) Watch(ctx context.Context, id int64) (domain.Watch, error) {
	row := db.sql.QueryRowContext(ctx, watchSelect()+` WHERE id=$1`, id)
	watch, err := scanWatch(row)
	if errors.Is(err, errStoredFilters) {
		return watch, errors.Join(err, sql.ErrNoRows)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Watch{}, errors.Join(model.ErrWatchNotFound, err)
	}
	return watch, err
}

func (db *DB) SetWatchStatus(ctx context.Context, id int64, status domain.WatchStatus) error {
	_, err := db.sql.ExecContext(ctx, `UPDATE watches SET status=$1, updated_at=$2, config_version=config_version+1
		WHERE id=$3 AND ($1 <> 'active' OR `+watchFiltersUsable+`)`, status, time.Now().UTC(), id)
	return err
}

func (db *DB) SetUserWatchStatus(ctx context.Context, userID, id int64, status domain.WatchStatus) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := setUserWatchStatus(ctx, tx, userID, id, 0, status); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) ResumeWatchForMode(ctx context.Context, owner domain.User, id int64) error {
	return db.withCredentialRevision(ctx, owner, func(tx *sql.Tx) error {
		return setUserWatchStatus(ctx, tx, owner.ID, id, 0, domain.WatchStatusActive)
	})
}

// ChangeWatchStatus verifies the credentials used for the resume probe and
// serializes any status change with edits, automatic booking and deletion.
func (db *DB) ChangeWatchStatus(ctx context.Context, owner domain.User, id, version int64, status domain.WatchStatus) error {
	if version <= 0 {
		return sql.ErrNoRows
	}
	return db.withCredentialRevision(ctx, owner, func(tx *sql.Tx) error {
		return watchWriteError(setUserWatchStatus(ctx, tx, owner.ID, id, version, status))
	})
}

func setUserWatchStatus(ctx context.Context, tx *sql.Tx, userID, id, version int64, status domain.WatchStatus) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE watches SET status=$1, updated_at=$2, config_version=config_version+1 WHERE id=$3 AND user_id=$4 AND status <> $5 AND status <> $1 AND (config_version=$6 OR $6=0)
			AND ($1 <> 'active' OR `+watchFiltersUsable+`)
	`, status, time.Now().UTC(), id, userID, domain.WatchStatusDeleted, version)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		var exists int
		return tx.QueryRowContext(ctx, "SELECT 1 FROM watches WHERE id=$1 AND user_id=$2 AND status=$3 AND status <> $4 AND (config_version=$5 OR $5=0)",
			id, userID, status, domain.WatchStatusDeleted, version).Scan(&exists)
	}
	return invalidateWatchAvailability(ctx, tx, id)
}

func (db *DB) MarkWatchChecked(ctx context.Context, id int64, success bool, errText string) error {
	_, err := db.sql.ExecContext(ctx, markWatchChecked+watchCheckError+` WHERE id=$4`, time.Now().UTC(), success, errText, id)
	return err
}

const markWatchChecked = `
	UPDATE watches
	SET last_checked_at=$1, last_success_at=CASE WHEN $2 THEN $1 ELSE last_success_at END, updated_at=$1, last_error=
`
const watchCheckError = `CASE WHEN $2 THEN '' ELSE $3 END`

func (db *DB) MarkWatchCheckedIfUnchanged(ctx context.Context, watch domain.Watch, success bool, errText string) error {
	return db.markWatchCheckedIfUnchanged(ctx, db.sql, watch, success, errText)
}

func (db *DB) MarkWatchCheckedForMode(ctx context.Context, owner domain.User, watch domain.Watch, success bool, errText string) error {
	return db.withCredentialRevision(ctx, owner, func(tx *sql.Tx) error {
		return db.markWatchCheckedIfUnchanged(ctx, tx, watch, success, errText)
	})
}

func (db *DB) markWatchCheckedIfUnchanged(ctx context.Context, exec sqlExecutor, watch domain.Watch, success bool, errText string) error {
	// Protected verification clears a sign-in error before writing the search result.
	// While the error is still present it keeps the account queued for verification.
	update := markWatchChecked + ` CASE WHEN ` + watchSignInError + ` AND $3 NOT IN ` + signInErrorsSQL +
		` THEN last_error ELSE ` + watchCheckError + ` END WHERE id=$4 AND status=$5`
	return requireOneRow(exec.ExecContext(ctx, update+` AND config_version=$6`, time.Now().UTC(), success,
		errText, watch.ID, domain.WatchStatusActive, watch.ConfigVersion))
}

func (db *DB) UpsertAppointmentHistory(ctx context.Context, watchID int64, app domain.Appointment) (domain.AppointmentHistory, bool, error) {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return domain.AppointmentHistory{}, false, err
	}
	defer tx.Rollback()
	h, fresh, err := db.upsertAppointmentHistory(ctx, tx, watchID, app)
	if err != nil {
		return h, fresh, err
	}
	return h, fresh, tx.Commit()
}

func (db *DB) upsertAppointmentHistory(ctx context.Context, reader sqlRowReader, watchID int64, app domain.Appointment) (domain.AppointmentHistory, bool, error) {
	if app.LegacyFingerprint != "" {
		var legacyAddress string
		err := reader.QueryRowContext(ctx, `
			SELECT address FROM appointment_history WHERE watch_id=$1 AND fingerprint=$2
		`, watchID, app.LegacyFingerprint).Scan(&legacyAddress)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return domain.AppointmentHistory{}, false, err
		}
		// Keep the original row and its delivery history for this address only.
		if err == nil && domain.NormalizeAppointmentAddress(legacyAddress) == domain.NormalizeAppointmentAddress(app.Address) {
			app.Fingerprint = app.LegacyFingerprint
		}
	}
	now := time.Now().UTC()
	idColumn, idValue := "", ""
	if !db.postgres {
		idColumn, idValue = "id,", "(SELECT high_id + 1 FROM appointment_history_sequence WHERE singleton=1),"
	}
	row := reader.QueryRowContext(ctx, `
		INSERT INTO appointment_history (`+idColumn+`
			watch_id, external_id, fingerprint, date_time, service_id, service_name, doctor_id, doctor_name,
			facility_id, facility_name, address, city_id, city_name, booking_url, first_seen_at, last_seen_at, seen_count, status, raw_payload
		) VALUES (`+idValue+`$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $15, 1, $16, $17)
		ON CONFLICT(watch_id, fingerprint) DO UPDATE SET
			last_seen_at=excluded.last_seen_at,
			seen_count=appointment_history.seen_count+1,
			status=CASE WHEN appointment_history.status=$18 THEN appointment_history.status
				WHEN appointment_history.last_notified_at IS NOT NULL THEN $19 ELSE $20 END
		RETURNING `+historyColumns,
		watchID, app.ExternalID, app.Fingerprint, app.DateTime, app.ServiceID, app.ServiceName, app.DoctorID, app.DoctorName,
		app.FacilityID, app.FacilityName, app.Address, app.CityID, app.CityName, app.BookingURL, now, domain.HistoryStatusNew,
		app.RawPayload, domain.HistoryStatusHidden, domain.HistoryStatusNotified, domain.HistoryStatusSeenAgain)
	history, err := scanHistory(row)
	return history, history.SeenCount == 1, err
}

func (db *DB) MarkMissingAppointments(ctx context.Context, watchID int64, seenSince, notifiedBefore time.Time) error {
	return db.markMissingAppointments(ctx, db.sql, watchID, seenSince, notifiedBefore, nil, nil)
}

func (db *DB) markMissingAppointments(ctx context.Context, exec sqlExecutor, watchID int64, seenSince, notifiedBefore time.Time, from, end *time.Time) error {
	query := `
		UPDATE appointment_history SET status=$1,
			last_notified_at=CASE WHEN ` + db.dateTimeSQL("last_notified_at") + ` <= ` + db.dateTimeSQL("$2") + ` THEN NULL ELSE last_notified_at END
		WHERE watch_id=$3 AND ` + db.dateTimeSQL("last_seen_at") + ` < ` + db.dateTimeSQL("$4") + ` AND status <> $5
	`
	args := []any{domain.HistoryStatusExpired, notifiedBefore.UTC(), watchID, seenSince.UTC(), domain.HistoryStatusHidden}
	if from != nil {
		when := db.dateTimeSQL("date_time")
		query += " AND " + when + " >= " + db.dateTimeSQL("$6") + " AND " + when + " < " + db.dateTimeSQL("$7")
		args = append(args, from.UTC(), end.UTC())
	}
	_, err := exec.ExecContext(ctx, query, args...)
	return err
}

func (db *DB) AppointmentHistoryByID(ctx context.Context, id int64) (domain.AppointmentHistory, error) {
	row := db.sql.QueryRowContext(ctx, historySelect()+` WHERE id=$1`, id)
	return scanHistory(row)
}

func (db *DB) RecentHistory(ctx context.Context, userID int64, limit, offset int) ([]domain.AppointmentHistory, error) {
	return db.WatchHistory(ctx, userID, 0, limit, offset)
}

// Match the original slot ID for legacy fingerprints and the current
// fingerprint for overlapping watches. Every booking outcome blocks the slot.
func (db *DB) availableHistoryFilter() string {
	return `watch_id IN (SELECT id FROM watches WHERE user_id=$1 AND status='active')
		AND status NOT IN ('expired','hidden') AND ` + db.dateTimeSQL("date_time") + " > " + db.dateTimeSQL("$2") + `
		AND NOT EXISTS (SELECT 1 FROM bookings b WHERE b.user_id=$1
			AND (b.slot_id=appointment_history.id OR b.fingerprint=appointment_history.fingerprint))`
}

func (db *DB) AvailableHistoryCount(ctx context.Context, userID int64, asOf time.Time) (int, error) {
	var count int
	err := db.sql.QueryRowContext(ctx, "SELECT count(DISTINCT fingerprint) FROM appointment_history WHERE "+db.availableHistoryFilter(), userID, asOf.UTC()).Scan(&count)
	return count, err
}

type AvailableSlot = model.AvailableSlot

// AvailableHistoryIndex reads only IDs and times so counts cover every day before pagination.
func (db *DB) AvailableHistoryIndex(ctx context.Context, userID int64, asOf time.Time) ([]AvailableSlot, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT id, date_time FROM appointment_history WHERE id IN (
		SELECT min(id) FROM appointment_history WHERE `+db.availableHistoryFilter()+` GROUP BY fingerprint
	) ORDER BY `+db.dateTimeSQL("date_time")+`, id`, userID, asOf.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var slots []AvailableSlot
	for rows.Next() {
		var slot AvailableSlot
		if err := rows.Scan(&slot.ID, &slot.DateTime); err != nil {
			return nil, err
		}
		slots = append(slots, slot)
	}
	return slots, rows.Err()
}

// HistoryByIDs loads current slot data in the requested order, omitting hidden, booked or removed slots.
func (db *DB) HistoryByIDs(ctx context.Context, userID int64, asOf time.Time, ids []int64) ([]domain.AppointmentHistory, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := []any{userID, asOf.UTC()}
	params := make([]string, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
		params = append(params, "$"+strconv.Itoa(len(args)))
	}
	rows, err := db.sql.QueryContext(ctx, historySelect()+`
		WHERE `+db.availableHistoryFilter()+` AND id IN (`+strings.Join(params, ",")+`)
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := make(map[int64]domain.AppointmentHistory, len(ids))
	for rows.Next() {
		item, err := scanHistory(rows)
		if err != nil {
			return nil, err
		}
		byID[item.ID] = item
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	items := make([]domain.AppointmentHistory, 0, len(byID))
	for _, id := range ids {
		if item, ok := byID[id]; ok {
			items = append(items, item)
		}
	}
	return items, nil
}

func (db *DB) WatchHistory(ctx context.Context, userID, watchID int64, limit, offset int) ([]domain.AppointmentHistory, error) {
	return db.queryHistory(ctx, historySelect()+`
		WHERE watch_id IN (SELECT id FROM watches WHERE user_id=$1 AND (id=$2 OR $2=0)) AND status <> $3
		ORDER BY `+db.dateTimeSQL("date_time")+` DESC, id DESC LIMIT $4 OFFSET $5
	`, userID, watchID, domain.HistoryStatusHidden, limit, offset)
}

type NotificationOptionsCursor = model.NotificationOptionsCursor

// A message ID is local to one Telegram chat. Recheck the current identity
// and original destination, including when a delayed callback hides a slot.
func (db *DB) telegramOptionFilter(owner model.User, watchID, messageID int64, now time.Time) (string, []any) {
	filter := db.availableHistoryFilter() + ` AND watch_id=$3
   AND EXISTS (
    SELECT 1 FROM notification_history n
    JOIN watches w ON w.id=n.watch_id AND w.config_version=n.config_version AND w.status='active'
    JOIN users u ON u.id=w.user_id AND u.credential_revision=n.credential_revision
    JOIN destinations d ON d.id=n.destination_id AND d.user_id=u.id AND d.revision=n.destination_revision
    JOIN user_identities i ON i.user_id=d.user_id AND i.issuer=d.channel AND i.subject=d.address
    WHERE u.id=$1 AND u.status='active' AND u.role<>'' AND d.channel='telegram'
     AND d.instance='default' AND d.enabled AND i.revoked_at IS NULL
     AND n.watch_id=$3 AND n.appointment_fingerprint=appointment_history.fingerprint
     AND n.appointment_history_id=appointment_history.id AND n.message_id=$4 AND n.status='sent'
     AND d.address=$5 AND i.subject=$6 AND u.credential_revision=$7
   )`
	return filter, []any{owner.ID, now.UTC(), watchID, messageID, strconv.FormatInt(owner.TelegramChatID, 10),
		strconv.FormatInt(owner.TelegramUserID, 10), owner.CredentialRevision}
}

func (db *DB) HideNotificationOption(ctx context.Context, owner model.User, watchID, messageID, slotID int64, now time.Time) error {
	filter, args := db.telegramOptionFilter(owner, watchID, messageID, now)
	return requireOneRow(db.sql.ExecContext(ctx, "UPDATE appointment_history SET status='hidden' WHERE "+filter+" AND id=$8", append(args, slotID)...))
}

func (db *DB) AvailableNotificationOptions(
	ctx context.Context, owner model.User, watchID, messageID int64, now time.Time, limit int, cursor NotificationOptionsCursor,
) ([]domain.AppointmentHistory, error) {
	date := db.dateTimeSQL("date_time")
	filter, args := db.telegramOptionFilter(owner, watchID, messageID, now)
	query := historySelect() + " WHERE " + filter
	args = append(args, limit)
	order := " ASC"
	if cursor.ID > 0 {
		comparison := ">"
		if cursor.Before {
			comparison, order = "<", " DESC"
		}
		if cursor.Inclusive {
			comparison += "="
		}
		query += " AND (" + date + ", id) " + comparison + " (" + db.dateTimeSQL("$9") + ", $10)"
		args = append(args, cursor.DateTime.UTC(), cursor.ID)
	}
	query += " ORDER BY " + date + order + ", id" + order + " LIMIT $8"
	return db.queryHistory(ctx, query, args...)
}

func (db *DB) queryHistory(ctx context.Context, query string, args ...any) ([]domain.AppointmentHistory, error) {
	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []domain.AppointmentHistory
	for rows.Next() {
		item, err := scanHistory(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (db *DB) HideAppointmentHistory(ctx context.Context, userID, historyID int64) error {
	res, err := db.sql.ExecContext(ctx, `
		UPDATE appointment_history SET status=$1
		WHERE id=$2 AND watch_id IN (SELECT id FROM watches WHERE user_id=$3)
	`, domain.HistoryStatusHidden, historyID, userID)
	return requireOneRow(res, err)
}

func (db *DB) CountHistoryForWatch(ctx context.Context, watchID int64) (int, error) {
	var count int
	err := db.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM appointment_history WHERE watch_id=$1`, watchID).Scan(&count)
	return count, err
}

func (db *DB) MarkNotified(ctx context.Context, watchID int64, historyID int64, fingerprint string, messageID int, status domain.NotificationStatus, errText string) error {
	return db.MarkNotifications(ctx, []domain.AppointmentHistory{{
		ID: historyID, WatchID: watchID, Appointment: domain.Appointment{Fingerprint: fingerprint},
	}}, messageID, status, errText)
}

func (db *DB) MarkNotifications(ctx context.Context, histories []domain.AppointmentHistory, messageID int, status domain.NotificationStatus, errText string) error {
	now := time.Now().UTC()
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, h := range histories {
		if err := requireOneRow(tx.ExecContext(ctx, `
   INSERT INTO notification_history (watch_id, appointment_history_id, appointment_fingerprint, sent_at, message_id, status, error,
    destination_id,destination_revision,config_version,credential_revision)
   SELECT w.id,$2,$3,$4,$5,$6,$7,d.id,d.revision,w.config_version,u.credential_revision
   FROM watches w JOIN users u ON u.id=w.user_id
   JOIN appointment_history h ON h.watch_id=w.id AND h.id=$2 AND h.fingerprint=$3
   LEFT JOIN user_identities i ON i.user_id=u.id AND i.issuer='telegram' AND i.revoked_at IS NULL
   LEFT JOIN destinations d ON d.user_id=u.id AND d.channel='telegram' AND d.instance='default' AND d.address=i.subject AND d.enabled
   WHERE w.id=$1
		`, h.WatchID, h.ID, h.Fingerprint, now, messageID, status, errText)); err != nil {
			return err
		}
		if status == domain.NotificationStatusSent {
			if _, err := tx.ExecContext(ctx, `UPDATE appointment_history SET last_notified_at=$1,
				status=CASE WHEN status=$2 THEN status ELSE $3 END WHERE id=$4`,
				now, domain.HistoryStatusHidden, domain.HistoryStatusNotified, h.ID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (db *DB) LastNotificationAt(ctx context.Context, watchID int64, fingerprint string) (*time.Time, error) {
	var sentAt time.Time
	err := db.sql.QueryRowContext(ctx, `
		SELECT sent_at FROM notification_history WHERE watch_id=$1 AND appointment_fingerprint=$2 AND status=$3
		ORDER BY `+db.dateTimeSQL("sent_at")+` DESC LIMIT 1
	`, watchID, fingerprint, domain.NotificationStatusSent).Scan(&sentAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sentAt, nil
}

func (db *DB) PurgeHistory(ctx context.Context, before time.Time) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cutoff := db.dateTimeSQL("$1")
	if _, err := tx.ExecContext(ctx, `DELETE FROM appointment_history
		WHERE `+db.dateTimeSQL("date_time")+` < `+cutoff+` AND `+db.dateTimeSQL("last_seen_at")+` < `+cutoff+`
		AND NOT EXISTS (SELECT 1 FROM notification_history n WHERE n.watch_id=appointment_history.watch_id
			AND n.appointment_fingerprint=appointment_history.fingerprint AND `+db.dateTimeSQL("n.sent_at")+` >= `+cutoff+`)
	`, before.UTC()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM notification_history WHERE `+db.dateTimeSQL("sent_at")+` < `+cutoff, before.UTC()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM doctor_profiles WHERE `+db.dateTimeSQL("expires_at")+` < `+cutoff, time.Now().UTC()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM invite_codes WHERE `+db.dateTimeSQL("expires_at")+` < `+cutoff, before.UTC()); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) UpsertCities(ctx context.Context, cities []domain.City) error {
	return db.storeCities(ctx, cities, false)
}

// ReplaceCityCatalog hides withdrawn cities from pickers but keeps their IDs for saved searches.
func (db *DB) ReplaceCityCatalog(ctx context.Context, cities []domain.City) error {
	if len(cities) == 0 {
		return errors.New("empty city catalog")
	}
	for _, city := range cities {
		if city.ID <= 0 || strings.TrimSpace(city.Name) == "" {
			return errors.New("invalid city catalog")
		}
	}
	return db.storeCities(ctx, cities, true)
}

func (db *DB) storeCities(ctx context.Context, cities []domain.City, replace bool) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if replace {
		if db.postgres {
			if _, err = tx.ExecContext(ctx, "LOCK TABLE luxmed_cities IN SHARE ROW EXCLUSIVE MODE"); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, "UPDATE luxmed_cities SET listed=FALSE WHERE listed"); err != nil {
			return err
		}
	}
	now := time.Now().UTC()
	for _, city := range cities {
		if city.ID == 0 || city.Name == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO luxmed_cities (id, name, updated_at) VALUES ($1, $2, $3)
			ON CONFLICT(id) DO UPDATE SET name=excluded.name, updated_at=excluded.updated_at, listed=TRUE
		`, city.ID, city.Name, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) Cities(ctx context.Context, limit int) ([]domain.City, error) {
	return db.CitiesPage(ctx, limit, 0)
}

func (db *DB) CitiesPage(ctx context.Context, limit int, offset int) ([]domain.City, error) {
	query := `SELECT id, name FROM luxmed_cities WHERE listed ORDER BY name`
	args := []any{}
	if limit > 0 {
		query += ` LIMIT $1 OFFSET $2`
		args = append(args, limit, offset)
	}
	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cities []domain.City
	for rows.Next() {
		var city domain.City
		if err := rows.Scan(&city.ID, &city.Name); err != nil {
			return nil, err
		}
		cities = append(cities, city)
	}
	return cities, rows.Err()
}

func (db *DB) SearchCities(ctx context.Context, query string, limit int) ([]domain.City, error) {
	query = normalizeCitySearch(query)
	rows, err := db.sql.QueryContext(ctx, `SELECT id, name FROM luxmed_cities WHERE listed ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cities []domain.City
	for rows.Next() {
		var city domain.City
		if err := rows.Scan(&city.ID, &city.Name); err != nil {
			return nil, err
		}
		if query == "" || strings.Contains(normalizeCitySearch(city.Name), query) {
			cities = append(cities, city)
		}
		if limit > 0 && len(cities) >= limit {
			break
		}
	}
	return cities, rows.Err()
}

func normalizeCitySearch(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	replacer := strings.NewReplacer(
		"ą", "a",
		"ć", "c",
		"ę", "e",
		"ł", "l",
		"ń", "n",
		"ó", "o",
		"ś", "s",
		"ż", "z",
		"ź", "z",
	)
	return replacer.Replace(value)
}

func (db *DB) City(ctx context.Context, id int) (domain.City, error) {
	var city domain.City
	err := db.sql.QueryRowContext(ctx, `SELECT id, name FROM luxmed_cities WHERE id=$1`, id).Scan(&city.ID, &city.Name)
	return city, err
}

func (db *DB) UpsertProcedures(ctx context.Context, city domain.City, procedures []domain.Procedure) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	for _, proc := range procedures {
		if proc.ID == 0 || proc.Name == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO luxmed_procedures (id, city_id, city_name, name, is_recent, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT(id, city_id) DO UPDATE SET
				city_name=excluded.city_name,
				name=excluded.name,
				is_recent=luxmed_procedures.is_recent OR excluded.is_recent,
				updated_at=excluded.updated_at
		`, proc.ID, city.ID, city.Name, proc.Name, proc.IsRecent, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) RecentProcedures(ctx context.Context, cityID int, limit int) ([]domain.Procedure, error) {
	rows, err := db.sql.QueryContext(ctx, `
		SELECT id, city_id, city_name, name, is_recent, updated_at
		FROM luxmed_procedures
		WHERE city_id=$1 AND is_recent=TRUE
		ORDER BY updated_at DESC, name
		LIMIT $2
	`, cityID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanProcedures(rows)
}

func (db *DB) SearchProcedures(ctx context.Context, cityID int, query string, limit int) ([]domain.Procedure, error) {
	return db.SearchProceduresPage(ctx, cityID, query, limit, 0)
}

func (db *DB) SearchProceduresPage(ctx context.Context, cityID int, query string, limit int, offset int) ([]domain.Procedure, error) {
	query = strings.TrimSpace(strings.ToLower(query))
	sqlQuery := `
		SELECT id, city_id, city_name, name, is_recent, updated_at
		FROM luxmed_procedures
		WHERE city_id=$1 AND ($2='' OR lower(name) LIKE '%' || $2 || '%')`
	args := []any{cityID, query}

	sqlQuery += ` ORDER BY name`

	if limit > 0 {
		sqlQuery += ` LIMIT $3 OFFSET $4`
		args = append(args, limit, offset)
	}

	rows, err := db.sql.QueryContext(ctx, sqlQuery, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanProcedures(rows)
}

func (db *DB) ProcedureLetters(ctx context.Context, cityID int) ([]string, error) {
	rows, err := db.sql.QueryContext(ctx, `
		SELECT DISTINCT substr(name, 1, 1)
		FROM luxmed_procedures
		WHERE city_id=$1 AND name <> ''
		ORDER BY substr(name, 1, 1)
	`, cityID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var letters []string
	for rows.Next() {
		var letter string
		if err := rows.Scan(&letter); err != nil {
			return nil, err
		}
		if strings.TrimSpace(letter) != "" {
			letters = append(letters, letter)
		}
	}

	return letters, rows.Err()
}

func (db *DB) ProceduresByLetter(ctx context.Context, cityID int, letter string, limit int, offset int) ([]domain.Procedure, error) {
	letter = strings.TrimSpace(letter)
	if letter == "" {
		return nil, nil
	}

	sqlQuery := `
		SELECT id, city_id, city_name, name, is_recent, updated_at
		FROM luxmed_procedures
		WHERE city_id=$1 AND substr(name, 1, 1)=$2
		ORDER BY name`
	args := []any{cityID, letter}

	if limit > 0 {
		sqlQuery += ` LIMIT $3 OFFSET $4`
		args = append(args, limit, offset)
	}

	rows, err := db.sql.QueryContext(ctx, sqlQuery, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanProcedures(rows)
}

func (db *DB) Procedure(ctx context.Context, cityID int, procedureID int) (domain.Procedure, error) {
	row := db.sql.QueryRowContext(ctx, `
		SELECT id, city_id, city_name, name, is_recent, updated_at
		FROM luxmed_procedures
		WHERE city_id=$1 AND id=$2
	`, cityID, procedureID)
	var proc domain.Procedure
	err := row.Scan(&proc.ID, &proc.CityID, &proc.CityName, &proc.Name, &proc.IsRecent, &proc.UpdatedAt)
	return proc, err
}

// SavedWatchServiceName resolves a service using only this user's non-deleted searches.
func (db *DB) SavedWatchServiceName(ctx context.Context, userID int64, cityID, serviceID int) (string, error) {
	var name string
	err := db.sql.QueryRowContext(ctx, `
		SELECT TRIM(service_name)
		FROM watches
		WHERE user_id=$1 AND city_id=$2 AND service_id=$3 AND status<>$4 AND TRIM(service_name)<>''
		ORDER BY created_at DESC, id DESC LIMIT 1
	`, userID, cityID, serviceID, domain.WatchStatusDeleted).Scan(&name)
	return name, err
}

func (db *DB) UpsertFacilities(ctx context.Context, city domain.City, procedureID int, facilities []domain.Facility) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	for _, facility := range facilities {
		if facility.ID == 0 || facility.Name == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO luxmed_facilities (id, city_id, city_name, procedure_id, name, address, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT(id, city_id, procedure_id) DO UPDATE SET
				city_name=excluded.city_name,
				name=excluded.name,
				address=excluded.address,
				updated_at=excluded.updated_at
		`, facility.ID, city.ID, city.Name, procedureID, facility.Name, facility.Address, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) Facilities(ctx context.Context, cityID int, procedureID int, limit int) ([]domain.Facility, error) {
	query := `
		SELECT id, name, address
		FROM luxmed_facilities
		WHERE city_id=$1 AND procedure_id=$2
		ORDER BY name`
	args := []any{cityID, procedureID}
	if limit > 0 {
		query += ` LIMIT $3`
		args = append(args, limit)
	}
	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var facilities []domain.Facility
	for rows.Next() {
		var facility domain.Facility
		if err := rows.Scan(&facility.ID, &facility.Name, &facility.Address); err != nil {
			return nil, err
		}
		facilities = append(facilities, facility)
	}
	return facilities, rows.Err()
}

func (db *DB) FacilitiesPage(ctx context.Context, cityID int, procedureID int, limit int, offset int) ([]domain.Facility, error) {
	query := `
		SELECT id, name, address
		FROM luxmed_facilities
		WHERE city_id=$1 AND procedure_id=$2
		ORDER BY name`
	args := []any{cityID, procedureID}

	if limit > 0 {
		query += ` LIMIT $3 OFFSET $4`
		args = append(args, limit, offset)
	}

	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var facilities []domain.Facility
	for rows.Next() {
		var facility domain.Facility
		if err := rows.Scan(&facility.ID, &facility.Name, &facility.Address); err != nil {
			return nil, err
		}
		facilities = append(facilities, facility)
	}

	return facilities, rows.Err()
}

func (db *DB) FavoriteFacilities(ctx context.Context, userID int64, cityID int, procedureID int, limit int) ([]domain.Facility, error) {
	query := `
		SELECT f.id, f.name, f.address
		FROM favorite_facilities fav
		JOIN luxmed_facilities f ON f.id=fav.facility_id AND f.city_id=fav.city_id AND f.procedure_id=fav.procedure_id
		WHERE fav.user_id=$1 AND fav.city_id=$2 AND fav.procedure_id=$3
		ORDER BY fav.last_used_at DESC`
	args := []any{userID, cityID, procedureID}
	if limit > 0 {
		query += ` LIMIT $4`
		args = append(args, limit)
	}
	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var facilities []domain.Facility
	for rows.Next() {
		var facility domain.Facility
		if err := rows.Scan(&facility.ID, &facility.Name, &facility.Address); err != nil {
			return nil, err
		}
		facilities = append(facilities, facility)
	}
	return facilities, rows.Err()
}

func (db *DB) FavoriteFacilitiesPage(ctx context.Context, userID int64, cityID int, procedureID int, limit int, offset int) ([]domain.Facility, error) {
	query := `
		SELECT f.id, f.name, f.address
		FROM favorite_facilities fav
		JOIN luxmed_facilities f ON f.id=fav.facility_id AND f.city_id=fav.city_id AND f.procedure_id=fav.procedure_id
		WHERE fav.user_id=$1 AND fav.city_id=$2 AND fav.procedure_id=$3
		ORDER BY fav.last_used_at DESC`
	args := []any{userID, cityID, procedureID}

	if limit > 0 {
		query += ` LIMIT $4 OFFSET $5`
		args = append(args, limit, offset)
	}

	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var facilities []domain.Facility
	for rows.Next() {
		var facility domain.Facility
		if err := rows.Scan(&facility.ID, &facility.Name, &facility.Address); err != nil {
			return nil, err
		}
		facilities = append(facilities, facility)
	}

	return facilities, rows.Err()
}

func (db *DB) SaveFavoriteFacility(ctx context.Context, userID int64, cityID int, procedureID int, facility domain.Facility) error {
	_, err := db.sql.ExecContext(ctx, `
		INSERT INTO favorite_facilities (user_id, city_id, procedure_id, facility_id, facility_name, last_used_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT(user_id, city_id, procedure_id, facility_id) DO UPDATE SET
			facility_name=excluded.facility_name,
			last_used_at=excluded.last_used_at
	`, userID, cityID, procedureID, facility.ID, facility.Name, time.Now().UTC())
	return err
}

func scanProcedures(rows *sql.Rows) ([]domain.Procedure, error) {
	var procedures []domain.Procedure
	for rows.Next() {
		var proc domain.Procedure
		if err := rows.Scan(&proc.ID, &proc.CityID, &proc.CityName, &proc.Name, &proc.IsRecent, &proc.UpdatedAt); err != nil {
			return nil, err
		}
		procedures = append(procedures, proc)
	}
	return procedures, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scanUser(row scanner) (domain.User, error) {
	var u domain.User
	err := row.Scan(&u.ID, &u.TelegramUserID, &u.TelegramChatID, &u.Username, &u.DisplayName, &u.Locale, &u.PreferredCityID, &u.PreferredCityName, &u.Status, &u.Role, &u.CreatedAt, &u.UpdatedAt, &u.LastSeenAt, &u.CredentialRevision, &u.CredentialSaveRevision, &u.Ratings.Enabled, &u.Ratings.ZnanyLekarz, &u.ProfileKey)
	return u, err
}

func watchSelect() string {
	return `SELECT id, user_id, name, status, city_id, city_name, service_id, service_name, doctor_id, doctor_name, doctor_mode,
		facility_mode, facility_ids, facility_names, date_from, date_to, next_days, time_windows,
		check_interval_seconds, last_checked_at, last_success_at, last_error, created_at, updated_at, auto_book, config_version, doctor_rules FROM watches`
}

var errStoredFilters = model.ErrWatchFilters

// watchFiltersUsable excludes searches quarantined by quarantineUnreadableWatches.
const watchFiltersUsable = `last_error <> '` + model.WatchErrorInvalidFilters + `'`

// scanWatches skips rows with unreadable filters. An owner listing instead
// receives a display-only placeholder so the search can be found and deleted.
func scanWatches(rows *sql.Rows, limit int, owned bool) ([]domain.Watch, error) {
	var watches []domain.Watch
	// Apply the limit after skipping corrupt rows so a broken watch cannot starve the queue.
	for (limit <= 0 || len(watches) < limit) && rows.Next() {
		watch, err := scanWatch(rows)
		if errors.Is(err, errStoredFilters) {
			if owned {
				watches = append(watches, watch)
			} else {
				slog.Warn("Skipping watch with unreadable filters", "watch_id", watch.ID)
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		watches = append(watches, watch)
	}
	return watches, rows.Err()
}

// scanWatch returns errStoredFilters with a placeholder that carries only
// identity and display fields: paused, disarmed and without any search filter.
func scanWatch(row scanner) (domain.Watch, error) {
	var watch domain.Watch
	var facilityIDs, facilityNames, timeWindows, doctorRules string
	err := row.Scan(&watch.ID, &watch.UserID, &watch.Name, &watch.Status, &watch.CityID, &watch.CityName, &watch.ServiceID, &watch.ServiceName,
		&watch.DoctorID, &watch.DoctorName, &watch.DoctorMode, &watch.FacilityMode, &facilityIDs, &facilityNames, &watch.DateFrom, &watch.DateTo, &watch.NextDays,
		&timeWindows, &watch.CheckIntervalSeconds, &watch.LastCheckedAt, &watch.LastSuccessAt, &watch.LastError, &watch.CreatedAt, &watch.UpdatedAt, &watch.AutoBook, &watch.ConfigVersion, &doctorRules)
	if err != nil {
		return domain.Watch{}, err
	}
	// A partial decode could broaden a search with automatic booking enabled.
	if decodeWatchFilters(&watch, facilityIDs, facilityNames, timeWindows, doctorRules) != nil {
		status := domain.WatchStatusPaused
		if watch.Status == domain.WatchStatusDeleted {
			status = watch.Status
		}
		return domain.Watch{
			ID: watch.ID, UserID: watch.UserID, Name: watch.Name, Status: status,
			CityName: watch.CityName, ServiceName: watch.ServiceName, DoctorName: watch.DoctorName,
			LastError: model.WatchErrorInvalidFilters, CreatedAt: watch.CreatedAt, UpdatedAt: watch.UpdatedAt,
			ConfigVersion: watch.ConfigVersion,
		}, errStoredFilters
	}
	return watch, nil
}

func decodeWatchFilters(watch *domain.Watch, facilityIDs, facilityNames, timeWindows, doctorRules string) error {
	var rules *model.DoctorRules
	decoder := json.NewDecoder(strings.NewReader(doctorRules))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&rules) != nil || decoder.Decode(new(any)) != io.EOF || rules == nil || !rules.Valid(watch.DoctorID) {
		return errStoredFilters
	}
	watch.DoctorRules = *rules
	return errors.Join(json.Unmarshal([]byte(facilityIDs), &watch.FacilityIDs),
		json.Unmarshal([]byte(facilityNames), &watch.FacilityNames),
		json.Unmarshal([]byte(timeWindows), &watch.TimeWindows))
}

// quarantineUnreadableWatches runs once while the owning instance opens the
// database, never in a read path. It pauses and disarms searches whose filters
// cannot be decoded, keeps the stored text unchanged so nothing is broadened,
// and invalidates their results. Only the owner's delete or an edit that
// rewrites the filters clears the marker.
func quarantineUnreadableWatches(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, facility_ids, facility_names, time_windows, doctor_rules, doctor_id FROM watches
		WHERE status <> $1 AND (status <> $2 OR auto_book OR last_error <> $3)`,
		domain.WatchStatusDeleted, domain.WatchStatusPaused, model.WatchErrorInvalidFilters)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		var facilityIDs, facilityNames, timeWindows, doctorRules string
		var watch domain.Watch
		if err := rows.Scan(&id, &facilityIDs, &facilityNames, &timeWindows, &doctorRules, &watch.DoctorID); err != nil {
			rows.Close()
			return err
		}
		if decodeWatchFilters(&watch, facilityIDs, facilityNames, timeWindows, doctorRules) != nil {
			ids = append(ids, id)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE watches SET status=$1, auto_book=FALSE, last_error=$2,
			last_checked_at=NULL, updated_at=$3, config_version=config_version+1 WHERE id=$4`,
			domain.WatchStatusPaused, model.WatchErrorInvalidFilters, now, id); err != nil {
			return err
		}
		if err := invalidateWatchAvailability(ctx, tx, id); err != nil {
			return err
		}
	}
	if len(ids) > 0 {
		slog.Warn("Paused searches with unreadable filters", "count", len(ids))
	}
	return nil
}

const historyColumns = `id, watch_id, external_id, fingerprint, date_time, service_id, service_name, doctor_id, doctor_name,
		facility_id, facility_name, address, city_id, city_name, booking_url, first_seen_at, last_seen_at, last_notified_at, seen_count, status, raw_payload`

func historySelect() string {
	return `SELECT ` + historyColumns + ` FROM appointment_history`
}

func scanHistory(row scanner) (domain.AppointmentHistory, error) {
	var h domain.AppointmentHistory
	err := row.Scan(&h.ID, &h.WatchID, &h.ExternalID, &h.Fingerprint, &h.DateTime, &h.ServiceID, &h.ServiceName, &h.DoctorID, &h.DoctorName,
		&h.FacilityID, &h.FacilityName, &h.Address, &h.CityID, &h.CityName, &h.BookingURL, &h.FirstSeenAt, &h.LastSeenAt, &h.LastNotifiedAt, &h.SeenCount, &h.Status, &h.RawPayload)
	return h, err
}
