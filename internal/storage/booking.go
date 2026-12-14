package storage

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
)

const bookingColumns = "id, user_id, watch_id, date_time, service, doctor, place, automatic, status, reminders"

func scanBooking(row scanner) (domain.Booking, error) {
	var b domain.Booking
	err := row.Scan(&b.ID, &b.UserID, &b.WatchID, &b.DateTime, &b.Service, &b.Doctor, &b.Place, &b.Automatic, &b.Status, &b.Reminders)
	return b, err
}

func (db *DB) BookingBySlot(ctx context.Context, userID, slotID int64) (domain.Booking, error) {
	return scanBooking(db.sql.QueryRowContext(ctx, "SELECT "+bookingColumns+" FROM bookings WHERE user_id=$1 AND slot_id=$2", userID, slotID))
}

func (db *DB) BookingByFingerprint(ctx context.Context, userID int64, fingerprint string) (domain.Booking, error) {
	return scanBooking(db.sql.QueryRowContext(ctx, "SELECT "+bookingColumns+" FROM bookings WHERE user_id=$1 AND fingerprint=$2", userID, fingerprint))
}

// A user may hide a slot while the portal is being queried. Check the
// authoritative row after locking the watch and before persisting the intent.
func (db *DB) lockBookingSlot(ctx context.Context, tx *sql.Tx, watchID int64, slot *domain.AppointmentHistory) error {
	query := `SELECT fingerprint,date_time,service_name,doctor_name,address,facility_name
		FROM appointment_history WHERE id=$1 AND watch_id=$2 AND status NOT IN ('hidden','expired')`
	if db.postgres {
		query += " FOR UPDATE"
	}
	var saved string
	if err := tx.QueryRowContext(ctx, query, slot.ID, watchID).Scan(&saved, &slot.DateTime, &slot.ServiceName, &slot.DoctorName, &slot.Address, &slot.FacilityName); err != nil {
		return err
	}
	if slot.Fingerprint == "" || saved == "" || (saved != slot.Fingerprint && saved != slot.LegacyFingerprint) || !slot.DateTime.After(time.Now()) {
		return sql.ErrNoRows
	}
	return nil
}

// ClaimBooking commits the intent before the external request. A restarted or concurrent
// worker can see that a confirmation may already have been sent.
func (db *DB) ClaimBooking(ctx context.Context, user domain.User, watch domain.Watch, slot domain.AppointmentHistory, automatic bool) (domain.Booking, error) {
	var booking domain.Booking
	err := db.withCredentialRevision(ctx, user, func(tx *sql.Tx) error {
		// Serialize mutations with search edits, including on PostgreSQL.
		query := `SELECT config_version FROM watches WHERE id=$1 AND user_id=$2 AND status='active'
			AND (NOT $3 OR auto_book)`
		if db.postgres {
			query += " FOR UPDATE"
		}
		var revision int64
		if err := tx.QueryRowContext(ctx, query, watch.ID, user.ID, automatic).Scan(&revision); err != nil {
			return err
		}
		if revision != watch.ConfigVersion {
			return sql.ErrNoRows
		}
		if err := db.lockBookingSlot(ctx, tx, watch.ID, &slot); err != nil {
			return err
		}
		place := cmp.Or(slot.Address, slot.FacilityName)
		key := rand.Text()
		var err error
		booking, err = scanBooking(tx.QueryRowContext(ctx, `
			INSERT INTO bookings(user_id,watch_id,slot_id,fingerprint,date_time,service,doctor,place,automatic,status,attempt_key,watch_version)
			SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,'pending',$11,$12 WHERE
			NOT EXISTS (SELECT 1 FROM bookings WHERE user_id=$1 AND slot_id=$3)
			AND (NOT $9 OR NOT EXISTS (SELECT 1 FROM bookings WHERE watch_id=$2 AND status IN ('pending','unknown')
				AND date_time > $10))
			ON CONFLICT(user_id,fingerprint) DO NOTHING RETURNING `+bookingColumns,
			user.ID, watch.ID, slot.ID, slot.Fingerprint, slot.DateTime.UTC(), slot.ServiceName, slot.DoctorName, place, automatic, time.Now().UTC(), key, revision))
		if err != nil {
			return err
		}
		booking.AttemptKey = key
		// A process exit after claiming the slot must still surface an uncertain result.
		return queueBookingMessage(ctx, tx, booking.ID, "unknown", time.Now().Add(2*time.Minute))
	})
	return booking, err
}

