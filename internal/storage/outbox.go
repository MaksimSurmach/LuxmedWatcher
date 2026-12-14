package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

// The two composite references make a cross-user delivery unrepresentable.
// Slot IDs already represent one availability generation: the history row is
// deleted only after a withdrawal outside its re-notification cooldown.
const outboxSchema = `
CREATE TABLE IF NOT EXISTS events (
 id %[4]s,
 user_id %[5]s NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 kind TEXT NOT NULL,
 watch_id %[5]s REFERENCES watches(id) ON DELETE CASCADE,
 config_version BIGINT,
 credential_revision BIGINT,
 booking_id %[5]s REFERENCES bookings(id) ON DELETE CASCADE,
 episode_id TEXT,
 state TEXT NOT NULL CHECK(state IN ('held','ready','cancelled')),
 expires_at %[6]s NOT NULL,
 UNIQUE(user_id,id), UNIQUE(booking_id,kind), UNIQUE(user_id,episode_id),
 CHECK((watch_id IS NOT NULL AND booking_id IS NULL AND episode_id IS NULL)
    OR (watch_id IS NULL AND booking_id IS NOT NULL AND episode_id IS NULL)
    OR (watch_id IS NULL AND booking_id IS NULL AND episode_id IS NOT NULL))
);
CREATE TABLE IF NOT EXISTS event_slots (
 event_id %[5]s NOT NULL REFERENCES events(id) ON DELETE CASCADE,
 slot_id %[5]s NOT NULL REFERENCES appointment_history(id) ON DELETE CASCADE,
 position INTEGER NOT NULL,
 PRIMARY KEY(event_id,slot_id),
 UNIQUE(slot_id)
);
CREATE TABLE IF NOT EXISTS deliveries (
 event_id %[5]s NOT NULL,
 destination_id %[5]s NOT NULL,
 user_id %[5]s NOT NULL,
 destination_revision BIGINT NOT NULL,
 subscription_revision BIGINT NOT NULL DEFAULT 0,
 status TEXT NOT NULL CHECK(status IN ('journal','ready','claimed','sending','accepted','proven_unsent','rejected','unknown','skipped')),
 attempts INTEGER NOT NULL DEFAULT 0,
 next_at %[6]s NOT NULL,
 claim_token TEXT,
 lease_until %[6]s,
 receipt TEXT NOT NULL DEFAULT '',
 PRIMARY KEY(event_id,destination_id),
 FOREIGN KEY(user_id,event_id) REFERENCES events(user_id,id) ON DELETE CASCADE,
 FOREIGN KEY(user_id,destination_id) REFERENCES destinations(user_id,id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS delivery_slots (
 event_id %[5]s NOT NULL,
 destination_id %[5]s NOT NULL,
 slot_id %[5]s NOT NULL,
 PRIMARY KEY(event_id,destination_id,slot_id),
 FOREIGN KEY(event_id,destination_id) REFERENCES deliveries(event_id,destination_id) ON DELETE CASCADE,
 FOREIGN KEY(event_id,slot_id) REFERENCES event_slots(event_id,slot_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_deliveries_due ON deliveries(status,next_at);
CREATE INDEX IF NOT EXISTS idx_events_watch ON events(watch_id,state);
CREATE INDEX IF NOT EXISTS idx_events_expiry ON events(expires_at);
`

// A destination is captured at creation, never added retroactively. A later
// change to its address, subscription or owner is checked before sending.
func snapshotRecipients(ctx context.Context, tx *sql.Tx, id int64, due time.Time) error {
	_, err := tx.ExecContext(ctx, `
 INSERT INTO deliveries(event_id,destination_id,user_id,destination_revision,subscription_revision,status,next_at)
 SELECT e.id,d.id,e.user_id,d.revision,COALESCE(s.revision,0),
 CASE WHEN e.episode_id IS NOT NULL AND d.channel='telegram' THEN 'journal' ELSE 'ready' END,$2 FROM events e
 JOIN destinations d ON d.user_id=e.user_id
 LEFT JOIN subscriptions s ON s.destination_id=d.id AND s.event_kind=e.kind
 WHERE e.id=$1
 AND d.enabled AND d.verified_at IS NOT NULL AND COALESCE(s.enabled,TRUE)`, id, due.UTC())
	return err
}

