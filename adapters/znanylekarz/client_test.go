package znanylekarz

import (
	"net/http"
	"testing"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOnlyPublicProfileURL(t *testing.T) {
	calls := 0
	c := &Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.String() != "https://www.znanylekarz.pl/profil/anna-zuk" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.Body != nil {
			t.Fatal("unexpected data sent to profile provider")
		}
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://example.org/other"}}, Body: http.NoBody}, nil
	})}
	for _, key := range []string{"", "anna", "anna-zuk/other", "anna-zuk?city=x", "https://example.org", "anna-zuk#id", "anna-zuk"} {
		if _, err := c.Lookup(t.Context(), key); err == nil {
			t.Fatalf("accepted invalid key or redirect for %q", key)
		}
	}
	if calls != 1 {
		t.Fatalf("unexpected requests: %d", calls)
	}
}
