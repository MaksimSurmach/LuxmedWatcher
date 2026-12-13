package watcher_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

type catalogPortal struct{ fakePortal }

func (*catalogPortal) GetCities(context.Context) ([]model.City, error) {
	return []model.City{{ID: 1, Name: "Warszawa"}}, nil
}

func (*catalogPortal) GetRecentProcedures(context.Context) ([]model.Procedure, error) {
	return []model.Procedure{{ID: 2, Name: "Recent"}}, nil
}

func (*catalogPortal) GetPopularProcedures(context.Context) ([]model.Procedure, error) {
	return []model.Procedure{{ID: 3, Name: "Popular"}}, nil
}

func (*catalogPortal) GetDoctorsAndFacilities(_ context.Context, cityID, serviceID int) (model.DoctorsAndFacilities, error) {
	if cityID != 1 || serviceID != 2 {
		return model.DoctorsAndFacilities{}, errors.New("invalid request")
	}
	return model.DoctorsAndFacilities{Facilities: []model.Facility{{ID: 5, Name: "Clinic", Address: "Street"}}}, nil
}

func TestSessionCatalogAndAvailableSlots(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "catalog.sqlite"))
	must(err)
	defer db.Close()
	_, err = db.ProvisionIdentity(ctx, "site", "owner", 901, "en")
	must(err)
	_, err = db.ProvisionIdentity(ctx, "site", "other", 902, "en")
	must(err)
	client := &catalogPortal{}
	engine, err := watcher.Open(ctx, db, watcher.Config{MasterKey: make([]byte, 32), MinimumInterval: time.Minute,
		Factory: func(bool) portal.Client { return client }})
	must(err)
	defer engine.Close()
	s, err := engine.Session(ctx, "site", "owner")
	must(err)
	other, err := engine.Session(ctx, "site", "other")
	must(err)
	must(s.SignIn(ctx, portal.Credentials{Login: "synthetic", Password: "fixture"}))
	account, err := s.AccountStatus(ctx)
	must(err)
	if !account.HasCredentials || !account.SavedLogin {
		t.Fatal("missing account state")
	}
	_, err = s.Cities(ctx)
	must(err)
	must(s.Preferences(ctx, "pl", 1, model.RatingChanges{}))
	prefs, err := s.GetPreferences(ctx)
	must(err)
	if prefs.City.Name != "Warszawa" || prefs.Locale != "pl" {
		t.Fatalf("preferences: %+v", prefs)
	}
	recent, err := s.RecentProcedures(ctx)
	must(err)
	popular, err := s.PopularProcedures(ctx)
	must(err)
	if len(recent) != 1 || recent[0].ID != 2 || len(popular) != 1 || popular[0].ID != 3 {
		t.Fatal("wrong portal recommendations")
	}
	if err := s.SaveFavoriteFacility(ctx, 1, 2, 6); !errors.Is(err, watches.ErrInvalid) {
		t.Fatalf("unknown facility: %v", err)
	}
	must(s.SaveFavoriteFacility(ctx, 1, 2, 5))
	favorites, err := s.FavoriteFacilities(ctx, 1, 2, 10, 0)
	must(err)
	if len(favorites) != 1 || favorites[0].Name != "Clinic" {
		t.Fatal("favorite missing")
	}
	foreign, err := other.FavoriteFacilities(ctx, 1, 2, 10, 0)
	must(err)
	if len(foreign) != 0 {
		t.Fatal("favorite leaked across accounts")
	}

	create := func() int64 {
		id, err := s.CreateWatch(ctx, model.Watch{CityID: 1, ServiceID: 2, NextDays: 4, CheckIntervalSeconds: 300})
		must(err)
		return id
	}
	a, b := create(), create()
	now := time.Now()
	add := func(id int64, key string, when time.Time) int64 {
		slot, _, err := db.UpsertAppointmentHistory(ctx, id, model.Appointment{DateTime: when, ServiceName: "Consultation", DoctorName: "Doctor",
			Fingerprint: "private-" + key, RawPayload: "private-body", BookingDetails: []byte("private-token"), BookingURL: "private-url", ExternalID: "private-id"})
		must(err)
		return slot.ID
	}
	first := add(a, "one", now.Add(time.Hour))
	add(b, "one", now.Add(time.Hour))
	add(a, "past", now.Add(-time.Hour))
	add(a, "two", now.Add(2*time.Hour))
	page, err := s.AvailableSlots(ctx, 1, 0)
	must(err)
	if page.Total != 2 || !page.More || len(page.Slots) != 1 || page.Slots[0].ID != first {
		t.Fatalf("wrong page %+v", page)
	}
	detail, err := s.SlotDetails(ctx, first)
	must(err)
	if detail.Doctor != "Doctor" || detail.Service != "Consultation" {
		t.Fatal("slot details missing")
	}
	history, err := s.Slots(ctx, 10, 0)
	must(err)
	data, err := json.Marshal([]any{detail, page, history, prefs, account})
	must(err)
	for _, marker := range []string{"private-", "CredentialRevision", "EpisodeID", "Telegram", "ProfileKey", "fixture", "synthetic"} {
		if strings.Contains(string(data), marker) {
			t.Fatalf("public data included %q", marker)
		}
	}
	if _, err := other.SlotDetails(ctx, first); !errors.Is(err, watcher.ErrSlotNotFound) {
		t.Fatalf("foreign slot: %v", err)
	}
	must(s.HideSlot(ctx, first))
	if _, err := s.SlotDetails(ctx, first); !errors.Is(err, watcher.ErrSlotNotFound) {
		t.Fatalf("hidden slot: %v", err)
	}
}
