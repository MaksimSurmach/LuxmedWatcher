package model

import "time"

type Booking struct {
	AttemptKey string `json:"-"`
	ID         int64
	UserID     int64 `json:"-"`
	WatchID    int64
	DateTime   time.Time
	Service    string
	Doctor     string
	Place      string
	Automatic  bool
	Status     string
	Reminders  bool
}