// Telegram keeps a recipient snapshot with status journal. Its crash-safe
// reconnect journal remains the only sender for those rows. Other channels
// receive the same episode once, independent of the journal's retry schedule.
func queueReconnectEvent(ctx context.Context, tx *sql.Tx, userID int64) error {
	now := time.Now().UTC()
	var eventID int64
	err := tx.QueryRowContext(ctx, `
 INSERT INTO events(user_id,episode_id,kind,state,expires_at,credential_revision)
 SELECT r.user_id,r.episode_id,$2,'ready',$3,u.credential_revision
 FROM luxmed_reconnect r JOIN users u ON u.id=r.user_id WHERE r.user_id=$1
 ON CONFLICT(user_id,episode_id) DO NOTHING RETURNING id`, userID, delivery.ReconnectRequired, now.Add(24*time.Hour)).Scan(&eventID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return snapshotRecipients(ctx, tx, eventID, now)
}

// queueBookingEvent executes in the existing booking transaction. The original
// timer row remains authoritative for cancellation and changes to the due time.
func queueBookingEvent(ctx context.Context, tx *sql.Tx, bookingID int64, kind string, due time.Time) error {
	// A crash after confirmation must never release the remaining held slots.
	if kind == "confirmed" || kind == "confirmed_watch_kept" {
		if _, err := tx.ExecContext(ctx, `UPDATE events SET state='cancelled'
 WHERE state='held' AND (watch_id,config_version) IN
 (SELECT watch_id,watch_version FROM bookings WHERE id=$1 AND automatic)`, bookingID); err != nil {
			return err
		}
	}
	ttl := 24 * time.Hour
	if kind == "day" || kind == "two_hours" {
		ttl = 15 * time.Minute
	}
	var eventID int64
	err := tx.QueryRowContext(ctx, `
 INSERT INTO events(user_id,booking_id,kind,state,expires_at)
 SELECT user_id,id,$2,'ready',$3 FROM bookings WHERE id=$1
 ON CONFLICT(booking_id,kind) DO NOTHING RETURNING id`, bookingID, kind, due.Add(ttl).UTC()).Scan(&eventID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// The unknown-result timer can be brought forward after a portal timeout.
	// ClaimDelivery joins booking_messages instead of duplicating its schedule.
	return snapshotRecipients(ctx, tx, eventID, time.Now())
}

func queueSlots(ctx context.Context, tx *sql.Tx, user model.User, update SearchHistoryUpdate, held bool, slots []model.AppointmentHistory) error {
	if len(slots) == 0 {
		return nil
	}
	// Reusing an unnotified history row under changed settings must not
	// revive a previous event. The edit and this search serialize on the watch.
	if _, err := tx.ExecContext(ctx, `
 DELETE FROM event_slots WHERE event_id IN (
  SELECT id FROM events WHERE watch_id=$1 AND (config_version<>$2 OR credential_revision<>$3))`,
		update.WatchID, update.ConfigVersion, user.CredentialRevision); err != nil {
		return err
	}
	state := "ready"
	expires := update.StartedAt.Add(24 * time.Hour).UTC()
	if held {
		state = "held"
	}
	if held && update.Complete {
		// A prolonged partial search can outlive a held batch. Reuse its
		// recipient snapshot after a full refresh has withdrawn missing slots.
		// Only ResolveSlotEvents may release it after the booking decision.
		if _, err := tx.ExecContext(ctx, `
 UPDATE events SET state='held', expires_at=$4
 WHERE watch_id=$1 AND config_version=$2 AND credential_revision=$3
 AND state IN ('held','cancelled') AND expires_at <= $5
 AND NOT EXISTS (SELECT 1 FROM bookings WHERE watch_id=$1 AND
   ((status='confirmed' AND automatic AND watch_version=$2) OR (status IN ('pending','unknown') AND date_time>$5)))
 AND EXISTS (SELECT 1 FROM event_slots WHERE event_id=events.id)
 AND NOT EXISTS (SELECT 1 FROM deliveries WHERE event_id=events.id AND (attempts<>0 OR status<>'ready'))`,
			update.WatchID, update.ConfigVersion, user.CredentialRevision, expires, time.Now().UTC()); err != nil {
			return err
		}
	}
	var id int64
	err := tx.QueryRowContext(ctx, `
 INSERT INTO events(user_id,kind,watch_id,config_version,credential_revision,state,expires_at)
 VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING id`,
		user.ID, delivery.SlotsFound, update.WatchID, update.ConfigVersion, user.CredentialRevision, state, expires).Scan(&id)
	if err != nil {
		return err
	}
	var added int64
	for i, slot := range slots {
		res, err := tx.ExecContext(ctx, `INSERT INTO event_slots(event_id,slot_id,position)
   VALUES($1,$2,$3) ON CONFLICT(slot_id) DO NOTHING`, id, slot.ID, i)
		if err != nil {
			return err
		}
		count, err := res.RowsAffected()
		if err != nil {
			return err
		}
		added += count
	}
	if added == 0 {
		_, err = tx.ExecContext(ctx, "DELETE FROM events WHERE id=$1", id)
		return err
	}
	return snapshotRecipients(ctx, tx, id, update.StartedAt)
}

// ResolveSlotEvents runs after an automatic decision, including a fresh search
// after a crash. A crash before claim must not release an unchecked slot batch.
// An uncertain attempt remains held until its outcome or the notification TTL.
func (db *DB) ResolveSlotEvents(ctx context.Context, watch model.Watch) error {
	now := time.Now().UTC()
	_, err := db.sql.ExecContext(ctx, `
 UPDATE events SET state='ready' WHERE watch_id=$1 AND config_version=$2 AND state='held' AND expires_at>$3
 AND EXISTS (SELECT 1 FROM watches w JOIN users u ON w.user_id=u.id
   WHERE w.id=$1 AND w.status='active' AND w.config_version=$2 AND u.credential_revision=events.credential_revision)
 AND NOT EXISTS (SELECT 1 FROM bookings WHERE watch_id=$1 AND status IN ('pending','unknown') AND date_time>$3)`,
		watch.ID, watch.ConfigVersion, now)
	return err
}

func (db *DB) PurgeOutbox(ctx context.Context, now time.Time) error {
	// A process may have crashed after network I/O; never requeue sending as ready.
	_, err := db.sql.ExecContext(ctx, `UPDATE deliveries SET status='unknown' WHERE status='sending' AND lease_until<=$1`, now.UTC())
	if err != nil {
		return err
	}
	// Retain links for still-visible slots to suppress duplicate delivery after
	// expiry. Hold TTL applies to the event, never to the booking itself.
	if _, err = db.sql.ExecContext(ctx, `UPDATE events SET state='cancelled' WHERE state='held' AND expires_at<=$1`, now.UTC()); err != nil {
		return err
	}
	_, err = db.sql.ExecContext(ctx, `DELETE FROM events WHERE expires_at<=$1
 AND NOT EXISTS (SELECT 1 FROM luxmed_reconnect WHERE user_id=events.user_id AND episode_id=events.episode_id)
 AND NOT EXISTS (SELECT 1 FROM event_slots WHERE event_id=events.id)`, now.UTC())
	return err
}
