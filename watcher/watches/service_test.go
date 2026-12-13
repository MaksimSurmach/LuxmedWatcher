package watches

import (
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func TestValidFilters(t *testing.T) {
	// Choose a range crossing the Warsaw daylight saving transition.
	now := time.Date(2026, 3, 28, 23, 45, 0, 0, time.UTC)
	today, end := model.SearchDateBounds(now)
	last := today.AddDate(0, 0, 90)
	base := model.Watch{CityID: 1, ServiceID: 2, CheckIntervalSeconds: 180, NextDays: 14}
	validate := func(w model.Watch) bool { return ValidFilters(w, 3*time.Minute, now) }
	if !validate(base) {
		t.Fatal("valid rolling search rejected")
	}
	fixed := base
	fixed.DateFrom, fixed.DateTo, fixed.NextDays = &today, &last, 0
	if !validate(fixed) {
		t.Fatal("valid fixed search rejected")
	}
	fixed.DateTo = &end
	if validate(fixed) {
		t.Fatal("accepted a day outside search horizon")
	}
	for name, modify := range map[string]func(*model.Watch){
		"short interval":     func(w *model.Watch) { w.CheckIntervalSeconds-- },
		"missing doctor":     func(w *model.Watch) { w.DoctorMode = model.DoctorModeExact },
		"missing facility":   func(w *model.Watch) { w.FacilityMode = model.FacilityModeSelected },
		"duplicate facility": func(w *model.Watch) { w.FacilityIDs = []int{1, 1} },
		"mixed schedules":    func(w *model.Watch) { w.DateFrom, w.DateTo = &today, &last },
		"invalid time":       func(w *model.Watch) { w.TimeWindows = []model.TimeWindow{{Weekday: 1, From: "24:00", To: "24:30"}} },
		"duplicate day": func(w *model.Watch) {
			win := model.TimeWindow{Weekday: 1, From: "10:00", To: "11:00"}
			w.TimeWindows = []model.TimeWindow{win, win}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := base
			modify(&w)
			if validate(w) {
				t.Fatal("invalid search accepted")
			}
		})
	}
}
