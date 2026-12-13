package storage

import (
	"context"
	"strconv"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// ListAvailableSlots applies visibility, event scope and paging in one
// snapshot. Choose the canonical ID before advancing the cursor, otherwise
// the same appointment from an overlapping watch can reappear on page two.
func (db *DB) ListAvailableSlots(ctx context.Context, userID int64, w store.SlotWindow) ([]model.AppointmentHistory, error) {
	if w.Limit < 1 || w.Limit > 101 || w.EventID < 0 {
		return nil, watches.ErrInvalid
	}
	args := []any{userID, w.AsOf.UTC()}
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	dt := db.dateTimeSQL("date_time")
	filter := db.availableHistoryFilter() + `
 AND NOT EXISTS (SELECT 1 FROM bookings b WHERE b.user_id=$1 AND b.fingerprint=appointment_history.fingerprint)`
	if !w.From.IsZero() {
		filter += " AND " + dt + ">=" + db.dateTimeSQL(bind(w.From.UTC()))
	}
	if !w.Until.IsZero() {
		filter += " AND " + dt + "<" + db.dateTimeSQL(bind(w.Until.UTC()))
	}
	if w.EventID != 0 {
		filter += ` AND id IN (
    SELECT es.slot_id FROM event_slots es
    JOIN events e ON e.id=es.event_id
    JOIN watches w ON w.id=e.watch_id AND w.user_id=e.user_id AND w.config_version=e.config_version
    JOIN users u ON u.id=e.user_id AND u.credential_revision=e.credential_revision
    WHERE e.user_id=$1 AND e.id=` + bind(w.EventID) + ` AND e.kind=` + bind(delivery.SlotsFound) + `
      AND e.state='ready' AND e.expires_at>$2 AND u.status='active' AND u.role<>''
   )`
	}
	query := historySelect() + " WHERE id IN (SELECT min(id) FROM appointment_history WHERE " + filter + " GROUP BY fingerprint)"
	if w.After.ID != 0 {
		query += " AND (" + dt + ",id)>(" + db.dateTimeSQL(bind(w.After.DateTime.UTC())) + "," + bind(w.After.ID) + ")"
	}
	query += " ORDER BY " + dt + ",id LIMIT " + bind(w.Limit)
	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []model.AppointmentHistory
	for rows.Next() {
		h, err := scanHistory(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, h)
	}
	return items, rows.Err()
}
