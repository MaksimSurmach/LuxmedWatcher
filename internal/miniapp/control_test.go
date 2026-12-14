package miniapp

import (
	"context"
	"database/sql"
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
	"github.com/maksimsurmach/luxmed-watcher/internal/scheduler"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
)

func TestControlScopesReadsAndChangesToAssignedUser(t *testing.T) {
	for _, mode := range []string{"telegram", "issuer+subject"} {
		t.Run(mode, func(t *testing.T) { testControlScope(t, mode == "issuer+subject") })
	}
}

func testControlScope(t *testing.T, bySubject bool) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "control.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	addUser := func(id int64, status domain.UserStatus) domain.User {
		t.Helper()
		user, err := db.UpsertTelegramUser(ctx, domain.User{TelegramUserID: id, Status: status, Locale: "pl"})
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	cfg := DashboardConfig{MinimumInterval: 2 * time.Minute}
	var owner domain.User
	var lookups int
	var revoked bool
	if bySubject {
		// The same decimal value identifies someone else on Telegram.
		owner, err = db.ProvisionIdentity(ctx, "site", "20", 10, "pl")
		if err != nil {
			t.Fatal(err)
		}
		cfg.ControlUser = func(ctx context.Context) (domain.User, error) {
			lookups++
			if revoked {
				return domain.User{}, sql.ErrNoRows
			}
			return db.ResolveIdentity(ctx, "site", "20")
		}
	} else {
		owner = addUser(10, domain.UserStatusActive)
	}
	other := addUser(20, domain.UserStatusActive)
	blocked := addUser(30, domain.UserStatusBlocked)
	city := domain.City{ID: 1, Name: "Warszawa"}
	if err := db.UpsertCities(ctx, []domain.City{city}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertProcedures(ctx, city, []domain.Procedure{{ID: 2, Name: "Konsultacja dermatologiczna"}}); err != nil {
		t.Fatal(err)
	}
	createWatch := func(user domain.User, name string) int64 {
		t.Helper()
		id, err := db.CreateWatch(ctx, domain.Watch{UserID: user.ID, CityID: 1, ServiceID: 2, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	ownID, otherID := createWatch(owner, "owner-watch"), createWatch(other, "other-watch")
	key := strings.Repeat("9a", 32)
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/session" {
			t.Errorf("unexpected portal call %s", r.URL.Path)
		}
	}))
	t.Cleanup(worker.Close)
	browser, err := luxmed.NewBrowser(worker.URL, "http://localhost:18769")
	if err != nil {
		t.Fatal(err)
	}
	workers := map[int64]*luxmed.Browser{10: browser, 20: &luxmed.Browser{}, 30: &luxmed.Browser{}}
	runner := scheduler.NewRunner(db, nil, nil, 0, 0, false)
	runner.UseBrowsers(portal.Profiles(workers))
	browsers := viewer.Launchers(workers)
	// Restrict the fixture to the same capabilities as a control-only adapter.
	controlDB := struct{ ControlStore }{db}
	handler := Control(cfg, controlDB, browsers, owner.TelegramUserID, key, runner)
	req := func(method, path, token, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d", method, path, w.Code, want)
		}
		return w.Body.String()
	}
	req("GET", "/v1/workspace", "", "", http.StatusUnauthorized)
	req("GET", "/v1/workspace", strings.Repeat("6b", 32), "", http.StatusUnauthorized)
	handlerForOwner := handler
	if bySubject {
		handler = Control(cfg, controlDB, browsers, other.TelegramUserID, key, runner)
		req("GET", "/v1/workspace", key, "", http.StatusUnauthorized)
		if lookups != 0 {
			t.Fatal("looked up identity before authenticating a unique assignment")
		}
		handler = Control(cfg, controlDB, nil, 0, key, runner)
		req("GET", "/v1/workspace", key, "", http.StatusForbidden)
		blockedCfg := cfg
		blockedCfg.ControlUser = func(context.Context) (domain.User, error) { return blocked, nil }
		handler = Control(blockedCfg, controlDB, browsers, 0, key, runner)
	} else {
		handler = Control(cfg, controlDB, browsers, blocked.TelegramUserID, key, runner)
	}
	req("GET", "/v1/workspace", key, "", http.StatusForbidden)
	handler = handlerForOwner
	view := req("GET", "/v1/workspace", key, "", http.StatusOK)
	if !strings.Contains(view, "owner-watch") || strings.Contains(view, "other-watch") {
		t.Fatal("workspace scope is incorrect")
	}
	for _, field := range []string{"Bookings", "HasCredentials", "CredentialRevision", "Ratings", "ReconnectEpisodeID", "AvailableSlots"} {
		if strings.Contains(view, `"`+field+`":`) {
			t.Errorf("configuration workspace exposed %s", field)
		}
	}
	req("POST", "/v1/preferences", key, `{"Locale":"uk","CityID":1,"Ratings":{"Enabled":true,"ZnanyLekarz":true}}`, http.StatusForbidden)
	req("POST", "/v1/preferences", key, `{"Locale":"uk","CityID":1}`, http.StatusNoContent)
	req("POST", "/v1/searches", key, `{"CityID":1,"ServiceID":2,"NextDays":7,"CheckMinutes":1}`, http.StatusBadRequest)
	req("POST", "/v1/searches", key, `{"CityID":1,"ServiceID":2,"NextDays":7,"CheckMinutes":5}`, http.StatusNoContent)
	if view := req("GET", "/v1/workspace", key, "", http.StatusOK); !strings.Contains(view, "Konsultacja dermatologiczna") {
		t.Fatal("saved search with the provider procedure name is missing")
	}
	status := func(id int64, value string, want int) {
		t.Helper()
		current, err := db.Watch(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		req("POST", "/v1/searches/status", key, fmt.Sprintf(`{"ID":%d,"Status":%q,"ConfigVersion":%d}`, id, value, current.ConfigVersion), want)
	}
	status(otherID, "paused", http.StatusNotFound)
	status(ownID, "deleted", http.StatusBadRequest)
	status(ownID, "paused", http.StatusNoContent)
	watch, err := db.Watch(ctx, ownID)
	if err != nil || watch.Status != domain.WatchStatusPaused {
		t.Fatalf("paused watch: %v, %v", watch.Status, err)
	}
	status(otherID, "active", http.StatusNotFound)
	status(ownID, "active", http.StatusNoContent)
	watch, err = db.Watch(ctx, ownID)
	if err != nil || watch.Status != domain.WatchStatusActive {
		t.Fatalf("status API did not resume the Chrome watch locally: %v, %v", watch.Status, err)
	}
	user, err := db.UserByID(ctx, owner.ID)
	if err != nil || user.Locale != "uk" || user.PreferredCityID == nil || *user.PreferredCityID != 1 {
		t.Fatalf("updated preferences: %+v, %v", user, err)
	}
	req("POST", "/v1/searches", key, `{"CityID":1,"ServiceID":2,"NextDays":7,"CheckMinutes":5,"AutoBook":true}`, http.StatusPreconditionRequired)
	if err := db.SetWatchAutoBook(ctx, owner.ID, ownID, watch.ConfigVersion, true); err != nil {
		t.Fatal(err)
	}
	status(ownID, "paused", http.StatusNoContent)
	status(ownID, "active", http.StatusForbidden)
	armed, err := db.Watch(ctx, ownID)
	if err != nil {
		t.Fatal(err)
	}
	req("POST", "/v1/searches", key, fmt.Sprintf(`{"ID":%d,"ConfigVersion":%d,"CityID":1,"ServiceID":2,"NextDays":7,"CheckMinutes":5}`, ownID, armed.ConfigVersion), http.StatusForbidden)
	req("POST", "/v1/connect", key, "{}", http.StatusNotFound)
	req("POST", "/v1/check", key, "{}", http.StatusNotFound)
	req("POST", "/v1/book", key, "{}", http.StatusNotFound)
	if bySubject {
		revoked = true
		req("GET", "/v1/workspace", key, "", http.StatusForbidden)
		req("POST", "/v1/preferences", key, `{"Locale":"en"}`, http.StatusForbidden)
	}
}
