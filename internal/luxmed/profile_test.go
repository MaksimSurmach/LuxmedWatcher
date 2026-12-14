package luxmed

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
)

type fakeProfilePortal func(http.ResponseWriter, *http.Request)

func (f fakeProfilePortal) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	w := httptest.NewRecorder()
	w.Header().Set("Content-Type", "application/json")
	f(w, req)
	return w.Result(), nil
}

func profileJWT(exp int64) string {
	return "." + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, exp)) + "."
}

func profileFixture(t *testing.T, exp int64, handler fakeProfilePortal) (*Browser, string) {
	t.Helper()
	dir := t.TempDir()
	account := filepath.Join(dir, "7")
	if err := os.Mkdir(account, 0700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(account, stateFile)
	data := fmt.Sprintf(`{"accountId":"7","storageState":{"cookies":[
		{"name":"Authorization-Token","value":%q,"domain":"portalpacjenta.luxmed.pl","path":"/","expires":-1,"secure":true,"httpOnly":true,"sameSite":"Lax"},
		{"name":"RefreshToken","value":"before","domain":".luxmed.pl","path":"/","expires":-1,"secure":true,"httpOnly":true,"sameSite":"Lax"},
		{"name":"Other","value":"foreign","domain":"other.invalid","path":"/","expires":-1}
	],"origins":[{"origin":"https://example.invalid","localStorage":[{"name":"x","value":"preserved"}]}]}}`, profileJWT(exp))
	if err := os.WriteFile(name, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	b := NewProfileBrowser(dir, 7, new(sync.Mutex))
	b.profile.upstream = handler
	return b, name
}

func TestProfileRenewalPersistsBeforeRead(t *testing.T) {
	now := time.Now().Unix()
	for i, expire := range []int64{now - 10, now + 100} {
		var path string
		var b *Browser
		var calls []string
		b, path = profileFixture(t, expire, func(w http.ResponseWriter, r *http.Request) {
			calls = append(calls, r.URL.Path)
			if b.profile.guard.TryLock() {
				t.Fatal("unlocked during request")
			}
			if r.Header.Get("X-Requested-With") != "XMLHttpRequest" || strings.Contains(r.Header.Get("Cookie"), "foreign") {
				t.Fatal("bad portal headers")
			}
			if r.URL.Path == refreshURL {
				w.Header().Add("Set-Cookie", "Authorization-Token="+profileJWT(now+600)+"; Path=/; Secure; HttpOnly")
				w.Header().Add("Set-Cookie", "RefreshToken=rotated; Path=/; Secure; Domain=luxmed.pl")
				return
			}
			if r.URL.Path != CitiesURL {
				t.Fatalf("unexpected resource %s", r.URL.Path)
			}
			if expire > now && len(calls) == 1 {
				http.Redirect(w, r, LoginURL, 302)
				return
			}
			if c, err := r.Cookie("RefreshToken"); err != nil || c.Value != "rotated" {
				t.Fatal("renewed cookie missing")
			}
			data, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), "rotated") || !strings.Contains(string(data), "preserved") {
				t.Fatal("lost browser state")
			}
			fmt.Fprint(w, `[{"id":123}]`)
		})
		if !b.SupportsBackgroundRenewal() {
			t.Fatal("renewal disabled")
		}
		if err := b.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		cities, err := b.Client().GetCities(t.Context())
		if err != nil || len(cities) != 1 || cities[0].ID != 123 || len(calls) != 3+i {
			t.Fatalf("reuse: %v, paths %v", err, calls)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("insecure file mode")
		}
	}
}

func TestProfileRejectedRefreshPreservesState(t *testing.T) {
	b, name := profileFixture(t, time.Now().Unix()-10, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != refreshURL {
			t.Fatal("unexpected resource")
		}
		w.Header().Set("Set-Cookie", "RefreshToken=; Max-Age=0; Path=/; Domain=luxmed.pl")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(429)
	})
	before, _ := os.ReadFile(name)
	err := b.Check(t.Context())
	if !errors.Is(err, ErrUnavailable) || RetryAfter(err) != time.Minute {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(name)
	if string(before) != string(after) {
		t.Fatal("replaced profile after rejected renewal")
	}
}

