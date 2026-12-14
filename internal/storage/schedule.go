package storage

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

// availableScheduleFilter adds the booking exclusion of ListAvailableSlots so
// schedule counts and buttons use one visibility rule.
func (db *DB) availableScheduleFilter() string {
	return db.availableHistoryFilter() + `
 AND NOT EXISTS (SELECT 1 FROM bookings b WHERE b.user_id=$1 AND b.fingerprint=appointment_history.fingerprint)`
}

// ScheduleIndex returns one narrow row per available watch slot of the owner,
// ordered by time and ID. Only the ID, watch, fingerprint, time, doctor and
// facility fields are filled. Overlapping watches keep their own rows.
func (db *DB) ScheduleIndex(ctx context.Context, userID int64, asOf time.Time) ([]model.AppointmentHistory, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT id, watch_id, fingerprint, date_time, doctor_id, doctor_name,
		facility_id, facility_name, address FROM appointment_history WHERE `+db.availableScheduleFilter()+`
		ORDER BY `+db.dateTimeSQL("date_time")+`, id`, userID, asOf.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []model.AppointmentHistory
	for rows.Next() {
		var h model.AppointmentHistory
		if err := rows.Scan(&h.ID, &h.WatchID, &h.Fingerprint, &h.DateTime, &h.DoctorID, &h.DoctorName,
			&h.FacilityID, &h.FacilityName, &h.Address); err != nil {
			return nil, err
		}
		items = append(items, h)
	}
	return items, rows.Err()
}

// ScheduleByIDs rechecks schedule visibility, including bookings, and returns
// rows in the requested order. Foreign, booked and withdrawn IDs are omitted.
func (db *DB) ScheduleByIDs(ctx context.Context, userID int64, asOf time.Time, ids []int64) ([]model.AppointmentHistory, error) {
	return db.historyByIDs(ctx, db.availableScheduleFilter(), userID, asOf, ids)
}

func (db *DB) historyByIDs(ctx context.Context, filter string, userID int64, asOf time.Time, ids []int64) ([]model.AppointmentHistory, error) {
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
		WHERE `+filter+` AND id IN (`+strings.Join(params, ",")+`)
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := make(map[int64]model.AppointmentHistory, len(ids))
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
	items := make([]model.AppointmentHistory, 0, len(byID))
	for _, id := range ids {
		if item, ok := byID[id]; ok {
			items = append(items, item)
		}
	}
	return items, nil
}
