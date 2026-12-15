package watcher_test

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/ratings"
)

type doctorsPortal struct{ directoryPortal }

func (*doctorsPortal) GetDoctorsAndFacilities(context.Context, int, int) (model.DoctorsAndFacilities, error) {
	return model.DoctorsAndFacilities{Doctors: []model.Doctor{{ID: 7, FirstName: "Anna", LastName: "Żuk"}}}, nil
}

type publicLookup func(context.Context, string) (ratings.Profile, error)

func (f publicLookup) Lookup(ctx context.Context, slug string) (ratings.Profile, error) {
	return f(ctx, slug)
}

type ratedInbox struct{ inbox }

func (ratedInbox) RatingPreviewLimit(int) int { return 1 }

func TestSessionDoctorRatings(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "ratings.sqlite"))
	must(err)
	defer db.Close()
	u, err := db.ProvisionIdentity(ctx, "site", "a", 0, "pl")
	must(err)
	_, err = db.ProvisionIdentity(ctx, "site", "b", 0, "pl")
	must(err)
	route := delivery.Route{Channel: "chat", Instance: "eu"}
	_, err = db.RegisterDestination(ctx, u.ID, route, "phone")
	must(err)
	must(db.SetWebhook(ctx, u.ID, "target"))
	chat, hook := make(inbox, 1), make(inbox, 1)
	var calls atomic.Int32
	provider := publicLookup(func(_ context.Context, slug string) (ratings.Profile, error) {
		calls.Add(1)
		if slug != "anna-zuk" {
			t.Errorf("unexpected profile %q", slug)
		}
		return ratings.Profile{Name: "anna żuk", City: "warszawa", Specialty: "dermatolog", Score: 4.8, Reviews: 57}, nil
	})
	client := &doctorsPortal{}
	client.slot = model.Appointment{DateTime: time.Now().Add(27 * time.Hour), CityID: 1, CityName: "Warszawa", DoctorID: 7, DoctorName: "Anna Żuk", ServiceID: 2, ServiceName: "Konsultacja dermatologiczna", Fingerprint: "slot", BookingDetails: []byte("{}")}
	e, err := watcher.Open(ctx, db, watcher.Config{MasterKey: make([]byte, 32), MinimumInterval: time.Minute, Factory: func(bool) portal.Client { return client }, ZnanyLekarz: provider,
		Senders: map[delivery.Route]delivery.Sender{route: ratedInbox{chat}, {Channel: "webhook", Instance: "default"}: hook}})
	must(err)
	defer e.Close()
	owner, err := e.Session(ctx, "site", "a")
	must(err)
	other, err := e.Session(ctx, "site", "b")
	must(err)
	must(owner.SignIn(ctx, portal.Credentials{Login: "synthetic", Password: "fixture"}))
	_, err = owner.Cities(ctx)
	must(err)
	_, err = owner.SearchProcedures(ctx, 1, "", 10, 0)
	must(err)
	doctor := 7
	id, err := owner.CreateWatch(ctx, model.Watch{Name: "test", CityID: 1, CityName: "Warszawa", ServiceID: 2, ServiceName: client.slot.ServiceName, DoctorID: &doctor, DoctorName: "Anna Żuk", NextDays: 4, CheckIntervalSeconds: 300})
	must(err)
	_, err = owner.CheckNow(ctx, id)
	must(err)
	q := watcher.SlotQuery{Limit: 10}
	page, err := owner.ListSlots(ctx, q)
	must(err)
	if len(page.Slots) != 1 || page.Slots[0].Rating != nil || calls.Load() != 0 {
		t.Fatal("ratings should start disabled")
	}
	settings := model.RatingChanges{Enabled: new(true), ZnanyLekarz: new(true)}
	_, err = owner.UpdateRatings(ctx, settings)
	must(err)
	_, err = other.UpdateRatings(ctx, settings)
	must(err)
	_, err = owner.Providers(ctx, 1, 2)
	must(err)
	for _, x := range []struct {
		s                     *watcher.Session
		city, service, doctor int
	}{{other, 1, 2, 7}, {owner, 1, 2, 99}, {owner, 2, 2, 7}, {owner, 1, 3, 7}} {
		r, err := x.s.DoctorRating(ctx, x.city, x.service, x.doctor)
		must(err)
		if r != nil {
			t.Fatal("unverified doctor accepted")
		}
	}
	cached, err := owner.CachedWatchRatings(ctx)
	must(err)
	if len(cached) > 0 || calls.Load() != 0 {
		t.Fatal("directory, watch list or another owner triggered a lookup")
	}
	plain, err := owner.ListSlots(ctx, watcher.SlotQuery{Limit: 10, SkipRatings: true})
	must(err)
	if len(plain.Slots) != 1 || plain.Slots[0].Rating != nil || calls.Load() != 0 {
		t.Fatal("address-only slot list triggered a profile lookup")
	}
	check := func(r *model.DoctorRating) {
		t.Helper()
		if r == nil || r.Score != 4.8 || r.Reviews != 57 || r.Source != "ZnanyLekarz" || r.URL != "https://www.znanylekarz.pl/profil/anna-zuk" {
			t.Fatalf("missing rating: %+v", r)
		}
	}
	r, err := owner.DoctorRating(ctx, 1, 2, 7)
	must(err)
	check(r)
	cached, err = owner.CachedWatchRatings(ctx)
	must(err)
	if cached[id].Score != 4.8 {
		t.Fatal("missing cached watch rating")
	}
	done := make(chan error, 1)
	go func() { done <- e.Run() }()
	defer func() { cancel(); must(<-done) }()
	read := func(ch inbox) delivery.Message {
		t.Helper()
		select {
		case msg := <-ch:
			if len(msg.Slots) != 1 {
				t.Fatal("missing slot in notification")
			}
			return msg
		case <-time.After(5 * time.Second):
			t.Fatal("missing delivery")
			return delivery.Message{}
		}
	}
	msg := read(chat)
	check(msg.Slots[0].Rating)
	if read(hook).Slots[0].Rating != nil {
		t.Fatal("ordinary sender received rating")
	}
	batch, err := owner.ForDelivery(ctx, msg.EventID, q)
	must(err)
	if len(batch.Slots) != 1 {
		t.Fatal("missing original batch")
	}
	check(batch.Slots[0].Rating)
	page, err = owner.ListSlots(ctx, q)
	must(err)
	check(page.Slots[0].Rating)
	list, err := owner.AvailableSlots(ctx, 10, 0)
	must(err)
	check(list.Slots[0].Rating)
	detail, err := owner.SlotDetails(ctx, page.Slots[0].ID)
	must(err)
	check(detail.Rating)
	history, err := owner.Slots(ctx, 10, 0)
	must(err)
	check(history[0].Rating)
	must(owner.Preferences(ctx, "pl", 1, model.RatingChanges{ZnanyLekarz: new(false)}))
	detail, err = owner.SlotDetails(ctx, detail.ID)
	must(err)
	if detail.Rating != nil || calls.Load() != 1 {
		t.Fatalf("opt-out or shared cache failed: calls=%d", calls.Load())
	}
	b, err := owner.BookSlot(ctx, detail.ID)
	must(err)
	if b.Status != "confirmed" || client.bookings.Load() != 1 || calls.Load() != 1 {
		t.Fatal("booking depended on rating")
	}
}

