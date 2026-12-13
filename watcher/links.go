package watcher

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

func linkDigest(proof string) string {
	hash := sha256.Sum256([]byte(proof))
	return hex.EncodeToString(hash[:])
}

// BeginLink is available to the primary account. Hand the secret to the
// owner once, out of band. Never put it in a URL or telemetry.
func (s *Session) BeginLink(ctx context.Context, issuer, subject string) (string, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	if issuer == "telegram" || strings.TrimSpace(issuer) == "" || strings.TrimSpace(subject) == "" {
		return "", watches.ErrInvalid
	}
	proof := rand.Text()
	if err := s.h.DB.StartLink(ctx, u.ID, s.issuer, s.subject, issuer, subject, linkDigest(proof)); err != nil {
		return "", err
	}
	return proof, nil
}

// ConfirmLink requires a separately authenticated target. The trusted adapter
// derives issuer and subject from that login, never from the proof itself.
func (e *Engine) ConfirmLink(ctx context.Context, issuer, subject, proof string) error {
	ctx, done, err := e.host.Begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	return e.host.DB.AcceptLink(ctx, issuer, subject, linkDigest(proof))
}

// Unlink tombstones a secondary login. Reusing the subject would reactivate
// old sessions. Delivery subscriptions have their own lifecycle.
func (s *Session) Unlink(ctx context.Context, issuer, subject string) error {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	return s.h.DB.RevokeLink(ctx, u.ID, s.issuer, s.subject, issuer, subject)
}
