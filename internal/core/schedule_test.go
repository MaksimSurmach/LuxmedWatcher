package core

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

func scheduleRow(id, watch int64, fingerprint, warsaw string, doctor, facility int, address string) model.AppointmentHistory {
	at, err := time.ParseInLocation("2006-01-02 15:04", warsaw, model.Location())
	if err != nil {
		panic(err)
	}
	h := model.AppointmentHistory{ID: id, WatchID: watch}
	h.Fingerprint, h.DateTime, h.Address = fingerprint, at.UTC(), address
	h.DoctorID, h.FacilityID = doctor, facility
	if doctor != 0 {
		h.DoctorName = "Doctor " + string(rune('A'+doctor))
	}
	if facility != 0 {
		h.FacilityName = "Clinic " + string(rune('A'+facility))
	}
	return h
}

func ownedWatches(statuses ...model.WatchStatus) []model.Watch {
	var owned []model.Watch
	for i, status := range statuses {
		owned = append(owned, model.Watch{ID: int64(i + 1), Status: status, ConfigVersion: int64(10 + i)})
	}
	return owned
}

func entryIDs(entries []ScheduleEntry) []int64 {
	var ids []int64
	for _, e := range entries {
		ids = append(ids, e.ID)
	}
	return ids
}

func ptr(v int) *int { return &v }

func TestBuildScheduleSelectsOwnedWatch(t *testing.T) {
	active, paused := model.WatchStatusActive, model.WatchStatusPaused
	later := scheduleRow(1, 2, "a", "2027-01-05 09:00", 1, 1, "x")
	earliest := scheduleRow(2, 3, "b", "2027-01-04 09:00", 1, 1, "x")
	for _, tc := range []struct {
		name   string
		owned  []model.Watch
		index  []model.AppointmentHistory
		filter ScheduleFilter
		want   int64
	}{
		{"no watches", nil, nil, ScheduleFilter{}, 0},
		{"earliest time", ownedWatches(paused, active, active), []model.AppointmentHistory{earliest, later}, ScheduleFilter{}, 3},
		{"first active without slots", ownedWatches(paused, active, active), nil, ScheduleFilter{}, 2},
		{"first watch when none run", ownedWatches(paused, paused), nil, ScheduleFilter{}, 1},
		{"explicit empty watch", ownedWatches(active, active, active), []model.AppointmentHistory{earliest}, ScheduleFilter{WatchID: 1}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := BuildSchedule(tc.index, tc.owned, tc.filter)
			if err != nil || s.SelectedWatchID != tc.want {
				t.Fatalf("selected = %d, %v, want %d", s.SelectedWatchID, err, tc.want)
			}
			if s.WatchCounts == nil || s.Days == nil || s.Doctors == nil || s.Facilities == nil || s.Entries == nil {
				t.Fatalf("lists must encode as []: %+v", s)
			}
			if tc.want != 0 && s.ConfigVersion != 10+tc.want-1 {
				t.Fatalf("version = %d", s.ConfigVersion)
			}
		})
	}
	// A foreign or unknown ID is indistinguishable, even when the index has rows for it.
	foreign := scheduleRow(3, 99, "c", "2027-01-04 09:00", 1, 1, "x")
	if _, err := BuildSchedule([]model.AppointmentHistory{foreign}, ownedWatches(active), ScheduleFilter{WatchID: 99}); !errors.Is(err, watches.ErrNotFound) {
		t.Fatalf("foreign watch error = %v", err)
	}
	s, err := BuildSchedule([]model.AppointmentHistory{foreign}, ownedWatches(active), ScheduleFilter{})
	if err != nil || s.SelectedWatchID != 1 || s.TotalUnique != 0 || len(s.Entries) != 0 {
		t.Fatalf("foreign rows leaked: %+v, %v", s, err)
	}
	for _, bad := range []ScheduleFilter{{WatchID: -1}, {DoctorID: ptr(-1)}, {FacilityID: ptr(-2)}, {Period: "night"}, {Day: "2027-1-04"}, {Day: "2027-02-30"}} {
		if _, err := BuildSchedule(nil, ownedWatches(active), bad); !errors.Is(err, watches.ErrInvalid) {
			t.Fatalf("filter %+v accepted: %v", bad, err)
		}
	}
}