func TestSessionOptOutCancelsPublicLookup(t *testing.T) {
	for _, combined := range []bool{false, true} {
		name := "switch"
		if combined {
			name = "preferences"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "cancel.sqlite"))
			must(err)
			defer db.Close()
			u, err := db.ProvisionIdentity(ctx, "site", "a", 0, "pl")
			must(err)
			id, err := db.CreateWatch(ctx, model.Watch{UserID: u.ID, CityID: 1, ServiceID: 2, NextDays: 4, CheckIntervalSeconds: 300})
			must(err)
			slot, _, err := db.UpsertAppointmentHistory(ctx, id, model.Appointment{DoctorName: "Anna Żuk", CityName: "Warszawa", ServiceName: "Konsultacja dermatologiczna", DateTime: time.Now().Add(time.Hour), Fingerprint: "slot"})
			must(err)
			started, stopped := make(chan struct{}), make(chan struct{})
			lookup := publicLookup(func(ctx context.Context, _ string) (ratings.Profile, error) {
				close(started)
				<-ctx.Done()
				close(stopped)
				return ratings.Profile{}, ctx.Err()
			})
			e, err := watcher.Open(ctx, db, watcher.Config{MasterKey: make([]byte, 32), MinimumInterval: time.Minute, ZnanyLekarz: lookup})
			must(err)
			defer e.Close()
			s, err := e.Session(ctx, "site", "a")
			must(err)
			_, err = s.UpdateRatings(ctx, model.RatingChanges{Enabled: new(true), ZnanyLekarz: new(true)})
			must(err)
			done := make(chan watcher.Slot, 1)
			go func() {
				v, err := s.SlotDetails(ctx, slot.ID)
				if err != nil {
					t.Error(err)
				}
				done <- v
			}()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("no lookup")
			}
			if combined {
				must(s.Preferences(ctx, "pl", 0, model.RatingChanges{Enabled: new(false)}))
			} else {
				saved, err := s.UpdateRatings(ctx, model.RatingChanges{ZnanyLekarz: new(false)})
				must(err)
				if !saved.Enabled || saved.ZnanyLekarz {
					t.Fatal("untouched switch overwritten")
				}
			}
			select {
			case <-stopped:
			case <-time.After(time.Second):
				t.Fatal("request outlived opt-out")
			}
			if v := <-done; v.ID != slot.ID || v.Rating != nil {
				t.Fatal("slot lost or rated after opt-out")
			}
		})
	}
}
