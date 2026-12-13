package watcher_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

type directoryPortal struct{ catalogPortal }

func (*directoryPortal) GetServices(context.Context) ([]model.Service, error) {
	return []model.Service{{ID: 2, Name: "Konsultacja dermatologiczna"}, {ID: 3, Name: "Konsultacja okulistyczna"}}, nil
}

func (*directoryPortal) GetReferredProcedures(context.Context) ([]model.Procedure, error) {
	return []model.Procedure{{ID: 2, Name: "private referral"}, {ID: 999, Name: "unknown private referral"}}, nil
}

func TestProcedureDirectoryUsesCanonicalLabelsAndUserLocale(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "directory.sqlite"))
	must(err)
	defer db.Close()
	_, err = db.ProvisionIdentity(ctx, "site", "owner", 901, "be")
	must(err)
	e, err := watcher.Open(ctx, db, watcher.Config{MasterKey: make([]byte, 32), MinimumInterval: time.Minute, Factory: func(bool) portal.Client { return &directoryPortal{} }})
	must(err)
	defer e.Close()
	s, err := e.Session(ctx, "site", "owner")
	must(err)
	must(s.SignIn(ctx, portal.Credentials{Login: "test", Password: "fixture"}))
	_, err = s.Cities(ctx)
	must(err)
	if _, err = s.SearchProcedures(ctx, 1, "", 101, 0); !errors.Is(err, watches.ErrInvalid) {
		t.Fatal("accepted oversized page")
	}
	var page watcher.ProcedurePage
	page, err = s.SearchProcedures(ctx, 1, "ДЭРМАТОЛАГА", 1, 0)
	must(err)
	if page.More || len(page.Items) != 1 || page.Items[0].ID != 2 {
		t.Fatalf("localized search: %+v", page)
	}
	var picks watcher.ProcedurePicks
	picks, err = s.ProcedurePicks(ctx, 1)
	must(err)
	if picks.PortalIncomplete || len(picks.Referred) != 1 || picks.Referred[0].Name != "Konsultacja dermatologiczna" || len(picks.Recent) != 0 || len(picks.Popular) != 1 || picks.Popular[0].Name != "Konsultacja okulistyczna" {
		t.Fatalf("recommendations: %+v", picks)
	}
	page, err = s.SearchProcedures(ctx, 1, "private", 10, 0)
	must(err)
	if len(page.Items) != 0 {
		t.Fatal("private title added to the shared catalog")
	}
}
