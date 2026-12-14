package miniapp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/internal/core"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

type schedulePage struct {
	AsOf            string
	SelectedWatchID int64
	ConfigVersion   int64
	Revision        string
	TotalUnique     int
	WatchCounts     []core.ScheduleCount
	Matched         core.ScheduleMatched
	Days            []historyDay
	Doctors         []core.ScheduleDoctor
	Facilities      []core.ScheduleFacility
	Slots           []map[string]any
	More            bool
	Next            *dashboardHistoryCursor
}

func TestDashboardScheduleScopesOwnerFiltersAndCursor(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "schedule.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	addUser := func(id int64) domain.User {
		t.Helper()
		u, err := db.UpsertTelegramUser(ctx, domain.User{TelegramUserID: id, Status: domain.UserStatusActive, Locale: "pl"})
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	owner, other, empty := addUser(24), addUser(42), addUser(67)
	addWatch := func(u domain.User) int64 {
		t.Helper()
		id, err := db.CreateWatch(ctx, domain.Watch{UserID: u.ID, CityID: 1, ServiceID: 2})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	busy, overlap, foreign := addWatch(owner), addWatch(owner), addWatch(other)
	tomorrow := time.Now().In(model.Location()).AddDate(0, 0, 1)
	start := time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 8, 0, 0, 0, model.Location())
	put := func(w int64, fp string, at time.Time) {
		t.Helper()
		_, _, err := db.UpsertAppointmentHistory(ctx, w, domain.Appointment{
			Fingerprint: fp, DateTime: at, DoctorID: 5, DoctorName: "Doctor", FacilityID: 6, FacilityName: "Clinic",
			Address: "Street 1", ServiceName: "Cardiology", BookingURL: "https://portal.example/secret", RawPayload: `{"token":"secret"}`,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	fill := func() {
		t.Helper()
		// 26 morning slots on one day exceed a page without changing the day.
		for i := range 26 {
			put(busy, fmt.Sprint("slot-", i), start.Add(time.Duration(i)*5*time.Minute))
		}
	}
	fill()
	put(overlap, "slot-0", start)
	put(foreign, "foreign", start.Add(-time.Minute))

	const origin = "https://app.example"
	d := &dashboard{db: db, personal: db, sessions: newSessions(), cfg: DashboardConfig{Origin: origin},
		browsers: viewer.Profiles{owner.TelegramUserID: &luxmed.Browser{}, other.TelegramUserID: &luxmed.Browser{}, empty.TelegramUserID: &luxmed.Browser{}}}
	handler := d.handler()
	request := func(u domain.User, body string, want int) schedulePage {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, dashboardPrefix+"schedule", strings.NewReader(body))
		req.Header.Set("Origin", origin)
		req.Header.Set("Authorization", "Bearer "+d.sessions.issue(u.TelegramUserID, time.Now()))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("schedule %s = %d, want %d: %s", body, res.Code, want, res.Body)
		}
		var page schedulePage
		if want == http.StatusOK {
			if strings.Contains(res.Body.String(), "secret") || strings.Contains(res.Body.String(), "Fingerprint") {
				t.Fatalf("schedule leaked provider data: %s", res.Body)
			}
			if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			if _, err := time.Parse(time.RFC3339, page.AsOf); err != nil {
				t.Fatalf("AsOf = %q", page.AsOf)
			}
		}
		return page
	}
	cursor := func(p schedulePage) string {
		t.Helper()
		if p.Next == nil {
			t.Fatalf("missing cursor: %+v", p)
		}
		raw, _ := json.Marshal(p.Next)
		return string(raw)
	}

	// No watches: an empty, well-formed answer.
	if p := request(empty, `{}`, http.StatusOK); p.SelectedWatchID != 0 || p.TotalUnique != 0 || p.Slots == nil || p.WatchCounts == nil || p.More {
		t.Fatalf("empty account = %+v", p)
	}
	// Another user's watch and an unknown watch are the same 404.
	request(owner, fmt.Sprintf(`{"WatchID":%d}`, foreign), http.StatusNotFound)
	request(owner, `{"WatchID":999999}`, http.StatusNotFound)
	if p := request(other, `{}`, http.StatusOK); p.SelectedWatchID != foreign || p.TotalUnique != 1 || len(p.Slots) != 1 {
		t.Fatalf("other owner = %+v", p)
	}
	for _, body := range []string{`{"Period":"night"}`, `{"Day":"tomorrow"}`, `{"DoctorID":"5"}`, `{"DoctorID":-1}`, `{"WatchID":-1}`,
		`{"After":{"View":"x","Offset":1}}`, fmt.Sprintf(`{"WatchID":%d,"After":{"View":"","Offset":1}}`, busy),
		fmt.Sprintf(`{"WatchID":%d,"After":{"View":"x","Offset":0}}`, busy)} {
		request(owner, body, http.StatusBadRequest)
	}

	// The earliest slot is shared, so the lower ID wins the default and totals stay unique.
	first := request(owner, `{}`, http.StatusOK)
	if first.ConfigVersion != 1 || first.Revision == "" || first.SelectedWatchID != busy || first.TotalUnique != 26 || len(first.WatchCounts) != 2 ||
		first.Matched != (core.ScheduleMatched{Slots: 26, Days: 1, Doctors: 1, Facilities: 1}) ||
		len(first.Days) != 1 || first.Days[0].Count != 26 || len(first.Slots) != 24 || !first.More {
		t.Fatalf("first page = %+v", first)
	}
	for _, c := range first.WatchCounts {
		if want := map[int64]int{busy: 26, overlap: 1}[c.WatchID]; c.Count != want {
			t.Fatalf("watch counts = %+v", first.WatchCounts)
		}
	}
	slot := first.Slots[0]
	if slot["Doctor"] != "Doctor" || slot["Address"] != "Street 1" || slot["Service"] != "Cardiology" || slot["WatchID"] != float64(busy) {
		t.Fatalf("slot = %+v", slot)
	}
	if p := request(owner, fmt.Sprintf(`{"WatchID":%d}`, overlap), http.StatusOK); p.TotalUnique != 26 || len(p.Slots) != 1 || p.More {
		t.Fatalf("overlapping watch = %+v", p)
	}

	same := fmt.Sprintf(`{"WatchID":%d,"After":%s}`, busy, cursor(first))
	second := request(owner, same, http.StatusOK)
	if second.Revision != first.Revision || len(second.Slots) != 2 || second.More || second.Slots[0]["ID"] == first.Slots[23]["ID"] {
		t.Fatalf("continuation = %+v", second)
	}
	// The cursor belongs to the owner, the filters and the watch version.
	request(other, same, http.StatusNotFound)
	request(owner, fmt.Sprintf(`{"WatchID":%d,"Period":"am","After":%s}`, busy, cursor(first)), http.StatusNotFound)
	request(owner, fmt.Sprintf(`{"WatchID":%d,"After":%s}`, overlap, cursor(first)), http.StatusNotFound)
	request(owner, fmt.Sprintf(`{"WatchID":%d,"After":{"View":"unknown","Offset":24}}`, busy), http.StatusNotFound)
	request(owner, fmt.Sprintf(`{"WatchID":%d,"After":{"View":%q,"Offset":26}}`, busy, first.Next.View), http.StatusNotFound)

	filtered := request(owner, fmt.Sprintf(`{"WatchID":%d,"Period":"pm"}`, busy), http.StatusOK)
	if filtered.Matched.Slots != 0 || len(filtered.Slots) != 0 || len(filtered.Days) != 0 || len(filtered.Doctors) != 1 || filtered.WatchCounts == nil {
		t.Fatalf("afternoon filter = %+v", filtered)
	}
	if p := request(owner, fmt.Sprintf(`{"WatchID":%d,"DoctorID":0}`, busy), http.StatusOK); p.Matched.Slots != 0 || p.Doctors[0].ID != 5 {
		t.Fatalf("missing doctor filter = %+v", p)
	}

	// Withdrawing the rest cannot advertise a blank page. A new matching time
	// appears only on a fresh page, never at the end of the earlier snapshot.
	for _, slot := range second.Slots {
		if err := db.HideAppointmentHistory(ctx, owner.ID, int64(slot["ID"].(float64))); err != nil {
			t.Fatal(err)
		}
	}
	put(busy, "new", start.Add(3*time.Hour))
	request(owner, same, http.StatusNotFound)
	fresh := request(owner, fmt.Sprintf(`{"WatchID":%d}`, busy), http.StatusOK)
	if fresh.Revision == first.Revision || fresh.Matched.Slots != 25 || !fresh.More {
		t.Fatalf("unexpected refreshed schedule: %+v", fresh.Matched)
	}
	same = fmt.Sprintf(`{"WatchID":%d,"After":%s}`, busy, cursor(fresh))
	// A new watch version invalidates the cursor even when the rows return.
	if err := db.SetUserWatchStatus(ctx, owner.ID, busy, domain.WatchStatusPaused); err != nil {
		t.Fatal(err)
	}
	if err := db.SetUserWatchStatus(ctx, owner.ID, busy, domain.WatchStatusActive); err != nil {
		t.Fatal(err)
	}
	fill()
	request(owner, same, http.StatusNotFound)
}

func TestControlHasNoSchedule(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "control.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	handler := Control(DashboardConfig{}, db, nil, 1, strings.Repeat("k", 64), nil)
	for _, path := range []string{dashboardPrefix + "schedule", "/v1/schedule"} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}")))
		if res.Code != http.StatusNotFound {
			t.Fatalf("Control %s = %d", path, res.Code)
		}
	}
}
