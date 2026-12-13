package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

const leaseAvailable = `((status IN ('ready','proven_unsent') AND next_at<=$1)
  OR (status='claimed' AND lease_until<=$1))`

// ClaimDelivery uses a single conditional UPDATE, including a second readiness
// predicate after the row lock. A stale worker cannot complete a re-leased item.
func (db *DB) ClaimDelivery(ctx context.Context, route delivery.Route, now time.Time) (delivery.Claim, bool, error) {
	c := delivery.Claim{Route: route, Token: rand.Text()}
	err := db.sql.QueryRowContext(ctx, `
 UPDATE deliveries SET status='claimed',claim_token=$2,lease_until=$3
 WHERE (event_id,destination_id)=(
   SELECT event_id,destination_id FROM deliveries
   WHERE `+leaseAvailable+`
    AND destination_id IN (SELECT id FROM destinations WHERE channel=$4 AND instance=$5)
    AND event_id IN (SELECT e.id FROM events e
      LEFT JOIN booking_messages m ON e.booking_id=m.booking_id AND e.kind=m.kind
      WHERE e.state='ready' AND e.expires_at>$1 AND (e.booking_id IS NULL OR (NOT m.sent AND m.due_at<=$1)))
   ORDER BY next_at,event_id,destination_id LIMIT 1
 ) AND `+leaseAvailable+`
 RETURNING event_id,destination_id`, now.UTC(), c.Token, now.Add(time.Minute).UTC(), route.Channel, route.Instance).Scan(&c.EventID, &c.DestinationID)
	if errors.Is(err, sql.ErrNoRows) {
		return delivery.Claim{}, false, nil
	}
	return c, err == nil, err
}

