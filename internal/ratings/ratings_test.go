package ratings

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/adapters/znanylekarz"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
)

const sample = `<script type="application/ld+json">
{"@type":"BreadcrumbList","itemListElement":[{},{"name":"Kardiolog"},{"name":"Łódź"},{"name":"Anna Żuk"}]}
</script>
<script type="application/ld+json">
{"@type":"Organization","aggregateRating":{"ratingValue":1,"reviewCount":321,"bestRating":5}}
</script>
<script type="application/ld+json">
{"@type":"Physician","name":"dr n. med. Anna Żuk","url":"https://www.znanylekarz.pl/profil/anna-zuk","aggregateRating":{"ratingValue":4.8,"reviewCount":57,"bestRating":5}}
</script>`

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testService(t *testing.T, status int, body string) (*Service, *atomic.Int32, *sqlite.DB) {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "ratings.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	enableTestRatings(t, db)
	s := New(t.Context(), db, &znanylekarz.Client{})
	t.Cleanup(s.Close)
	calls := new(atomic.Int32)
	s.provider.(*znanylekarz.Client).Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Method != "GET" || r.URL.String() != profileBase+"anna-zuk" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Body != nil {
			t.Errorf("unexpected profile request %v", r.URL)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Location": {"https://example.org/"}}}, nil
	})
	return s, calls, db
}

var enabled = domain.User{ID: 1, Ratings: domain.RatingSettings{Enabled: true, ZnanyLekarz: true}, Status: domain.UserStatusActive}

func enableTestRatings(t *testing.T, db *sqlite.DB) {
	t.Helper()
	u, err := db.UpsertTelegramUser(t.Context(), domain.User{TelegramUserID: 1, Status: domain.UserStatusActive})
	if err != nil || u.ID != enabled.ID {
		t.Fatalf("user ID %d: %v", u.ID, err)
	}
	if _, err = db.UpdateRatings(t.Context(), u.ID, domain.RatingChanges{Enabled: new(true)}); err != nil {
		t.Fatal(err)
	}
}

var watch = domain.Watch{DoctorMode: domain.DoctorModeExact, DoctorName: "lek. Anna Żuk", CityName: "Łódź", ServiceName: "Konsultacja kardiologiczna"}

func TestSharedProfileAndIdentity(t *testing.T) {
	ctx := t.Context()
	s, calls, db := testService(t, 200, sample)
	for _, prefs := range []domain.RatingSettings{{ZnanyLekarz: true}, {Enabled: true}} {
		if s.ForWatch(ctx, domain.User{ID: enabled.ID, Ratings: prefs}, watch) != nil {
			t.Fatal("disabled rating")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("disabled lookup")
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			r := s.ForWatch(ctx, enabled, watch)
			if r == nil || r.Score != 4.8 || r.Reviews != 57 || r.URL != profileBase+"anna-zuk" {
				t.Errorf("rating: %+v", r)
			}
		})
	}
	wg.Wait()
	restarted := New(ctx, db, s.provider)
	t.Cleanup(restarted.Close)
	items := make([]domain.AppointmentHistory, 6)
	for i := range items {
		items[i].DoctorName = "Anna Żuk"
		items[i].CityName = "Łódź"
		items[i].ServiceName = watch.ServiceName
	}
	items[2].DoctorName = "Anna Zuk"
	items[3].CityName = "Warszawa"
	items[4].ServiceName = "Konsultacja dermatologiczna"
	items[5].DoctorName = "../arbitrary"
	restarted.Enrich(ctx, enabled, items)
	for i, item := range items {
		if (item.Rating != nil) != (i < 2) {
			t.Errorf("slot %d: %+v", i, item.Rating)
		}
	}
	if calls.Load() != 1 {
		t.Errorf("got %d requests", calls.Load())
	}
	if _, err := db.DoctorProfile(ctx, source, "anna-zuk", time.Now().Add(6*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveDoctorProfile(ctx, source, "anna-zuk", "{}", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if restarted.ForWatch(ctx, enabled, watch) == nil || calls.Load() != 2 {
		t.Error("expired profile was not refreshed")
	}
}

func TestMissAndFailureCooldown(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		ttl    time.Duration
	}{
		{"missing", 404, "", 24 * time.Hour},
		{"unrated", 200, strings.Replace(sample, "4.8", "0", 1), 24 * time.Hour},
		{"wrong URL", 200, strings.Replace(sample, "www.znanylekarz.pl", "example.com", 1), 15 * time.Minute},
		{"ambiguous", 200, sample + sample, 15 * time.Minute},
		{"changed markup", 200, "<html></html>", 15 * time.Minute},
		{"redirect", 302, "", 15 * time.Minute},
		{"unavailable", 503, "", 15 * time.Minute},
		{"limited", 429, "", time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, calls, db := testService(t, tc.status, tc.body)
			ctx := t.Context()
			for range 2 {
				if r := s.ForWatch(ctx, enabled, watch); r != nil {
					t.Errorf("unexpected rating %+v", r)
				}
			}
			if calls.Load() != 1 {
				t.Errorf("requests: %d", calls.Load())
			}
			if _, err := db.DoctorProfile(ctx, source, "anna-zuk", time.Now().Add(tc.ttl-time.Minute)); err != nil {
				t.Error(err)
			}
			if _, err := db.DoctorProfile(ctx, source, "anna-zuk", time.Now().Add(tc.ttl+time.Minute)); err == nil {
				t.Error("entry never expires")
			}
			if tc.status == 429 {
				s.lookup(enabled.ID, "other-doctor")
				if calls.Load() != 1 {
					t.Error("provider cooldown ignored")
				}
			}
		})
	}
}

