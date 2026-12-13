package watcher_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

type fakePortal struct {
	portal.Client
	slot     model.Appointment
	bookings atomic.Int32
}

func (p *fakePortal) Authenticate(context.Context, portal.Credentials) error { return nil }
func (p *fakePortal) SearchAppointments(context.Context, model.Watch) (portal.SearchResult, error) {
	return portal.SearchResult{Checked: true, Appointments: []model.Appointment{p.slot}}, nil
}
func (p *fakePortal) BookAppointment(context.Context, model.Appointment) (string, error) {
	p.bookings.Add(1)
	return "confirmed-id", nil
}

type inbox chan delivery.Message

func (i inbox) Deliver(ctx context.Context, d delivery.Destination, m delivery.Message) delivery.Result {
	select {
	case i <- m:
		return delivery.Result{Outcome: delivery.Accepted, Receipt: "opaque"}
	case <-ctx.Done():
		return delivery.Result{Outcome: delivery.ProvenUnsent}
	}
}

func TestIndependentClient(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "core.sqlite"))
	must(err)
	defer db.Close()
	user, err := db.ProvisionIdentity(ctx, "site", "owner", 901, "en")
	must(err)
	if user.TelegramUserID != 0 || user.ProfileKey != 901 {
		t.Fatal("web identity assumed a Telegram account")
	}
	if _, err = db.ProvisionIdentity(ctx, "site", "stranger", 901, "en"); err == nil {
		t.Fatal("a second account claimed the same browser profile")
	}
	_, err = db.ProvisionIdentity(ctx, "site", "stranger", 902, "en")
	must(err)
	must(db.SetWebhook(ctx, user.ID, "external-user"))
	client := &fakePortal{slot: model.Appointment{DateTime: time.Now().Add(27 * time.Hour), Fingerprint: "one", BookingDetails: []byte("{}"), RawPayload: "private"}}
	notices := make(inbox, 4)
	e, err := watcher.Open(ctx, db, watcher.Config{MasterKey: make([]byte, 32), MinimumInterval: time.Minute,
		Factory: func(bool) portal.Client { return client }, Senders: map[delivery.Route]delivery.Sender{{Channel: "webhook", Instance: "default"}: notices}})
	must(err)
	defer e.Close()
	s, err := e.Session(ctx, "site", "owner")
	must(err)
	other, err := e.Session(ctx, "site", "stranger")
	must(err)
	must(s.SignIn(ctx, portal.Credentials{Login: "synthetic", Password: "fixture"}))
	id, err := s.CreateWatch(ctx, model.Watch{UserID: 999, Name: "test", CityID: 1, ServiceID: 2, NextDays: 4, CheckIntervalSeconds: 600})
	must(err)
	if err = other.SetAutoBook(ctx, id, 1, true); !errors.Is(err, watches.ErrNotFound) {
		t.Fatalf("foreign auto-book: %v", err)
	}
	_, err = s.CheckNow(ctx, id)
	must(err)
	rows, err := s.Watches(ctx)
	must(err)
	if len(rows) != 1 || rows[0].ConfigVersion != 1 || rows[0].UserID != user.ID {
		t.Fatalf("watch state %v", rows)
	}
	slots, err := s.Slots(ctx, 10, 0)
	must(err)
	if len(slots) != 1 || slots[0].RawPayload != "" || slots[0].BookingDetails != nil {
		t.Fatal("bad or unredacted inventory")
	}
	done := make(chan error, 1)
	go func() { done <- e.Run() }()
	defer func() { cancel(); must(<-done) }()
	select {
	case m := <-notices:
		if m.Kind != delivery.SlotsFound || len(m.Slots) != 1 || m.Slots[0].RawPayload != "" {
			t.Fatal("missing or unsafe slot notice")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no slot notice")
	}
	if _, err = other.BookSlot(ctx, slots[0].ID); err == nil {
		t.Fatal("foreign slot booked")
	}
	proof, err := s.BeginLink(ctx, "telegram", "127")
	must(err)
	must(e.ConfirmLink(ctx, "telegram", "127", proof))
	linked, err := e.Session(ctx, "telegram", "127")
	must(err)
	type answer struct {
		booking model.Booking
		err     error
	}
	start := make(chan struct{})
	results := make(chan answer, 2)
	for _, session := range []*watcher.Session{s, linked} {
		go func() {
			<-start
			b, err := session.BookSlot(ctx, slots[0].ID)
			results <- answer{b, err}
		}()
	}
	close(start)
	a, b := <-results, <-results
	must(a.err)
	must(b.err)
	if a.booking.ID <= 0 || a.booking != b.booking || a.booking.Status != "confirmed" || a.booking.AttemptKey != "" {
		t.Fatal("linked clients did not receive the same confirmed booking")
	}
	both, err := linked.Bookings(ctx)
	must(err)
	if len(both) != 1 || both[0].ID != a.booking.ID {
		t.Fatal("missing shared booking")
	}
	if client.bookings.Load() != 1 {
		t.Fatal("repeated provider write")
	}
	must(s.SetAutoBook(ctx, id, 1, true))
	must(s.SetAutoBook(ctx, id, 2, false))
	if err = s.UpdateFilters(ctx, rows[0]); !errors.Is(err, watches.ErrStale) {
		t.Fatalf("stale edit: %v", err)
	}
}

// blockedQuery models work that must still finish after its context is
// canceled (e.g. persisting a result of an external call).
type blockedQuery struct {
	started  chan struct{}
	canceled chan struct{}
	drain    chan struct{}
	finished atomic.Bool
}

func newBlockedQuery() *blockedQuery {
	return &blockedQuery{started: make(chan struct{}), canceled: make(chan struct{}), drain: make(chan struct{})}
}

