package model

import "time"

// AvailableSlot locates one upcoming appointment in the deduplicated schedule.
type AvailableSlot struct {
	ID       int64
	DateTime time.Time
}

// NotificationOptionsCursor anchors a page of slots in one delivered batch.
type NotificationOptionsCursor struct {
	DateTime  time.Time
	ID        int64
	Before    bool
	Inclusive bool
}
