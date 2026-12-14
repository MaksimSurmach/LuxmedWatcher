package model

import (
	"time"
	_ "time/tzdata"
)

var warsaw = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		panic(err)
	}
	return loc
}()

func Location() *time.Location { return warsaw }

// SearchDateBounds returns a half-open interval of calendar days in Warsaw.
func SearchDateBounds(now time.Time) (time.Time, time.Time) {
	y, m, d := now.In(warsaw).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, warsaw)
	return today, today.AddDate(0, 0, 91)
}

// SearchRange applies the configured dates to the searchable Warsaw calendar.
func SearchRange(watch Watch, now time.Time) (time.Time, time.Time) {
	today, end := SearchDateBounds(now)
	horizon := end.AddDate(0, 0, -1)
	from := today
	if watch.DateFrom != nil {
		if date := dayStart(*watch.DateFrom); date.After(from) {
			from = date
		}
	}
	days := watch.NextDays
	if days <= 0 {
		days = 14
	}
	to := from.AddDate(0, 0, min(days, 90)-1)
	if watch.DateTo != nil {
		to = dayStart(*watch.DateTo)
	}
	if to.After(horizon) {
		to = horizon
	}
	return from, to
}
func dayStart(t time.Time) time.Time { day, _ := SearchDateBounds(t); return day }

// CanCheck reports whether an active search has any searchable Warsaw dates.
// Ownership, version and cooldown are checked separately by the runner.
func (w Watch) CanCheck(now time.Time) bool {
	return w.Status == WatchStatusActive && SearchWindowOpen(w, now)
}

func SearchWindowOpen(w Watch, now time.Time) bool {
	from, to := SearchRange(w, now)
	return !from.After(to)
}
