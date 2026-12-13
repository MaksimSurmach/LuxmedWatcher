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