func TestBuildScheduleCountsOverlapOnce(t *testing.T) {
	index := []model.AppointmentHistory{
		scheduleRow(1, 1, "same", "2027-01-04 09:00", 1, 1, "x"),
		scheduleRow(2, 2, "same", "2027-01-04 09:00", 1, 1, "x"),
		scheduleRow(3, 2, "own", "2027-01-04 10:00", 1, 1, "x"),
	}
	s, err := BuildSchedule(index, ownedWatches(model.WatchStatusActive, model.WatchStatusActive, model.WatchStatusPaused), ScheduleFilter{WatchID: 2})
	if err != nil {
		t.Fatal(err)
	}
	want := []ScheduleCount{{1, 1}, {2, 2}, {3, 0}}
	if s.TotalUnique != 2 || !slices.Equal(s.WatchCounts, want) || s.Matched.Slots != 2 || !slices.Equal(entryIDs(s.Entries), []int64{2, 3}) {
		t.Fatalf("schedule = %+v", s)
	}
}

func TestBuildScheduleFiltersInWarsawTime(t *testing.T) {
	index := []model.AppointmentHistory{
		scheduleRow(1, 1, "1", "2026-03-29 11:59", 1, 1, "x"), // spring forward
		scheduleRow(2, 1, "2", "2026-03-29 12:00", 2, 1, "x"), // pm starts
		scheduleRow(3, 1, "3", "2026-03-29 16:59", 0, 1, "x"), // missing doctor
		scheduleRow(4, 1, "4", "2026-03-29 17:00", 1, 2, "y"), // eve starts
		scheduleRow(5, 1, "5", "2026-03-29 23:30", 1, 1, "x"), // still the 29th in Warsaw
		scheduleRow(6, 1, "6", "2026-10-25 00:30", 1, 1, "x"), // fall back
		scheduleRow(7, 1, "7", "2026-12-31 23:30", 2, 0, ""),  // missing facility
		scheduleRow(8, 1, "8", "2027-01-01 00:10", 1, 1, "x"), // new year
		scheduleRow(9, 2, "9", "2026-03-29 10:00", 1, 1, "x"), // other watch
	}
	owned := ownedWatches(model.WatchStatusActive, model.WatchStatusActive)
	days := func(s Schedule) []HistoryDay { return s.Days }
	for _, tc := range []struct {
		name    string
		filter  ScheduleFilter
		ids     []int64
		days    []HistoryDay
		matched ScheduleMatched
	}{
		// Row 5 joins the first doctor and address group of its day.
		{"all", ScheduleFilter{WatchID: 1, Period: "all"}, []int64{1, 5, 2, 3, 4, 6, 7, 8},
			[]HistoryDay{{"2026-03-29", 5}, {"2026-10-25", 1}, {"2026-12-31", 1}, {"2027-01-01", 1}}, ScheduleMatched{8, 4, 3, 3}},
		{"morning", ScheduleFilter{WatchID: 1, Period: "am"}, []int64{1, 6, 8},
			[]HistoryDay{{"2026-03-29", 1}, {"2026-10-25", 1}, {"2027-01-01", 1}}, ScheduleMatched{3, 3, 1, 1}},
		{"afternoon", ScheduleFilter{WatchID: 1, Period: "pm"}, []int64{2, 3},
			[]HistoryDay{{"2026-03-29", 2}}, ScheduleMatched{2, 1, 2, 1}},
		{"evening", ScheduleFilter{WatchID: 1, Period: "eve"}, []int64{4, 5, 7},
			[]HistoryDay{{"2026-03-29", 2}, {"2026-12-31", 1}}, ScheduleMatched{3, 2, 2, 3}},
		{"missing doctor", ScheduleFilter{WatchID: 1, DoctorID: ptr(0)}, []int64{3},
			[]HistoryDay{{"2026-03-29", 1}}, ScheduleMatched{1, 1, 1, 1}},
		{"missing facility", ScheduleFilter{WatchID: 1, FacilityID: ptr(0)}, []int64{7},
			[]HistoryDay{{"2026-12-31", 1}}, ScheduleMatched{1, 1, 1, 1}},
		// Day choices apply the other filters but not the day itself.
		{"doctor and day", ScheduleFilter{WatchID: 1, DoctorID: ptr(1), Day: "2026-03-29"}, []int64{1, 5, 4},
			[]HistoryDay{{"2026-03-29", 3}, {"2026-10-25", 1}, {"2027-01-01", 1}}, ScheduleMatched{3, 1, 1, 2}},
		{"empty chosen day stays empty", ScheduleFilter{WatchID: 1, Day: "2026-03-30"}, nil,
			[]HistoryDay{{"2026-03-29", 5}, {"2026-10-25", 1}, {"2026-12-31", 1}, {"2027-01-01", 1}}, ScheduleMatched{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := BuildSchedule(index, owned, tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			if got := entryIDs(s.Entries); !slices.Equal(got, tc.ids) {
				t.Fatalf("ids = %v, want %v", got, tc.ids)
			}
			for _, id := range tc.ids {
				if h := s.visible[id]; h == nil || h.ID != id {
					t.Fatalf("filtered slot %d no longer points to its own row", id)
				}
			}
			if !slices.Equal(days(s), tc.days) || s.Matched != tc.matched {
				t.Fatalf("days = %v matched = %+v, want %v %+v", s.Days, s.Matched, tc.days, tc.matched)
			}
			// Options and per-search counts ignore the temporary filters.
			if len(s.Doctors) != 3 || len(s.Facilities) != 3 || s.WatchCounts[0].Count != 8 || s.TotalUnique != 9 {
				t.Fatalf("unfiltered context changed: %+v", s)
			}
		})
	}
}

func TestBuildScheduleGroupsDoctorAndAddressWithoutMergingByText(t *testing.T) {
	unnamed := scheduleRow(6, 1, "6", "2027-01-04 09:45", 0, 1, "x")
	unnamed.DoctorName = "Same text"
	unnamedTwin := scheduleRow(7, 1, "7", "2027-01-04 10:15", 0, 1, "x")
	unnamedTwin.DoctorName = "Same text"
	index := []model.AppointmentHistory{
		scheduleRow(1, 1, "1", "2027-01-04 09:00", 1, 1, "Street 1"),
		scheduleRow(2, 1, "2", "2027-01-04 09:30", 2, 1, "Street 1"), // second doctor, same address
		unnamed,
		scheduleRow(3, 1, "3", "2027-01-04 10:00", 1, 1, "Street 1"),
		scheduleRow(4, 1, "4", "2027-01-04 10:05", 1, 1, "Street 2"), // same facility, other address
		unnamedTwin,
		scheduleRow(5, 1, "5", "2027-01-05 08:00", 2, 1, "Street 1"),
	}
	s, err := BuildSchedule(index, ownedWatches(model.WatchStatusActive), ScheduleFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := entryIDs(s.Entries), []int64{1, 3, 2, 6, 4, 7, 5}; !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	wantDoctors := []ScheduleDoctor{{1, "Doctor B"}, {2, "Doctor C"}, {0, ""}}
	wantFacilities := []ScheduleFacility{{ID: 1, Name: "Clinic B"}}
	if !slices.Equal(s.Doctors, wantDoctors) || !slices.Equal(s.Facilities, wantFacilities) {
		t.Fatalf("options = %+v %+v", s.Doctors, s.Facilities)
	}
	single, _ := BuildSchedule(index[:2], ownedWatches(model.WatchStatusActive), ScheduleFilter{})
	if !slices.Equal(single.Facilities, []ScheduleFacility{{1, "Clinic B", "Street 1"}}) {
		t.Fatalf("consistent address dropped: %+v", single.Facilities)
	}
}

func scheduleEntries(perDay ...int) []ScheduleEntry {
	var entries []ScheduleEntry
	for day, n := range perDay {
		for range n {
			entries = append(entries, ScheduleEntry{int64(len(entries) + 1), time.Date(2027, 1, 1+day, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)})
		}
	}
	return entries
}

func TestSchedulePageBoundsSlotsAndDays(t *testing.T) {
	page := func(hidden map[int64]bool, entries []ScheduleEntry, offset int) ([]int64, int) {
		t.Helper()
		s := Schedule{visible: map[int64]*model.AppointmentHistory{}}
		for _, e := range entries {
			if !hidden[e.ID] {
				at, _ := time.Parse(time.DateOnly, e.Day)
				s.visible[e.ID] = &model.AppointmentHistory{ID: e.ID, Appointment: model.Appointment{DateTime: at, RawPayload: "secret", BookingURL: "u"}}
			}
		}
		rows, next := s.Page(entries, offset)
		var ids []int64
		for _, row := range rows {
			if row.RawPayload != "" || row.BookingURL != "" {
				t.Fatalf("page carries provider data: %+v", row)
			}
			ids = append(ids, row.ID)
		}
		return ids, next
	}
	// More than a page within one day continues on the same day.
	busy := scheduleEntries(30, 2)
	ids, next := page(nil, busy, 0)
	if len(ids) != 24 || next != 24 {
		t.Fatalf("first page = %v, next %d", ids, next)
	}
	ids, next = page(nil, busy, next)
	if !slices.Equal(ids, []int64{25, 26, 27, 28, 29, 30, 31, 32}) || next != len(busy) {
		t.Fatalf("continuation = %v, next %d", ids, next)
	}
	// At most three days per page.
	sparse := scheduleEntries(2, 2, 2, 2, 2)
	ids, next = page(nil, sparse, 0)
	if !slices.Equal(ids, []int64{1, 2, 3, 4, 5, 6}) || next != 6 {
		t.Fatalf("three-day page = %v, next %d", ids, next)
	}
	// Vanished rows are skipped without a false empty page or a fourth day.
	gone := map[int64]bool{1: true, 2: true, 5: true}
	ids, next = page(gone, sparse, 0)
	if !slices.Equal(ids, []int64{3, 4, 6, 7, 8}) || next != 8 {
		t.Fatalf("page after withdrawals = %v, next %d", ids, next)
	}
	empty := map[int64]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true}
	ids, next = page(empty, sparse, 0)
	if !slices.Equal(ids, []int64{7, 8, 9, 10}) || next != 10 {
		t.Fatalf("page after empty days = %v, next %d", ids, next)
	}
	if ids, next := page(map[int64]bool{7: true, 8: true, 9: true, 10: true}, sparse, 0); len(ids) != 6 || next != len(sparse) {
		t.Fatalf("empty tail advertised: %v, %d", ids, next)
	}
	if ids, next := page(nil, nil, 0); ids != nil || next != 0 {
		t.Fatalf("empty schedule = %v, %d", ids, next)
	}
}

func TestScheduleScopeSeparatesFiltersAndVersions(t *testing.T) {
	base := ScheduleFilter{WatchID: 1}
	scopes := map[string]bool{
		base.Scope(1): true,
		base.Scope(2): true,
		ScheduleFilter{WatchID: 1, DoctorID: ptr(0)}.Scope(1):   true,
		ScheduleFilter{WatchID: 1, FacilityID: ptr(0)}.Scope(1): true,
		ScheduleFilter{WatchID: 1, Period: "am"}.Scope(1):       true,
		ScheduleFilter{WatchID: 1, Day: "2027-01-01"}.Scope(1):  true,
		ScheduleFilter{WatchID: 2}.Scope(1):                     true,
	}
	if len(scopes) != 7 || base.Scope(1) != (ScheduleFilter{WatchID: 1, Period: "all"}).Scope(1) {
		t.Fatalf("scopes collide: %v", scopes)
	}
}

func BenchmarkBuildSchedule(b *testing.B) {
	owned := ownedWatches(model.WatchStatusActive)
	rows := make([]model.AppointmentHistory, 1000)
	start := time.Date(2027, 1, 4, 8, 0, 0, 0, model.Location())
	for i := range rows {
		h := &rows[i]
		h.WatchID, h.ID = 1, int64(i+1)
		h.DoctorID, h.FacilityID = i%20+1, i%3+1
		h.DateTime = start.Add(time.Duration(i) * time.Minute * 15)
		h.Fingerprint = h.DateTime.String()
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := BuildSchedule(rows, owned, ScheduleFilter{}); err != nil {
			b.Fatal(err)
		}
	}
}