func TestSlowProviderDoesNotHoldDelivery(t *testing.T) {
	s, _, _ := testService(t, 200, sample)
	started, release := make(chan struct{}), make(chan struct{})
	rt := s.provider.(*znanylekarz.Client).Transport
	s.provider.(*znanylekarz.Client).Transport = transport(func(r *http.Request) (*http.Response, error) { close(started); <-release; return rt.RoundTrip(r) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan *domain.DoctorRating, 1)
	go func() { done <- s.ForWatch(ctx, enabled, watch) }()
	<-started
	cancel()
	if r := <-done; r != nil {
		t.Fatal("canceled caller got rating")
	}
	close(release)
	if r := s.ForWatch(t.Context(), enabled, watch); r == nil {
		t.Fatal("lost shared lookup")
	}
}

func TestPolishConsultations(t *testing.T) {
	for _, tc := range []struct {
		service, specialty string
		want               bool
	}{
		{"Konsultacja kardiologa", "kardiolog", true},
		{"Konsultacja kardiologiczna", "kardiolog", true},
		{"Konsultacja neurologa", "kardiolog", false},
		{"Konsultacja neurologiczna", "kardiolog", false},
		{"Konsultacja dietetyczna", "kardiolog", false},
		{"Konsultacja dietetyczna", "dietetyk", true},
		{"Konsultacja internisty", "kardiolog", false},
		{"Konsultacja internisty", "internista", true},
		{"Konsultacja specjalistyczna", "kardiolog", false},
		{"Konsultacja kardiologa i neurologa", "kardiolog", false},
		{"Echo serca", "kardiolog", true},
		{"Echo serca (USG serca)", "dermatolog", false},
		{"USG jamy brzusznej", "ginekolog", false},
		{"", "kardiolog", false},
	} {
		p := profile{Name: "anna żuk", City: "łódź", Specialty: tc.specialty, Score: 4.8, Reviews: 57}
		if p.matches(domain.Appointment{DoctorName: watch.DoctorName, CityName: watch.CityName, ServiceName: tc.service}) != tc.want {
			t.Errorf("%s / %s: want match=%v", tc.service, tc.specialty, tc.want)
		}
	}
}

func TestKnownNamesakesSuppressCachedRatings(t *testing.T) {
	s, calls, _ := testService(t, 200, sample)
	ctx := t.Context()
	w := watch
	w.CityID = 1
	id := 7
	w.DoctorID = &id
	if s.ForWatch(ctx, enabled, w) == nil {
		t.Fatal("missing initial profile")
	}
	first := watchItem(w)
	second := first
	second.DoctorName = "ANNA  Żuk"
	items := []domain.AppointmentHistory{first, second}
	s.Enrich(ctx, enabled, items)
	if items[0].Rating == nil || items[1].Rating == nil {
		t.Fatal("same ID should match twice")
	}
	items[1].DoctorID = 8
	s.EnrichPreview(ctx, enabled, items, 1)
	if items[0].Rating != nil || items[1].Rating != nil || s.ForWatch(ctx, enabled, w) != nil {
		t.Fatal("conflicting ID outside preview must suppress both ratings and subsequent single views")
	}
	if calls.Load() != 1 {
		t.Fatal("unexpected refetch")
	}
}

func TestWatchListOnlyReadsLocalProfiles(t *testing.T) {
	s, calls, _ := testService(t, 200, sample)
	ctx := t.Context()
	other := watch
	other.DoctorName = "Anna Kowalska"
	list := []domain.Watch{watch, other, watch, {DoctorMode: domain.DoctorModeAny}}
	for _, r := range s.CachedWatches(ctx, enabled.Ratings, list) {
		if r != nil {
			t.Fatal("unexpected cold rating")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("cold list fetched profiles")
	}
	if s.ForWatch(ctx, enabled, watch) == nil {
		t.Fatal("missing profile")
	}
	for i, r := range s.CachedWatches(ctx, enabled.Ratings, list) {
		if (r != nil) != (i == 0 || i == 2) {
			t.Errorf("wrong rating at %d: %+v", i, r)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("watch list contacted provider")
	}
}

func TestUnknownServiceDoesNotContactProvider(t *testing.T) {
	s, calls, _ := testService(t, 200, sample)
	w := watch
	w.ServiceName = "USG jamy brzusznej"
	if s.ForWatch(t.Context(), enabled, w) != nil {
		t.Fatal("unclassified exact doctor")
	}
	items := []domain.AppointmentHistory{watchItem(w)}
	s.Enrich(t.Context(), enabled, items)
	if items[0].Rating != nil || calls.Load() != 0 {
		t.Fatal("looked up a doctor without specialty evidence")
	}
}

func TestQueuedLookupStopsAfterOptOut(t *testing.T) {
	s, calls, db := testService(t, 200, sample)
	ctx := t.Context()
	// Hold the next request behind the rate limiter, then disable its source.
	if !s.limit.Allow() {
		t.Fatal("expected initial token")
	}
	done := make(chan *domain.DoctorRating, 1)
	go func() { done <- s.ForWatch(ctx, enabled, watch) }()
	deadline := time.Now().Add(time.Second)
	for s.limit.Tokens() >= 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if s.limit.Tokens() >= 0 {
		t.Fatal("lookup did not queue")
	}
	changes := domain.RatingChanges{ZnanyLekarz: new(false)}
	if _, err := db.UpdateRatings(ctx, enabled.ID, changes); err != nil {
		t.Fatal(err)
	}
	s.SettingsChanged(enabled.ID, changes)
	if r := <-done; r != nil || calls.Load() != 0 {
		t.Fatal("queued request contacted a disabled source")
	}
	if _, err := db.UpdateRatings(ctx, enabled.ID, domain.RatingChanges{ZnanyLekarz: new(true)}); err != nil {
		t.Fatal(err)
	}
	if r := s.ForWatch(ctx, enabled, watch); r == nil || calls.Load() != 1 {
		t.Fatal("denied request polluted cache")
	}
}

func TestOptOutDuringConnection(t *testing.T) {
	s, calls, db := testService(t, 200, sample)
	ctx := t.Context()
	connected := make(chan context.Context, 1)
	base := s.provider.(*znanylekarz.Client).Transport
	s.provider.(*znanylekarz.Client).Transport = transport(func(r *http.Request) (*http.Response, error) {
		connected <- r.Context()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	done := make(chan *domain.DoctorRating, 1)
	go func() { done <- s.ForWatch(ctx, enabled, watch) }()
	var request context.Context
	select {
	case request = <-connected:
	case <-time.After(time.Second):
		t.Fatal("no connection attempt")
	}
	changes := domain.RatingChanges{Enabled: new(false)}
	s.SettingsChanged(enabled.ID+1, changes)
	s.SettingsChanged(enabled.ID, domain.RatingChanges{ZnanyLekarz: new(true)})
	if request.Err() != nil {
		t.Fatal("unrelated change canceled lookup")
	}
	if _, err := db.UpdateRatings(ctx, enabled.ID, changes); err != nil {
		t.Fatal(err)
	}
	s.SettingsChanged(enabled.ID, changes)
	if request.Err() == nil {
		t.Fatal("connection not canceled")
	}
	if r := <-done; r != nil {
		t.Fatal("canceled lookup returned rating")
	}
	s.provider.(*znanylekarz.Client).Transport = base
	if r := s.ForWatch(ctx, enabled, watch); r != nil || calls.Load() != 0 {
		t.Fatal("stale preferences bypassed opt-out")
	}
	if _, err := db.UpdateRatings(ctx, enabled.ID, domain.RatingChanges{Enabled: new(true)}); err != nil {
		t.Fatal(err)
	}
	if r := s.ForWatch(ctx, enabled, watch); r == nil || calls.Load() != 1 {
		t.Fatal("cancellation was cached")
	}
}

func TestProviderCooldownAppliesToQueuedRequests(t *testing.T) {
	s, _, _ := testService(t, http.StatusTooManyRequests, "")
	var requests atomic.Int32
	s.provider.(*znanylekarz.Client).Transport = transport(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{StatusCode: http.StatusTooManyRequests, Body: http.NoBody}, nil
	})
	items := []domain.AppointmentHistory{watchItem(watch), watchItem(watch), watchItem(watch)}
	items[1].DoctorName = "Anna Kowalska"
	items[2].DoctorName = "Jan Nowak"
	s.Enrich(t.Context(), enabled, items)
	if requests.Load() != 1 {
		t.Fatalf("requests despite cooldown: %d", requests.Load())
	}
}

type optOutBody struct {
	io.ReadCloser
	onClose func()
}

func (b optOutBody) Close() error {
	b.onClose()
	return b.ReadCloser.Close()
}

func TestOptOutDoesNotDiscardProviderCooldown(t *testing.T) {
	s, _, _ := testService(t, http.StatusTooManyRequests, "")
	s.provider.(*znanylekarz.Client).Transport = transport(func(r *http.Request) (*http.Response, error) {
		// The provider's status is already known when the adapter closes the body.
		body := optOutBody{http.NoBody, func() {
			s.SettingsChanged(enabled.ID, domain.RatingChanges{Enabled: new(false)})
		}}
		return &http.Response{StatusCode: http.StatusTooManyRequests, Body: body}, nil
	})
	if r := s.ForWatch(t.Context(), enabled, watch); r != nil || s.retryAfter.Load() < time.Now().Add(59*time.Minute).Unix() {
		t.Fatal("cancellation lost the provider's 429")
	}
}

type unavailableCache struct{ Store }

func (unavailableCache) DoctorProfile(context.Context, string, string, time.Time) (string, error) {
	return "", errors.New("profile cache unavailable")
}

func TestCacheOutageSuppressesProviderLookup(t *testing.T) {
	s := New(t.Context(), unavailableCache{}, &znanylekarz.Client{})
	s.provider.(*znanylekarz.Client).Transport = transport(func(*http.Request) (*http.Response, error) {
		t.Error("external lookup on cache outage")
		return nil, errors.New("offline")
	})
	if got := s.ForWatch(t.Context(), enabled, watch); got != nil {
		t.Fatalf("unexpected rating: %v", got)
	}
}

func TestCloseDrainsSharedLookupAfterDisplayCancellation(t *testing.T) {
	s, _, _ := testService(t, 200, sample)
	started, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	s.provider.(*znanylekarz.Client).Transport = transport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		close(cancelled)
		<-release
		return nil, r.Context().Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	display := make(chan struct{})
	go func() { defer close(display); s.ForWatch(ctx, enabled, watch) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("lookup did not start")
	}
	cancel()
	<-display
	closed := make(chan struct{})
	go func() { s.Close(); close(closed) }()
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("lookup was not cancelled")
	}
	select {
	case <-closed:
		t.Fatal("Close returned before the transport exited")
	default:
	}
	unblock()
	<-closed
	if s.startLookup(func() { t.Error("new worker after shutdown") }) {
		t.Fatal("accepted lookup after shutdown")
	}
	s.Close()
}
