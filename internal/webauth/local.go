package webauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Local is a single-owner sign-in. Only the private CLI can mint a code.
// State is intentionally ephemeral, including the active browser sessions.
type Local struct {
	Origin string
	mu     sync.Mutex
	code   [32]byte
	until  time.Time
	active map[[32]byte]time.Time
}

const (
	LocalIssuer       = "watcher:local"
	LocalSubject      = "owner"
	LocalCookie       = "watcher_local"
	SecureLocalCookie = "__Host-watcher_local"
)

func (s *Local) Issue() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	code := rand.Text()
	s.code = sha256.Sum256([]byte(code))
	s.until = time.Now().Add(10 * time.Minute)
	return code
}

func (s *Local) RevokeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.until = time.Time{}
	clear(s.active)
}

func (s *Local) CookieName() string {
	if strings.HasPrefix(s.Origin, "https://") {
		return SecureLocalCookie
	}
	return LocalCookie
}

func (s *Local) cookie(value string, age int) *http.Cookie {
	name := s.CookieName()
	return &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: age, HttpOnly: true, Secure: name == SecureLocalCookie, SameSite: http.SameSiteStrictMode}
}

func (s *Local) Login(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	if r.Method != http.MethodPost || r.Header.Get("Origin") != s.Origin {
		fail(w, http.StatusForbidden)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128))
	if err != nil {
		fail(w, http.StatusBadRequest)
		return
	}
	hash := sha256.Sum256(raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !now.Before(s.until) || subtle.ConstantTimeCompare(hash[:], s.code[:]) != 1 {
		fail(w, http.StatusUnauthorized)
		return
	}
	s.until = time.Time{}
	if s.active == nil {
		s.active = make(map[[32]byte]time.Time)
	}
	for key, expiry := range s.active {
		if !now.Before(expiry) {
			delete(s.active, key)
		}
	}
	if previous, err := r.Cookie(s.CookieName()); err == nil {
		delete(s.active, sha256.Sum256([]byte(previous.Value)))
	}
	token := rand.Text()
	s.active[sha256.Sum256([]byte(token))] = now.Add(defaultSessionTTL)
	http.SetCookie(w, s.cookie(token, int(defaultSessionTTL/time.Second)))
	w.WriteHeader(http.StatusNoContent)
}

func (*Local) Callback(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }

func (s *Local) Identity(r *http.Request) (Identity, bool) {
	cookie, err := r.Cookie(s.CookieName())
	if err != nil {
		return Identity{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	expiry := s.active[sha256.Sum256([]byte(cookie.Value))]
	if !time.Now().Before(expiry) {
		return Identity{}, false
	}
	return Identity{Issuer: LocalIssuer, Subject: LocalSubject, Expires: expiry}, true
}

func (s *Local) Logout(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	if r.Method != http.MethodPost || r.Header.Get("Origin") != s.Origin {
		fail(w, http.StatusForbidden)
		return
	}
	if cookie, err := r.Cookie(s.CookieName()); err == nil {
		s.mu.Lock()
		delete(s.active, sha256.Sum256([]byte(cookie.Value)))
		s.mu.Unlock()
	}
	http.SetCookie(w, s.cookie("", -1))
	w.WriteHeader(http.StatusNoContent)
}