func (q *blockedQuery) wait(ctx context.Context) error {
	close(q.started)
	<-ctx.Done()
	close(q.canceled)
	<-q.drain
	q.finished.Store(true)
	return ctx.Err()
}

type blockingBackend struct {
	watcher.Backend
	scheduler, session *blockedQuery
	releases           atomic.Int32
}

func (db *blockingBackend) DueWatches(ctx context.Context, _ int) ([]model.Watch, error) {
	return nil, db.scheduler.wait(ctx)
}

func (db *blockingBackend) WatchesByUser(ctx context.Context, _ int64) ([]model.Watch, error) {
	return nil, db.session.wait(ctx)
}

func (db *blockingBackend) AcquireOwner(ctx context.Context) (store.Owner, error) {
	o, err := db.Backend.AcquireOwner(ctx)
	if err != nil {
		return nil, err
	}
	return &observedOwner{Owner: o, db: db}, nil
}

type observedOwner struct {
	store.Owner
	db *blockingBackend
}

func (o *observedOwner) Release(ctx context.Context) error {
	o.db.releases.Add(1)
	if !o.db.scheduler.finished.Load() || !o.db.session.finished.Load() {
		return errors.New("owner released before operations finished")
	}
	return o.Owner.Release(ctx)
}

func TestCloseStopsAdmissionAndDrainsSchedulerAndSession(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "close.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ProvisionIdentity(ctx, "site", "owner", 901, "en"); err != nil {
		t.Fatal(err)
	}
	backend := &blockingBackend{Backend: db, scheduler: newBlockedQuery(), session: newBlockedQuery()}
	e, err := watcher.Open(ctx, backend, watcher.Config{MasterKey: make([]byte, 32), MinimumInterval: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	s, err := e.Session(ctx, "site", "owner")
	if err != nil {
		t.Fatal(err)
	}
	running, operation, closed := make(chan error, 1), make(chan error, 1), make(chan error, 2)
	go func() { running <- e.Run() }()
	go func() { _, err := s.Watches(ctx); operation <- err }()
	wait := func(signal <-chan struct{}) {
		t.Helper()
		select {
		case <-signal:
		case <-time.After(5 * time.Second):
			t.Fatal("operation stalled")
		}
	}
	wait(backend.scheduler.started)
	wait(backend.session.started)
	if err := e.Run(); !errors.Is(err, watcher.ErrAlreadyRun) {
		t.Fatalf("duplicate run: %v", err)
	}
	for range 2 {
		go func() { closed <- e.Close() }()
	}
	wait(backend.scheduler.canceled)
	wait(backend.session.canceled)
	if _, err := e.Session(ctx, "site", "owner"); !errors.Is(err, context.Canceled) {
		t.Fatalf("new session admitted while closing: %v", err)
	}
	if _, err := s.Bookings(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("existing session admitted while closing: %v", err)
	}
	close(backend.scheduler.drain)
	if err := <-running; err != nil {
		t.Fatal(err)
	}
	close(backend.session.drain)
	if err := <-operation; !errors.Is(err, context.Canceled) {
		t.Fatalf("unlinked session context: %v", err)
	}
	for range 2 {
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
	}
	if n := backend.releases.Load(); n != 1 {
		t.Fatalf("released %d times", n)
	}
}

func TestSessionMembershipAndDisconnect(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "membership.sqlite"))
	must(err)
	defer db.Close()
	_, err = db.UpsertTelegramUser(ctx, model.User{TelegramUserID: 1, TelegramChatID: 1, Role: model.UserRoleAdmin, Status: model.UserStatusActive})
	must(err)
	for _, id := range []int64{2, 3} {
		_, err = db.UpsertTelegramUser(ctx, model.User{TelegramUserID: id, TelegramChatID: id})
		must(err)
	}
	engine, err := watcher.Open(ctx, db, watcher.Config{
		MasterKey: make([]byte, 32), MinimumInterval: time.Minute,
		Factory: func(bool) portal.Client { return &fakePortal{} },
	})
	must(err)
	defer engine.Close()
	admin, err := engine.Session(ctx, "telegram", "1")
	must(err)
	if _, err := engine.Session(ctx, "telegram", "2"); !errors.Is(err, watches.ErrForbidden) {
		t.Fatalf("pending session: %v", err)
	}
	code, err := admin.CreateInvite(ctx, 1, nil)
	must(err)
	ok, err := engine.RedeemInvite(ctx, "telegram", "2", code)
	must(err)
	if !ok {
		t.Fatal("invitation refused")
	}
	ok, err = engine.RedeemInvite(ctx, "telegram", "3", code)
	must(err)
	if ok {
		t.Fatal("single-use invitation reused")
	}
	s, err := engine.Session(ctx, "telegram", "2")
	must(err)
	if _, err := s.CreateInvite(ctx, 1, nil); !errors.Is(err, watches.ErrForbidden) {
		t.Fatalf("member invitation: %v", err)
	}
	must(s.SignIn(ctx, portal.Credentials{Login: "synthetic", Password: "fixture"}))
	id, err := s.CreateWatch(ctx, model.Watch{Name: "test", CityID: 1, ServiceID: 2, NextDays: 4, CheckIntervalSeconds: 600})
	must(err)
	must(s.Disconnect(ctx))
	mode, err := s.LoginMode(ctx)
	must(err)
	w, err := s.Watch(ctx, id)
	must(err)
	if mode.HasCredentials || w.Status != model.WatchStatusPaused {
		t.Fatalf("disconnected credentials=%t watch=%s", mode.HasCredentials, w.Status)
	}
}