func (db *DB) BeginDelivery(ctx context.Context, c delivery.Claim, now time.Time) (delivery.Destination, delivery.Message, bool, error) {
	var to delivery.Destination
	var msg delivery.Message
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return to, msg, false, err
	}
	defer tx.Rollback()
	// Reserve the transition before checking permissions. The transition is
	// invisible until commit, and any error rolls it back to claimed.
	err = requireOneRow(tx.ExecContext(ctx, `UPDATE deliveries SET status='sending',attempts=attempts+1,lease_until=$1
 WHERE event_id=$2 AND destination_id=$3 AND claim_token=$4 AND status='claimed' AND lease_until>$5`,
		now.Add(time.Minute).UTC(), c.EventID, c.DestinationID, c.Token, now.UTC()))
	if err != nil {
		return to, msg, false, err
	}
	if err = db.lockDestination(ctx, tx, c.DestinationID); err != nil {
		return to, msg, false, err
	}
	to, msg, err = db.deliveryContent(ctx, tx, c, now)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err = tx.ExecContext(ctx, `UPDATE deliveries SET status='skipped' WHERE event_id=$1 AND destination_id=$2`, c.EventID, c.DestinationID); err != nil {
			return to, msg, false, err
		}
		return delivery.Destination{}, delivery.Message{}, false, tx.Commit()
	}
	if err != nil {
		return to, msg, false, err
	}
	// Different channels may see different subsets of a batch. Snapshot the
	// exact list before network I/O so receipts cannot mark unseen slots sent.
	if len(msg.Slots) > 0 {
		if _, err = tx.ExecContext(ctx, `DELETE FROM delivery_slots WHERE event_id=$1 AND destination_id=$2`, c.EventID, c.DestinationID); err != nil {
			return to, msg, false, err
		}
		for _, slot := range msg.Slots {
			if _, err = tx.ExecContext(ctx, `INSERT INTO delivery_slots(event_id,destination_id,slot_id) VALUES($1,$2,$3)`, c.EventID, c.DestinationID, slot.ID); err != nil {
				return to, msg, false, err
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return to, msg, false, err
	}
	return to, msg, true, nil
}

func (db *DB) deliveryContent(ctx context.Context, tx *sql.Tx, c delivery.Claim, now time.Time) (delivery.Destination, delivery.Message, error) {
	var watchID, version, bookingID sql.NullInt64
	to := delivery.Destination{Route: c.Route, ID: c.DestinationID}
	msg := delivery.Message{EventID: c.EventID}
	err := tx.QueryRowContext(ctx, `
 SELECT d.user_id,d.address,u.locale,e.kind,e.watch_id,e.config_version,e.booking_id
 FROM deliveries l JOIN destinations d ON l.destination_id=d.id
 JOIN users u ON u.id=d.user_id JOIN events e ON e.id=l.event_id
 LEFT JOIN subscriptions s ON s.destination_id=d.id AND s.event_kind=e.kind
 WHERE e.id=$1 AND d.id=$2 AND l.claim_token=$3 AND d.channel=$4 AND d.instance=$5
 AND d.enabled AND d.verified_at IS NOT NULL AND COALESCE(s.enabled,TRUE)
 AND d.revision=l.destination_revision AND l.subscription_revision=COALESCE(s.revision,0)
 AND u.status='active' AND u.role<>''
 AND e.state='ready' AND e.expires_at>$6
 AND (e.booking_id IS NOT NULL OR u.credential_revision=e.credential_revision)`,
		c.EventID, c.DestinationID, c.Token, c.Route.Channel, c.Route.Instance, now.UTC()).Scan(
		&to.UserID, &to.Address, &to.Locale, &msg.Kind, &watchID, &version, &bookingID)
	if err != nil {
		return to, msg, err
	}
	if msg.Kind == delivery.ReconnectRequired {
		first, end := model.SearchDateBounds(now)
		var found int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM luxmed_reconnect
 WHERE user_id=$1 AND episode_id=(SELECT episode_id FROM events WHERE id=$2)
 AND `+db.hasCurrentReconnectSearch("$3", "$4", "$5"), to.UserID, c.EventID, model.WatchStatusActive, first.UTC(), end.UTC()).Scan(&found)
		return to, msg, err
	}
	if bookingID.Valid {
		msg.Booking, err = scanBooking(tx.QueryRowContext(ctx, `SELECT `+bookingColumns+` FROM bookings
   WHERE id=$1 AND user_id=$2 AND EXISTS (
    SELECT 1 FROM booking_messages WHERE booking_id=$1 AND kind=$3 AND NOT sent AND due_at<=$4
    AND ((kind IN ('day','two_hours') AND reminders AND date_time>$4)
     OR (kind='unknown' AND status IN ('pending','unknown'))
     OR (kind IN ('confirmed','confirmed_watch_kept') AND status='confirmed')))`,
			bookingID.Int64, to.UserID, msg.Kind, now.UTC()))
		msg.Booking.AttemptKey = ""
		return to, msg, err
	}
	msg.Watch, err = scanWatch(tx.QueryRowContext(ctx, watchSelect()+`
  WHERE id=$1 AND user_id=$2 AND config_version=$3 AND status='active'`, watchID.Int64, to.UserID, version.Int64))
	if err != nil {
		return to, msg, err
	}
	rows, err := tx.QueryContext(ctx, historySelect()+`
 WHERE watch_id=$1 AND status NOT IN ('expired','hidden') AND `+db.dateTimeSQL("date_time")+`>`+db.dateTimeSQL("$2")+`
 AND id IN (SELECT slot_id FROM event_slots WHERE event_id=$3)
 AND NOT EXISTS (SELECT 1 FROM bookings b WHERE b.user_id=$4 AND b.fingerprint=appointment_history.fingerprint)
 ORDER BY (SELECT position FROM event_slots WHERE event_id=$3 AND slot_id=appointment_history.id)`,
		watchID.Int64, now.UTC(), c.EventID, to.UserID)
	if err != nil {
		return to, msg, err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanHistory(rows)
		if err != nil {
			return to, msg, err
		}
		item.RawPayload = ""
		msg.Slots = append(msg.Slots, item)
	}
	if err = rows.Err(); err == nil && len(msg.Slots) == 0 {
		err = sql.ErrNoRows
	}
	return to, msg, err
}

func (db *DB) FinishDelivery(ctx context.Context, c delivery.Claim, result delivery.Result, now time.Time) error {
	switch result.Outcome {
	case delivery.Accepted, delivery.Rejected, delivery.ProvenUnsent:
	default:
		result.Outcome = delivery.Unknown
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var channel string
	err = tx.QueryRowContext(ctx, `
 UPDATE deliveries SET status=$1,receipt=$2,next_at=$3,claim_token=NULL,lease_until=NULL
 WHERE event_id=$4 AND destination_id=$5 AND claim_token=$6 AND status='sending'
 RETURNING (SELECT channel FROM destinations WHERE id=$5)`,
		result.Outcome, result.Receipt, now.Add(max(result.RetryAfter, time.Minute)).UTC(), c.EventID, c.DestinationID, c.Token).Scan(&channel)
	if err != nil {
		return err
	}
	if result.Outcome == delivery.Accepted {
		// Retain Telegram message-based pagination for existing keyboards. All
		// channels have independent receipts; none uses last_notified_at as an ack.
		if channel == "telegram" && result.Receipt != "" {
			messageID, err := strconv.ParseInt(result.Receipt, 10, 32)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `
   INSERT INTO notification_history(watch_id,appointment_history_id,appointment_fingerprint,sent_at,message_id,status,error,
    destination_id,destination_revision,config_version,credential_revision)
   SELECT h.watch_id,h.id,h.fingerprint,$2,$3,'sent','',l.destination_id,l.destination_revision,e.config_version,e.credential_revision
   FROM delivery_slots s JOIN appointment_history h ON h.id=s.slot_id
   JOIN deliveries l ON l.event_id=s.event_id AND l.destination_id=s.destination_id
   JOIN events e ON e.id=l.event_id AND e.watch_id=h.watch_id
   WHERE s.event_id=$1 AND s.destination_id=$4 AND h.status NOT IN ('expired','hidden')`,
				c.EventID, now.UTC(), messageID, c.DestinationID)
			if err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE appointment_history SET last_notified_at=COALESCE(last_notified_at,$1),status='notified'
   WHERE id IN (SELECT slot_id FROM delivery_slots WHERE event_id=$2 AND destination_id=$3) AND status NOT IN ('expired','hidden')`, now.UTC(), c.EventID, c.DestinationID)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
