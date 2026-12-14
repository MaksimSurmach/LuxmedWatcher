package core

import (
	"cmp"
	"slices"
	"strconv"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// A schedule page holds at most this many slots from at most this many days.
const (
	SchedulePageSlots = 24
	SchedulePageDays  = 3
)

// ScheduleFilter selects one owned watch. A nil DoctorID or FacilityID means
// any; zero selects rows without that identifier. Day is a Warsaw date.
type ScheduleFilter struct {
	WatchID              int64
	DoctorID, FacilityID *int
	Period               string // "", "all", "am", "pm" or "eve"
	Day                  string
}

func (f ScheduleFilter) Valid() bool {
	if f.WatchID < 0 || f.DoctorID != nil && *f.DoctorID < 0 || f.FacilityID != nil && *f.FacilityID < 0 {
		return false
	}
	switch f.Period {
	case "", "all", "am", "pm", "eve":
	default:
		return false
	}
	if f.Day != "" {
		day, err := time.ParseInLocation(time.DateOnly, f.Day, model.Location())
		return err == nil && day.Format(time.DateOnly) == f.Day
	}
	return true
}

// Scope identifies the filter set and watch version a continuation belongs to.
func (f ScheduleFilter) Scope(configVersion int64) string {
	optional := func(id *int) string {
		if id == nil {
			return "*"
		}
		return strconv.Itoa(*id)
	}
	return strconv.FormatInt(f.WatchID, 10) + "/" + strconv.FormatInt(configVersion, 10) + "/" +
		optional(f.DoctorID) + "/" + optional(f.FacilityID) + "/" + cmp.Or(f.Period, "all") + "/" + f.Day
}

// Warsaw windows: before 12:00, [12:00, 17:00) and from 17:00.
func (f ScheduleFilter) matchesBeforeDay(h model.AppointmentHistory) bool {
	if f.DoctorID != nil && h.DoctorID != *f.DoctorID || f.FacilityID != nil && h.FacilityID != *f.FacilityID {
		return false
	}
	local := h.DateTime.In(model.Location())
	switch hour := local.Hour(); f.Period {
	case "am":
		if hour >= 12 {
			return false
		}
	case "pm":
		if hour < 12 || hour >= 17 {
			return false
		}
	case "eve":
		if hour < 17 {
			return false
		}
	}
	return true
}

type ScheduleCount struct {
	WatchID int64
	Count   int
}

type ScheduleMatched struct{ Slots, Days, Doctors, Facilities int }

type ScheduleDoctor struct {
	ID   int
	Name string
}

// ScheduleFacility has an Address only when all its slots share it.
type ScheduleFacility struct {
	ID            int
	Name, Address string
}

// ScheduleEntry is one immutable position of a continuation snapshot.
type ScheduleEntry struct {
	ID  int64
	Day string
}

// Schedule summarizes the owner's available slots and orders the selected
// watch for paging. Counts never add up overlapping watches.
type Schedule struct {
	SelectedWatchID int64
	ConfigVersion   int64
	TotalUnique     int
	WatchCounts     []ScheduleCount
	Matched         ScheduleMatched
	Days            []HistoryDay
	Doctors         []ScheduleDoctor
	Facilities      []ScheduleFacility
	Entries         []ScheduleEntry
	visible         map[int64]*model.AppointmentHistory
}

// BuildSchedule expects index rows already limited to the owner's visible
// slots and ordered by time and ID. Without WatchID it selects the watch with
// the earliest slot, then the first active watch, then the first watch. A
// WatchID outside the owner's watches yields watches.ErrNotFound.
func BuildSchedule(index []model.AppointmentHistory, owned []model.Watch, f ScheduleFilter) (Schedule, error) {
	if !f.Valid() {
		return Schedule{}, watches.ErrInvalid
	}
	// Empty lists encode as [] for clients.
	s := Schedule{WatchCounts: []ScheduleCount{}, Days: []HistoryDay{}}
	versions := make(map[int64]int64, len(owned))
	counts := make(map[int64]int, len(owned))
	unique := make(map[string]bool, len(index))
	for _, w := range owned {
		versions[w.ID] = w.ConfigVersion
	}
	for _, h := range index {
		if _, ok := versions[h.WatchID]; !ok {
			continue
		}
		counts[h.WatchID]++
		unique[h.Fingerprint] = true
		if s.SelectedWatchID == 0 && f.WatchID == 0 {
			s.SelectedWatchID = h.WatchID
		}
	}
	s.TotalUnique = len(unique)
	for _, w := range owned {
		s.WatchCounts = append(s.WatchCounts, ScheduleCount{w.ID, counts[w.ID]})
		if f.WatchID == 0 && s.SelectedWatchID == 0 && w.Status == model.WatchStatusActive {
			s.SelectedWatchID = w.ID
		}
	}
	switch {
	case f.WatchID != 0:
		if _, ok := versions[f.WatchID]; !ok {
			return Schedule{}, watches.ErrNotFound
		}
		s.SelectedWatchID = f.WatchID
	case s.SelectedWatchID == 0 && len(owned) > 0:
		s.SelectedWatchID = owned[0].ID
	}
	s.ConfigVersion = versions[s.SelectedWatchID]

	selected := make([]model.AppointmentHistory, 0, counts[s.SelectedWatchID])
	for _, h := range index {
		if h.WatchID == s.SelectedWatchID {
			selected = append(selected, h)
		}
	}
	s.Doctors, s.Facilities = scheduleOptions(selected)

	doctors, facilities := map[int]bool{}, map[int]bool{}
	s.visible = make(map[int64]*model.AppointmentHistory)
	// Options need every row. Now compact the snapshot in place for paging.
	matched := selected[:0]
	for _, h := range selected {
		if !f.matchesBeforeDay(h) {
			continue
		}
		day := h.DateTime.In(model.Location()).Format(time.DateOnly)
		if len(s.Days) == 0 || s.Days[len(s.Days)-1].Date != day {
			s.Days = append(s.Days, HistoryDay{Date: day})
		}
		s.Days[len(s.Days)-1].Count++
		if f.Day == "" || f.Day == day {
			matched = append(matched, h)
			s.visible[h.ID] = &matched[len(matched)-1]
			doctors[h.DoctorID], facilities[h.FacilityID] = true, true
		}
	}
	s.Entries = scheduleOrder(matched)
	s.Matched = ScheduleMatched{len(matched), len(s.Days), len(doctors), len(facilities)}
	if f.Day != "" {
		s.Matched.Days = min(1, len(matched))
	}
	return s, nil
}

// scheduleOptions lists every doctor and facility of the watch. An ID of zero
// stays unnamed so the client labels it as missing.
func scheduleOptions(rows []model.AppointmentHistory) ([]ScheduleDoctor, []ScheduleFacility) {
	doctorAt, facilityAt := map[int]int{}, map[int]int{}
	doctors, facilities := []ScheduleDoctor{}, []ScheduleFacility{}
	for _, h := range rows {
		if _, ok := doctorAt[h.DoctorID]; !ok {
			doctorAt[h.DoctorID] = len(doctors)
			doctors = append(doctors, ScheduleDoctor{ID: h.DoctorID})
		}
		if d := &doctors[doctorAt[h.DoctorID]]; d.ID != 0 && d.Name == "" {
			d.Name = h.DoctorName
		}
		i, ok := facilityAt[h.FacilityID]
		if !ok {
			i = len(facilities)
			facilityAt[h.FacilityID] = i
			facilities = append(facilities, ScheduleFacility{ID: h.FacilityID, Address: h.Address})
		}
		f := &facilities[i]
		if f.ID != 0 && f.Name == "" {
			f.Name = h.FacilityName
		}
		if f.Address != h.Address {
			f.Address = ""
		}
	}
	for i := range facilities {
		if facilities[i].ID == 0 {
			facilities[i].Address = ""
		}
	}
	missingLast := func(a, b int) int {
		return cmp.Compare(min(1, b), min(1, a)) // zero IDs sort after named entries
	}
	slices.SortStableFunc(doctors, func(a, b ScheduleDoctor) int {
		return cmp.Or(missingLast(a.ID, b.ID), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	slices.SortStableFunc(facilities, func(a, b ScheduleFacility) int {
		return cmp.Or(missingLast(a.ID, b.ID), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Address, b.Address), cmp.Compare(a.ID, b.ID))
	})
	return doctors, facilities
}

// scheduleOrder reads day, then doctor and address group by first time, then
// time. Rows without a doctor or facility ID are never merged by text.
func scheduleOrder(rows []model.AppointmentHistory) []ScheduleEntry {
	type groupKey struct {
		doctor, facility int
		address          string
		slot             int64
	}
	entries := make([]ScheduleEntry, 0, len(rows))
	for start := 0; start < len(rows); {
		day := rows[start].DateTime.In(model.Location()).Format(time.DateOnly)
		end := start
		for end < len(rows) && rows[end].DateTime.In(model.Location()).Format(time.DateOnly) == day {
			end++
		}
		at := map[groupKey]int{}
		var groups [][]int64
		for _, h := range rows[start:end] {
			key := groupKey{h.DoctorID, h.FacilityID, h.Address, 0}
			if h.DoctorID == 0 || h.FacilityID == 0 {
				key.slot = h.ID
			}
			i, ok := at[key]
			if !ok {
				i = len(groups)
				at[key] = i
				groups = append(groups, nil)
			}
			groups[i] = append(groups[i], h.ID)
		}
		for _, group := range groups {
			for _, id := range group {
				entries = append(entries, ScheduleEntry{id, day})
			}
		}
		start = end
	}
	return entries
}

// Page intersects the initial order with this request’s filtered snapshot.
// Scan past withdrawn slots even at the boundary, so More implies at least
// one remaining match. A new slot enters the list only on a fresh first page.
func (s Schedule) Page(entries []ScheduleEntry, offset int) ([]model.AppointmentHistory, int) {
	var page []model.AppointmentHistory
	days := make(map[string]bool)
	for ; offset < len(entries); offset++ {
		entry := entries[offset]
		row := s.visible[entry.ID]
		if row == nil || row.DateTime.In(model.Location()).Format(time.DateOnly) != entry.Day {
			continue
		}
		if len(page) == SchedulePageSlots || !days[entry.Day] && len(days) == SchedulePageDays {
			break
		}
		days[entry.Day] = true
		page = append(page, *row)
	}
	redactHistory(page)
	return page, offset
}
