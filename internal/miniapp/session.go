package miniapp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"strings"
	"sync"
	"time"
)

const dashboardSessionLifetime = time.Hour

// Dashboard sessions are held in the Mini App's memory and expire on app restart.
type sessions struct {
	mu  sync.RWMutex
	key [32]byte
}

func newSessions() sessions {
	var key [32]byte
	rand.Read(key[:])
	return sessions{key: key}
}

func (s *sessions) revokeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	rand.Read(s.key[:])
}

func (s *sessions) issue(id int64, now time.Time) string {
	var data [16]byte
	binary.BigEndian.PutUint64(data[:8], uint64(id))
	binary.BigEndian.PutUint64(data[8:], uint64(now.Add(dashboardSessionLifetime).Unix()))
	s.mu.RLock()
	defer s.mu.RUnlock()
	mac := hmac.New(sha256.New, s.key[:])
	mac.Write(data[:])
	return base64.RawURLEncoding.EncodeToString(mac.Sum(data[:]))
}

func (s *sessions) verify(authorization string, now time.Time) (int64, bool) {
	token, ok := strings.CutPrefix(authorization, "Bearer ")
	if !ok || len(token) != base64.RawURLEncoding.EncodedLen(16+sha256.Size) {
		return 0, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != 16+sha256.Size {
		return 0, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	mac := hmac.New(sha256.New, s.key[:])
	mac.Write(raw[:16])
	if !hmac.Equal(raw[16:], mac.Sum(nil)) {
		return 0, false
	}
	id := int64(binary.BigEndian.Uint64(raw[:8]))
	until := time.Unix(int64(binary.BigEndian.Uint64(raw[8:16])), 0)
	return id, id > 0 && now.Before(until)
}