func TestProfileBookingNeverReplaysConfirmation(t *testing.T) {
	for _, tc := range []struct {
		status    int
		preflight bool
		want      error
	}{{200, false, nil}, {401, false, ErrBookingUnknown}, {409, false, ErrBookingUnknown}, {429, true, ErrBookingNotSent}} {
		preflights, confirms := 0, 0
		b, _ := profileFixture(t, time.Now().Unix()+600, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == XsrfTokenURL {
				preflights++
				if preflights == 2 && tc.preflight {
					w.WriteHeader(tc.status)
					return
				}
				fmt.Fprint(w, `{"token":"synthetic"}`)
				return
			}
			if r.Method != "POST" || r.Header.Get("XSRF-TOKEN") != "synthetic" {
				t.Fatal("missing XSRF")
			}
			body, _ := io.ReadAll(r.Body)
			switch r.URL.Path {
			case lockTermURL:
				fmt.Fprint(w, `{"hasErrors":false,"value":{"temporaryReservationId":72,"valuations":[{"valuationType":1,"price":0}]}}`)
			case confirmTermURL:
				confirms++
				if !strings.Contains(string(body), `"temporaryReservationId":72`) {
					t.Fatal("wrong confirmation")
				}
				w.Header().Set("X-Luxmed-Booking-Not-Sent", "1")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, `{"hasErrors":false,"value":{"reservationId":123}}`)
			case releaseTermURL:
				if !tc.preflight {
					t.Fatal("released after ambiguous confirmation")
				}
			default:
				t.Fatalf("unexpected request %s", r.URL.Path)
			}
		})
		id, err := b.Client().BookAppointment(t.Context(), domain.Appointment{DateTime: time.Now().Add(time.Hour), BookingDetails: []byte(`{"scheduleId":42}`)})
		if !errors.Is(err, tc.want) || tc.want == nil && id != "123" || tc.preflight && confirms != 0 || !tc.preflight && confirms != 1 {
			t.Fatalf("status %d: id=%q err=%v confirms=%d", tc.status, id, err, confirms)
		}
	}
}

func TestProfileIsolation(t *testing.T) {
	b, name := profileFixture(t, time.Now().Unix()+600, func(http.ResponseWriter, *http.Request) { t.Fatal("contacted portal") })
	if _, err := b.ViewerLink(t.Context(), "en"); err == nil {
		t.Fatal("issued viewer link")
	}
	b.profile.guard.Lock()
	if err := b.Check(t.Context()); !errors.Is(err, ErrBrowserBusy) {
		t.Fatal(err)
	}
	b.profile.guard.Unlock()
	p := b.profile
	p.id = 8
	if err := b.Check(t.Context()); !errors.Is(err, ErrAuthentication) {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(name), filepath.Join(p.dir, "8")); err != nil {
		t.Fatal(err)
	}
	rejected := func() {
		t.Helper()
		if _, err := b.Client().request(t.Context(), "GET", "/session", nil); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("unsafe state: %v", err)
		}
	}
	rejected()
	if err := os.Mkdir(filepath.Join(p.dir, "9"), 0700); err != nil {
		t.Fatal(err)
	}
	p.id = 9
	data, _ := os.ReadFile(name)
	if err := os.WriteFile(filepath.Join(p.dir, "9", stateFile), data, 0600); err != nil {
		t.Fatal(err)
	}
	rejected()
	p.id = 7
	if err := os.Chmod(name, 0644); err != nil {
		t.Fatal(err)
	}
	rejected()
	if err := os.Chmod(name, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(name, name+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(stateFile+".real", name); err != nil {
		t.Fatal(err)
	}
	rejected()
}

func TestProfileRejectsStaleRenewalAndOversizeWrite(t *testing.T) {
	exp := time.Now().Unix() - 60
	var calls int
	b, name := profileFixture(t, exp, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != refreshURL {
			t.Fatal("fetched resource after invalid renewal")
		}
		w.Header().Add("Set-Cookie", "Authorization-Token="+profileJWT(exp)+"; Path=/")
		w.Header().Add("Set-Cookie", "RefreshToken=invalid; Path=/; Domain=luxmed.pl")
	})
	before, _ := os.ReadFile(name)
	client := b.Client()
	if _, err := client.request(t.Context(), "GET", "/session", nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unchanged expiry accepted: %v", err)
	}
	for _, request := range []struct {
		path string
		body string
	}{
		{confirmTermURL, "{}" + strings.Repeat(" ", 16383)},
		{confirmTermURL, "[]"},
		{releaseTermURL + "?reservationId=1&extra=1", "{}"},
		{LoginURL, "{}"},
	} {
		_, err := client.request(t.Context(), "POST", request.path, []byte(request.body))
		if status, ok := errors.AsType[*responseError](err); !ok || !status.bookingNotSent || status.StatusCode/100 != 4 {
			t.Fatalf("expected local rejection: %v", err)
		}
	}
	after, _ := os.ReadFile(name)
	if calls != 1 || string(before) != string(after) {
		t.Fatal("unexpected portal call or profile mutation")
	}
}