func (db *DB) WithdrawSlot(ctx context.Context, user domain.User, watch domain.Watch, slot domain.AppointmentHistory, searchedAt time.Time) error {
	args := []any{watch.ID, user.ID, slot.Fingerprint, searchedAt.UTC(), watch.ConfigVersion}
	return db.withCredentialRevision(ctx, user, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE appointment_history SET status='expired'
			WHERE fingerprint=$3 AND status NOT IN ('hidden','expired')
			AND watch_id IN (SELECT id FROM watches WHERE user_id=$2)
			AND `+db.dateTimeSQL("last_seen_at")+` <= `+db.dateTimeSQL("$4")+`
			AND EXISTS (SELECT 1 FROM watches WHERE id=$1 AND user_id=$2 AND config_version=$5)`, args...)
		return err
	})
}

type BookingRejection = store.BookingRejection

const (
	BookingRetryable      = store.BookingRetryable
	BookingSlotTaken      = store.BookingSlotTaken
	BookingRequiresPortal = store.BookingRequiresPortal
)

// The caller may have already sent the request when its engine lease expired.
// Only finalization of that exact claim may bypass the engine write fence.
// Lock the user first to match search and booking writes on PostgreSQL.
func (db *DB) lockAttempt(ctx context.Context, tx *sql.Tx, b *domain.Booking) (status, provider string, version int64, err error) {
	if b.AttemptKey == "" {
		return "", "", 0, sql.ErrNoRows
	}
	if err = db.lockBookingOwner(ctx, tx, b.UserID); err != nil {
		return
	}
	q := `SELECT status,provider_id,watch_version,date_time FROM bookings WHERE id=$1 AND attempt_key=$2 AND user_id=$3 AND watch_id=$4 AND automatic=$5`
	if db.postgres {
		q += " FOR UPDATE"
	}
	err = tx.QueryRowContext(ctx, q, b.ID, b.AttemptKey, b.UserID, b.WatchID, b.Automatic).Scan(&status, &provider, &version, &b.DateTime)
	return
}

func (db *DB) RejectBooking(ctx context.Context, booking domain.Booking, rejection BookingRejection) error {
	id := booking.ID
	tx, err := db.sql.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	status, _, _, err := db.lockAttempt(ctx, tx, &booking)
	if err != nil {
		return err
	}
	if status != "pending" {
		return sql.ErrNoRows
	}
	if rejection == BookingSlotTaken {
		if _, err := tx.ExecContext(ctx, `UPDATE appointment_history SET status='expired' WHERE status NOT IN ('hidden','expired')
			AND watch_id IN (SELECT w.id FROM watches w JOIN bookings b ON w.user_id=b.user_id WHERE b.id=$1)
			AND (id=(SELECT slot_id FROM bookings WHERE id=$1) OR fingerprint=(SELECT fingerprint FROM bookings WHERE id=$1))`, id); err != nil {
			return err
		}
	}
	if rejection != BookingRetryable {
		if _, err := tx.ExecContext(ctx, `INSERT INTO booking_exclusions(user_id,fingerprint,date_time,requires_portal)
			SELECT user_id,fingerprint,date_time,$2 FROM bookings WHERE id=$1 AND status='pending'
			ON CONFLICT(user_id,fingerprint) DO UPDATE SET requires_portal=excluded.requires_portal`, id, rejection == BookingRequiresPortal); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM bookings WHERE id=$1 AND status='pending'", id); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) FinishBooking(ctx context.Context, booking domain.Booking, watch domain.Watch, providerID string, now time.Time) error {
	tx, err := db.sql.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	status, provider, version, err := db.lockAttempt(ctx, tx, &booking)
	if err != nil {
		return err
	}
	if status == "confirmed" {
		if provider == providerID {
			return nil
		}
		return sql.ErrNoRows
	}
	if providerID == "" {
		if status == "unknown" {
			return nil
		}
		if err := requireOneRow(tx.ExecContext(ctx, "UPDATE bookings SET status='unknown' WHERE id=$1 AND status='pending'", booking.ID)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE booking_messages SET due_at=$2 WHERE booking_id=$1 AND kind='unknown'`, booking.ID, now.UTC()); err != nil {
			return err
		}
		return tx.Commit()
	}
	kind := "confirmed"
	if booking.Automatic || watch.AutoBook {
		// Watch writers lock the watch before invalidating its slots.
		stopped, err := db.stopBookedWatch(ctx, tx, booking, version, now)
		if err != nil {
			return err
		}
		if !stopped && booking.Automatic {
			kind = "confirmed_watch_kept"
		}
	}
	if err := requireOneRow(tx.ExecContext(ctx, `UPDATE bookings SET status='confirmed', provider_id=$2,
		reminders=automatic WHERE id=$1 AND status IN ('pending','unknown')`, booking.ID, providerID)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE appointment_history SET status='expired'
		WHERE (id=(SELECT slot_id FROM bookings WHERE id=$1) OR fingerprint=(SELECT fingerprint FROM bookings WHERE id=$1))
		AND watch_id IN (SELECT id FROM watches WHERE user_id=$2) AND status NOT IN ('hidden','expired')`,
		booking.ID, booking.UserID); err != nil {
		return err
	}
	if booking.Automatic {
		if err := queueReminders(ctx, tx, booking, now); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM booking_messages WHERE booking_id=$1 AND kind='unknown' AND NOT sent`, booking.ID); err != nil {
		return err
	}
	if err := queueBookingMessage(ctx, tx, booking.ID, kind, now); err != nil {
		return err
	}
	return tx.Commit()
}

