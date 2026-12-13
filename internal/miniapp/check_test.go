package miniapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/internal/luxmed"
	"github.com/maksimsurmach/luxmed-watcher/internal/scheduler"
	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/internal/viewer"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
)

type checkPortal struct {
	portal.Client
	calls   int
	partial bool
}

func (p *checkPortal) Authenticate(context.Context, portal.Credentials) error { return nil }
func (p *checkPortal) SearchAppointments(context.Context, model.Watch) (portal.SearchResult, error) {
	p.calls++
	var err error
	if p.partial {
		err = portal.ErrPartialResults
	}
	return portal.SearchResult{Checked: true, Appointments: []model.Appointment{{Fingerprint: "fixture", DateTime: time.Now().Add(48 * time.Hour)}}}, err
}

func TestDashboardManualCheck(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%v", partial), func(t *testing.T) {
			ctx := t.Context()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "check.sqlite"))
			must(err)
			defer db.Close()
			user, err := db.UpsertTelegramUser(ctx, model.User{Status: model.UserStatusActive, TelegramUserID: 10})
			must(err)
			other, err := db.UpsertTelegramUser(ctx, model.User{Status: model.UserStatusActive, TelegramUserID: 11})
			must(err)
			key, err := security.NewCryptor(make([]byte, 32))
			must(err)
			runner := scheduler.NewRunner(db, key, nil, time.Minute, time.Hour, false)
			client := &checkPortal{partial: partial}
			runner.UsePortal(func(bool) portal.Client { return client })
			must(runner.SaveCredentials(ctx, user, portal.Credentials{Login: "test", Password: "fixture"}))
			create := func(owner int64) int64 {
				id, err := db.CreateWatch(ctx, model.Watch{UserID: owner, CityID: 1, ServiceID: 2, NextDays: 4, CheckIntervalSeconds: 300})
				must(err)
				return id
			}
			id, foreign := create(user.ID), create(other.ID)
			w, err := db.Watch(ctx, id)
			must(err)
			d := &dashboard{db: db, personal: db, runner: runner, sessions: newSessions(), browsers: viewer.Profiles{10: &luxmed.Browser{}}}
			handler := d.handler()
			token := d.sessions.issue(10, time.Now())
			request := func(id, version int64, status int, contains string) {
				t.Helper()
				body := fmt.Sprintf(`{"ID":%d,"ConfigVersion":%d}`, id, version)
				req := httptest.NewRequest(http.MethodPost, dashboardPrefix+"check", strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+token)
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, req)
				if res.Code != status || !strings.Contains(res.Body.String(), contains) {
					t.Fatalf("got %d %q expected %d containing %q", res.Code, res.Body.String(), status, contains)
				}
			}
			request(foreign, 0, http.StatusNotFound, "")
			request(id, 0, http.StatusPreconditionRequired, "")
			request(id, w.ConfigVersion+1, http.StatusPreconditionFailed, "")
			stale := w
			stale.ConfigVersion++
			if _, err := runner.ManualCheck(ctx, stale); !errors.Is(err, model.ErrWatchChanged) {
				t.Fatalf("runner lost version check: %v", err)
			}
			request(id, w.ConfigVersion, http.StatusOK, fmt.Sprintf(`"Count":1,"Partial":%v`, partial))
			request(id, w.ConfigVersion, http.StatusTooManyRequests, "cooldown")
			if client.calls != 1 {
				t.Fatalf("provider calls: %d", client.calls)
			}
		})
	}
}