func TestProfileKeepsRotatedRefreshWithoutReplayingRejectedRequest(t *testing.T) {
	exp := time.Now().Unix() + 300
	reads := 0
	b, file := profileFixture(t, exp, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != refreshURL {
			reads++
			w.WriteHeader(401)
			return
		}
		w.Header().Add("Set-Cookie", "Authorization-Token="+profileJWT(exp)+"; Path=/; Secure")
		w.Header().Add("Set-Cookie", "RefreshToken=rotated; Path=/; Secure; Domain=luxmed.pl")
	})
	_, err := b.Client().request(t.Context(), "GET", "/session", nil)
	data, readErr := os.ReadFile(file)
	if !errors.Is(err, ErrUnavailable) || reads != 1 || readErr != nil || !strings.Contains(string(data), "rotated") {
		t.Fatalf("rotation lost or resource retried: %v, reads=%d, fileErr=%v", err, reads, readErr)
	}
}

func TestProfileConfirmDialFailureIsKnownUnsent(t *testing.T) {
	var b *Browser
	var dials int
	b, _ = profileFixture(t, time.Now().Unix()+300, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"token":"synthetic"}`)
		b.profile.upstream = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			dials++
			return nil, errors.New("offline")
		}}
	})
	_, err := b.Client().request(t.Context(), "POST", confirmTermURL, []byte("{}"))
	if status, ok := errors.AsType[*responseError](err); !ok || !status.bookingNotSent || dials != 1 {
		t.Fatalf("dial failure: %v, dials=%d", err, dials)
	}
}

func TestProfileKeepsSuccessfulPreflightCookiesOnFailedConfirmation(t *testing.T) {
	b, file := profileFixture(t, time.Now().Unix()+300, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case XsrfTokenURL:
			w.Header().Add("Set-Cookie", "RefreshToken=rotated; Path=/; Secure; Domain=luxmed.pl")
			fmt.Fprint(w, `{"token":"synthetic"}`)
		case confirmTermURL:
			w.Header().Add("Set-Cookie", "RefreshToken=rejected; Path=/; Secure; Domain=luxmed.pl")
			w.WriteHeader(500)
		default:
			t.Fatal("unexpected request")
		}
	})
	_, err := b.Client().request(t.Context(), "POST", confirmTermURL, []byte("{}"))
	status, ok := errors.AsType[*responseError](err)
	data, readErr := os.ReadFile(file)
	if !ok || status.StatusCode != 500 || status.bookingNotSent || readErr != nil ||
		!strings.Contains(string(data), "rotated") || strings.Contains(string(data), "rejected") {
		t.Fatal("preflight cookies lost or ambiguous confirmation marked safe to repeat")
	}
}

func TestProfileSaveFailurePreservesPortalBackoff(t *testing.T) {
	var file string
	var b *Browser
	b, file = profileFixture(t, time.Now().Unix()+300, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == XsrfTokenURL {
			w.Header().Add("Set-Cookie", "RefreshToken=rotated; Path=/; Secure; Domain=luxmed.pl")
			fmt.Fprint(w, `{"token":"synthetic"}`)
			return
		}
		// Force atomic replacement to fail after loading the profile.
		if r.URL.Path == confirmTermURL {
			if err := os.Rename(file, file+".bak"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(file, 0700); err != nil {
				t.Fatal(err)
			}
		}
		w.Header().Set("Retry-After", "90")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	_, err := b.Client().request(t.Context(), "POST", confirmTermURL, []byte("{}"))
	status, ok := errors.AsType[*responseError](err)
	if !ok || status.StatusCode != 429 || status.RetryAfter != 90*time.Second || status.bookingNotSent {
		t.Fatal("profile error masked the portal response or allowed an unsafe retry")
	}
}