// Serialize cross-watch expiry with other booking and search writes for the same owner.
func (db *DB) lockBookingOwner(ctx context.Context, tx *sql.Tx, userID int64) error {
	if !db.postgres {
		return nil
	}
	var id int64
	return tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id=$1 FOR UPDATE`, userID).Scan(&id)
}

func (db *DB) stopBookedWatch(ctx context.Context, tx *sql.Tx, booking domain.Booking, version int64, now time.Time) (bool, error) {
	err := requireOneRow(tx.ExecContext(ctx, `UPDATE watches SET status='paused',auto_book=FALSE,updated_at=$1,
		config_version=config_version+1,last_checked_at=$1,last_success_at=$1,last_error=''
		WHERE id=$2 AND user_id=$3 AND status='active' AND auto_book AND config_version=$4`,
		now.UTC(), booking.WatchID, booking.UserID, version))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, invalidateWatchAvailability(ctx, tx, booking.WatchID)
}

func (db *DB) SetBookingReminders(ctx context.Context, userID, id int64, enabled bool, now time.Time) (domain.Booking, error) {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return domain.Booking{}, err
	}
	defer tx.Rollback()
	booking, err := scanBooking(tx.QueryRowContext(ctx, `UPDATE bookings SET reminders=$3 WHERE id=$1 AND user_id=$2
		AND status='confirmed' AND `+db.dateTimeSQL("date_time")+` > `+db.dateTimeSQL("$4")+` RETURNING `+bookingColumns,
		id, userID, enabled, now.UTC()))
	if err != nil {
		return booking, err
	}
	if enabled {
		if err := queueReminders(ctx, tx, booking, now); err != nil {
			return booking, err
		}
	} else if _, err := tx.ExecContext(ctx, `DELETE FROM booking_messages WHERE booking_id=$1 AND kind IN ('day','two_hours') AND NOT sent`, id); err != nil {
		return booking, err
	}
	return booking, tx.Commit()
}

func queueReminders(ctx context.Context, tx *sql.Tx, booking domain.Booking, now time.Time) error {
	for _, reminder := range []struct {
		kind   string
		before time.Duration
	}{{"day", 24 * time.Hour}, {"two_hours", 2 * time.Hour}} {
		if due := booking.DateTime.Add(-reminder.before); !due.Before(now) {
			if err := queueBookingMessage(ctx, tx, booking.ID, reminder.kind, due); err != nil {
				return err
			}
		}
	}
	return nil
}

func queueBookingMessage(ctx context.Context, tx *sql.Tx, id int64, kind string, due time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO booking_messages(booking_id,kind,due_at) VALUES($1,$2,$3)
		ON CONFLICT(booking_id,kind) DO NOTHING`, id, kind, due.UTC())
	if err != nil {
		return err
	}
	return queueBookingEvent(ctx, tx, id, kind, due)
}

