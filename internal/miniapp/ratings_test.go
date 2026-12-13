package miniapp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/ratings"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
)

func TestRatingsForSelectedDoctorAndAvailableSlots(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	city := domain.City{ID: 1, Name: "Łódź"}
	if err := db.UpsertCities(ctx, []domain.City{city}); err != nil {
		t.Fatal(err)
	}
	user, err := db.UpsertTelegramUser(ctx, domain.User{TelegramUserID: 10, Status: domain.UserStatusActive})
	if err != nil {
		t.Fatal(err)
	}
	id, err := db.CreateWatch(ctx, domain.Watch{UserID: user.ID, CityID: 1, ServiceID: 2, Name: "Test", CheckIntervalSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	slot, _, err := db.UpsertAppointmentHistory(ctx, id, domain.Appointment{DoctorName: "Anna Żuk", DoctorID: 7, ServiceName: "Konsultacja kardiologa", CityID: city.ID, CityName: city.Name, DateTime: time.Now().Add(24 * time.Hour), Fingerprint: "slot"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveDoctorProfile(ctx, "ZnanyLekarz", "anna-zuk", `{"Name":"anna żuk","City":"łódź","Specialty":"kardiolog","Score":4.8,"Reviews":57}`, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	d := &dashboard{db: db, personal: db, cfg: DashboardConfig{Ratings: ratings.New(ctx, db, nil)}, browsers: viewer.Profiles{10: &luxmed.Browser{}}, sessions: newSessions()}
	handler := d.handler()
	request := func(action, body string, status int) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, dashboardPrefix+action, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+d.sessions.issue(10, time.Now()))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: %d %s", action, w.Code, w.Body)
		}
		return w.Body.String()
	}
	const profileURL = "https://www.znanylekarz.pl/profil/anna-zuk"
	if strings.Contains(request("history", "{}", 200), profileURL) {
		t.Fatal("default should be off")
	}
	request("settings", `{"Locale":"pl","CityID":1,"Ratings":{"Enabled":true,"ZnanyLekarz":true}}`, 204)
	const selection = `{"CityID":1,"ServiceID":2,"DoctorID":7}`
	docs := []domain.Doctor{{ID: 7, FirstName: "Anna", LastName: "Żuk"}}
	d.cfg.Ratings.RememberProviders(user.ID+1, 1, domain.Procedure{ID: 2, Name: "Konsultacja kardiologa"}, docs)
	request("doctor-rating", selection, 204)
	d.cfg.Ratings.RememberProviders(user.ID, 1, domain.Procedure{ID: 2, Name: "Konsultacja kardiologa"}, docs)
	request("doctor-rating", `{"CityID":1,"ServiceID":3,"DoctorID":7}`, 204)
	// A second editor for another service must not evict the first.
	d.cfg.Ratings.RememberProviders(user.ID, 1, domain.Procedure{ID: 3, Name: "Konsultacja neurologa"}, []domain.Doctor{{ID: 9, FirstName: "Jan", LastName: "Kowalski"}})
	request("doctor-rating", `{"CityID":1,"ServiceID":3,"DoctorID":7}`, 204)
	if !strings.Contains(request("doctor-rating", selection, 200), profileURL) {
		t.Fatal("missing selected doctor")
	}
	body := fmt.Sprintf(`{"Day":"%s","SlotID":%d}`, slot.DateTime.In(luxmed.Location()).Format(time.DateOnly), slot.ID)
	if got := request("history", body, 200); strings.Count(got, profileURL) != 2 {
		t.Fatalf("slot and deep link: %s", got)
	}
	request("settings", `{"Locale":"pl","CityID":1,"Ratings":{"Enabled":true,"ZnanyLekarz":false}}`, 204)
	request("doctor-rating", selection, 204)
	if strings.Contains(request("history", body, 200), profileURL) {
		t.Fatal("source disabled")
	}
	request("settings", `{"Locale":"pl","CityID":1,"Ratings":{"Enabled":true,"ZnanyLekarz":true}}`, 204)
	docs = append(docs, domain.Doctor{ID: 8, FirstName: "Anna", LastName: "Żuk"})
	d.cfg.Ratings.RememberProviders(user.ID, 1, domain.Procedure{ID: 2, Name: "Konsultacja kardiologa"}, docs)
	if got := request("doctor-rating", selection, 200); strings.Contains(got, profileURL) || strings.Contains(request("history", body, 200), profileURL) {
		t.Fatal("namesakes shared a profile")
	}
}
