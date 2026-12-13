package model

import "time"

// AvailableSlot locates one upcoming appointment in the deduplicated schedule.
type AvailableSlot struct {
	ID       int64
	DateTime time.Time
}
