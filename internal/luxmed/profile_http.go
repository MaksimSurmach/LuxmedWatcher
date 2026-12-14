package luxmed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const refreshURL = "/PatientPortal/NewPortal/Token/Refresh"

type profileTransport struct {
	dir      string
	id       int64
	guard    *sync.Mutex
	upstream http.RoundTripper
}

var reservationID = regexp.MustCompile(`^[a-zA-Z0-9-]{1,128}$`)

func profileRoute(req *http.Request) bool {
	u := req.URL
	if u.Scheme+"://"+u.Host != portalURL || u.User != nil || u.RawPath != "" || len(u.RawQuery) > 4096 {
		return false
	}
	switch req.Method {
	case http.MethodGet:
		switch u.Path {
		case "/session", CitiesURL, ServiceVariantsGroupsURL, DoctorsAndFacilitiesURL, PopularServicesURL, ReferralServicesURL, TermsURL, oneDayTermsURL:
			return true
		default:
			return u.RequestURI() == RecentSearchesURL
		}
	case http.MethodPost:
		switch u.Path {
		case lockTermURL, confirmTermURL:
			return u.RawQuery == ""
		case releaseTermURL:
			return strings.HasPrefix(u.RawQuery, "reservationId=") && reservationID.MatchString(strings.TrimPrefix(u.RawQuery, "reservationId="))
		}
	}
	return false
}

// Only the local transport can signal contention or prove a write never left.
// Do not forward upstream headers, redirects or cookies to the outer client.
func (t *profileTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	booking := req.Method == http.MethodPost
	sent := false
	reply := func(status int, retry string, data []byte) (*http.Response, error) {
		h := make(http.Header)
		if retry != "" {
			h.Set("Retry-After", retry)
		}
		if booking && !sent {
			h.Set("X-Luxmed-Booking-Not-Sent", "1")
		}
		if sent && (status == 401 || status == 409) {
			status = 502
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(data)), Header: h, Request: req}, nil
	}
	if !profileRoute(req) || t.id <= 0 || t.dir == "" || t.guard == nil {
		return reply(404, "", nil)
	}
	if !t.guard.TryLock() {
		return reply(409, "", nil)
	}
	defer t.guard.Unlock()

	id := strconv.FormatInt(t.id, 10)
	root, err := openProfile(t.dir, id)
	var p storedProfile
	if err == nil {
		defer root.Close()
		err = p.load(root, id)
	}
	if errors.Is(err, os.ErrNotExist) {
		return reply(401, "", nil)
	}
	if err != nil {
		return reply(503, "", nil)
	}
	target := req.URL.RequestURI()
	if req.URL.Path == "/session" {
		target = CitiesURL
	}
	var payload []byte
	if booking {
		if req.Body == nil || req.Header.Get("Content-Type") != "application/json" {
			return reply(400, "", nil)
		}
		payload, err = io.ReadAll(io.LimitReader(req.Body, 16385))
		if err != nil || len(payload) > 16384 || !json.Valid(payload) || bytes.TrimSpace(payload)[0] != '{' {
			return reply(400, "", nil)
		}
		target = XsrfTokenURL
	}

	// At most one renewal, before the resource GET or after its rejection.
	exp := p.expiry(target)
	result := profileReply{status: http.StatusUnauthorized}
	if exp > time.Now().Unix() {
		result = t.fetch(req.Context(), &p, target, "", nil)
	}
	if result.status == 401 {
		previousRefresh := p.token("refreshtoken", refreshURL)
		if previousRefresh == "" {
			return reply(401, result.retry, nil)
		}
		renew := t.fetch(req.Context(), &p, refreshURL, "", nil)
		if renew.status != 200 {
			return reply(renew.status, renew.retry, nil)
		}
		// A rotated refresh token can accompany a still-valid access token
		// with the same expiry. Keep the rotation, but don't retry a rejected
		// resource unless the expiry advanced. Never persist an expired renewal.
		nextExpiry := p.expiry(target)
		if nextExpiry <= time.Now().Unix() {
			return reply(502, "", nil)
		}
		nextRefresh := p.token("refreshtoken", refreshURL)
		rotated := nextRefresh != "" && nextRefresh != previousRefresh
		if !rotated && nextExpiry <= exp {
			return reply(502, "", nil)
		}
		if err := p.save(root); err != nil || nextExpiry <= exp {
			return reply(502, "", nil)
		}
		result = t.fetch(req.Context(), &p, target, "", nil)
	}
	changed := result.changed
	if booking && result.status == 200 {
		var xsrf struct {
			Token string `json:"token"`
		}
		if json.Unmarshal(result.data, &xsrf) != nil || xsrf.Token == "" {
			return reply(502, "", nil)
		}
		result = t.fetch(req.Context(), &p, req.URL.RequestURI(), xsrf.Token, payload)
		sent = !result.notSent
	}
	// fetch applies cookies only for successful responses. Keep a successful
	// preflight's rotation even if the following booking POST fails.
	if changed || result.changed {
		// Preserve the original failure and Retry-After on a double failure.
		if err := p.save(root); err != nil && result.status == http.StatusOK {
			return reply(502, "", nil)
		}
	}
	if req.URL.Path == "/session" {
		result.data = nil
	}
	return reply(result.status, result.retry, result.data)
}

type profileReply struct {
	status  int
	retry   string
	data    []byte
	changed bool
	notSent bool
}

func (t *profileTransport) fetch(ctx context.Context, p *storedProfile, target, token string, payload []byte) profileReply {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	failed := profileReply{status: 502}
	method := http.MethodGet
	if payload != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, portalURL+target, bytes.NewReader(payload))
	if err != nil {
		return failed
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if payload != nil {
		req.Header.Set("XSRF-TOKEN", token)
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil
	}
	for _, c := range p.State.Cookies {
		if c.applies(req.URL.Path) {
			cookie := &http.Cookie{Name: c.Name, Value: c.Value}
			if cookie.Valid() != nil {
				return failed
			}
			req.AddCookie(cookie)
		}
	}
	// Only a failed connection attempt before GotConn proves no POST
	// was sent. An opaque transport error remains ambiguous.
	var started, connected atomic.Bool
	if payload != nil {
		req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			GetConn: func(string) { started.Store(true) },
			GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
		}))
	}
	resp, err := t.upstream.RoundTrip(req)
	if err != nil {
		failed.notSent = started.Load() && !connected.Load()
		return failed
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	if status >= 300 && status < 400 {
		u, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			return failed
		}
		u = req.URL.ResolveReference(u)
		if u.Scheme+"://"+u.Host != portalURL || !strings.HasSuffix(strings.ToLower(u.Path), "/account/login") {
			return failed
		}
		status = 401
	}
	if status != 200 {
		return profileReply{status: status, retry: resp.Header.Get("Retry-After")}
	}
	content := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(content, "text/html") || target != refreshURL && !strings.Contains(content, "json") || resp.ContentLength > maxResponseSize {
		return failed
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize+1))
	if err != nil || len(data) > maxResponseSize {
		return failed
	}
	updates := resp.Cookies()
	p.applyCookies(req.URL.Path, updates)
	return profileReply{status: status, data: data, changed: len(updates) > 0}
}