func (db *DB) UserBookings(ctx context.Context, userID int64, now time.Time) ([]domain.Booking, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT `+bookingColumns+` FROM bookings WHERE user_id=$1
		AND `+db.dateTimeSQL("date_time")+` > `+db.dateTimeSQL("$2")+` ORDER BY date_time, id`, userID, now.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bookings []domain.Booking
	for rows.Next() {
		booking, err := scanBooking(rows)
		if err != nil {
			return nil, err
		}
		bookings = append(bookings, booking)
	}
	return bookings, rows.Err()
}

func (db *DB) SetWatchAutoBook(ctx context.Context, userID, id, version int64, enabled bool) error {
	return watchWriteError(requireOneRow(db.sql.ExecContext(ctx, `UPDATE watches SET auto_book=$3,
		updated_at=CASE WHEN auto_book <> $3 THEN $4 ELSE updated_at END,
		config_version=CASE WHEN auto_book <> $3 THEN config_version+1 ELSE config_version END
		WHERE user_id=$1 AND id=$2 AND status <> 'deleted' AND config_version=$5 AND (NOT $3 OR `+watchFiltersUsable+`)`,
		userID, id, enabled, time.Now().UTC(), version)))
}

type BookingMessage struct {
	Booking domain.Booking
	Kind    string
	Lease   time.Time
}

func (db *DB) ClaimBookingMessage(ctx context.Context, now time.Time) (BookingMessage, error) {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return BookingMessage{}, err
	}
	defer tx.Rollback()
	message := BookingMessage{Lease: now.Add(time.Minute).UTC().Truncate(time.Microsecond)}
	var id int64
	const available = `sent=FALSE AND due_at <= $1 AND (claim_until IS NULL OR claim_until <= $1)`
	err = tx.QueryRowContext(ctx, `UPDATE booking_messages SET claim_until=$2
		WHERE (booking_id,kind)=(SELECT booking_id,kind FROM booking_messages JOIN bookings b ON b.id=booking_id
			WHERE `+available+` AND (
				(kind IN ('day','two_hours') AND b.reminders AND b.date_time > $1 AND due_at >= $3)
				OR (kind NOT IN ('day','two_hours') AND due_at >= $4)
			)
			ORDER BY due_at,booking_id,kind LIMIT 1) AND `+available+`
		RETURNING booking_id,kind`, now.UTC(), message.Lease, now.Add(-15*time.Minute).UTC(), now.Add(-24*time.Hour).UTC()).Scan(&id, &message.Kind)
	if err != nil {
		return BookingMessage{}, err
	}
	message.Booking, err = scanBooking(tx.QueryRowContext(ctx, "SELECT "+bookingColumns+" FROM bookings WHERE id=$1", id))
	if err != nil {
		return BookingMessage{}, err
	}
	return message, tx.Commit()
}

func (db *DB) MarkBookingMessageSent(ctx context.Context, m BookingMessage) error {
	return requireOneRow(db.sql.ExecContext(ctx, `UPDATE booking_messages SET sent=TRUE
		WHERE booking_id=$1 AND kind=$2 AND claim_until=$3`, m.Booking.ID, m.Kind, m.Lease))
}

func (db *DB) PurgeBookingMessages(ctx context.Context, now time.Time) error {
	// Keep the fallback marker for future pending bookings so migration cannot requeue it.
	_, err := db.sql.ExecContext(ctx, `DELETE FROM booking_messages
		WHERE (due_at < $2 AND NOT (kind='unknown' AND booking_id IN
			(SELECT id FROM bookings WHERE status='pending' AND date_time > $1)))
		OR (kind IN ('day','two_hours') AND booking_id IN (SELECT id FROM bookings WHERE date_time <= $1))`,
		now.UTC(), now.Add(-24*time.Hour).UTC())
	_, exclusionsErr := db.sql.ExecContext(ctx, `DELETE FROM booking_exclusions WHERE date_time <= $1`, now.UTC())
	return errors.Join(err, exclusionsErr)
}

func (db *DB) AutoBookingHeld(ctx context.Context, watchID int64, now time.Time) (bool, error) {
	var held bool
	err := db.sql.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM bookings WHERE watch_id=$1 AND status IN ('pending','unknown') AND date_time>$2)", watchID, now.UTC()).Scan(&held)
	return held, err
}

func (db *DB) BookableWatchSlot(ctx context.Context, watchID int64, slot domain.Appointment, now time.Time) (domain.AppointmentHistory, error) {
	return scanHistory(db.sql.QueryRowContext(ctx, historySelect()+` WHERE watch_id=$1
		AND fingerprint IN ($2,$3) AND status NOT IN ('hidden','expired') AND `+db.dateTimeSQL("date_time")+
		` > `+db.dateTimeSQL("$4")+`
		AND NOT EXISTS (SELECT 1 FROM booking_exclusions p JOIN watches w ON w.user_id=p.user_id
			WHERE w.id=$1 AND p.fingerprint=$2)
		ORDER BY CASE WHEN fingerprint=$2 THEN 0 ELSE 1 END LIMIT 1`,
		watchID, slot.Fingerprint, slot.LegacyFingerprint, now.UTC()))
}

func (db *DB) BookingNeedsPortal(ctx context.Context, userID int64, fingerprint string) (bool, error) {
	var needed bool
	err := db.sql.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM booking_exclusions WHERE user_id=$1 AND fingerprint=$2 AND requires_portal)`,
		userID, fingerprint).Scan(&needed)
	return needed, err
}

func bookingFingerprints(ctx context.Context, tx *sql.Tx, userID int64, now time.Time) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT fingerprint FROM bookings WHERE user_id=$1 AND date_time > $2 AND status='confirmed'`, userID, now.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := make(map[string]bool)
	for rows.Next() {
		var fingerprint string
		if err := rows.Scan(&fingerprint); err != nil {
			return nil, err
		}
		found[fingerprint] = true
	}
	return found, rows.Err()
}
