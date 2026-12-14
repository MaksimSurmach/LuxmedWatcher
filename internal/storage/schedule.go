package storage

import (
	"context"
	"database/sql"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

// availableScheduleFilter adds the booking exclusion of ListAvailableSlots so
// schedule counts and buttons use one visibility rule.
func (db *DB) availableScheduleFilter() string {
	return db.availableHistoryFilter() + `
 AND NOT EXISTS (SELECT 1 FROM bookings b WHERE b.user_id=$1 AND b.fingerprint=appointment_history.fingerprint)`
}

const scheduleSelect = `SELECT id, watch_id, fingerprint, date_time, doctor_id, doctor_name,
	facility_id, facility_name, address, city_id, city_name, service_id, service_name, status
	FROM appointment_history WHERE `

func scanSchedule(row scanner) (model.AppointmentHistory, error) {
	var h model.AppointmentHistory
	err := row.Scan(&h.ID, &h.WatchID, &h.Fingerprint, &h.DateTime, &h.DoctorID, &h.DoctorName,
		&h.FacilityID, &h.FacilityName, &h.Address, &h.CityID, &h.CityName, &h.ServiceID, &h.ServiceName, &h.Status)
	return h, err
}

// ScheduleIndex reads the watch versions, counts and display fields in one
// snapshot. Keep both rows of overlapping searches. No provider payload,
// booking details or history metadata are needed to render a page.
func (db *DB) ScheduleIndex(ctx context.Context, userID int64, asOf time.Time) ([]model.Watch, []model.AppointmentHistory, error) {
	tx, err := db.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	owned, err := watchesByUser(ctx, tx, userID)
	if err != nil {
		return nil, nil, err
	}
	rows, err := tx.QueryContext(ctx, scheduleSelect+db.availableScheduleFilter()+`
		ORDER BY `+db.dateTimeSQL("date_time")+`, id`, userID, asOf.UTC())
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var items []model.AppointmentHistory
	for rows.Next() {
		h, err := scanSchedule(rows)
		if err != nil {
			return nil, nil, err
		}
		items = append(items, h)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return owned, items, tx.Commit()
}

// ScheduleSlot checks a notification against the same ownership, visibility
// and booking rules as the schedule, even for an overlapping watch.
func (db *DB) ScheduleSlot(ctx context.Context, userID, slotID int64, asOf time.Time) (model.AppointmentHistory, error) {
	return scanSchedule(db.sql.QueryRowContext(ctx, scheduleSelect+db.availableScheduleFilter()+` AND id=$3`, userID, asOf.UTC(), slotID))
}
