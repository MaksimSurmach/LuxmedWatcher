package store

import (
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

type SearchHistoryUpdate struct {
	WatchID       int64
	Appointments  []model.Appointment
	Complete      bool
	CompleteDays  []time.Time
	ConfigVersion int64
	StartedAt     time.Time
	RenotifyAt    time.Time
	Enqueue       bool
}
