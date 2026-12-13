package core

import (
	"context"
	"crypto/rand"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// CreateInvite returns a new secret once. Only an active administrator can
// choose the usage and expiry limits. Storage persists its digest.
func (s *Session) CreateInvite(ctx context.Context, maxUses int, expires *time.Time) (string, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	return CreateInvite(ctx, s.h.DB, u, maxUses, expires)
}

func CreateInvite(ctx context.Context, db store.Membership, u model.User, maxUses int, expires *time.Time) (string, error) {
	if !u.IsActive() || !u.IsAdmin() {
		return "", watches.ErrForbidden
	}
	if maxUses < 1 || expires != nil && !expires.After(time.Now()) {
		return "", watches.ErrInvalid
	}
	code := rand.Text()
	if err := db.CreateInvite(ctx, code, u.ID, maxUses, expires); err != nil {
		return "", err
	}
	return code, nil
}

// RedeemInvite authenticates an already provisioned pending identity before a
// regular Session can be opened. Issuer and subject come from the trusted host.
func (e *Engine) RedeemInvite(ctx context.Context, issuer, subject, code string) (bool, error) {
	ctx, done, err := e.host.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer done()
	u, err := e.host.DB.ResolveIdentity(ctx, issuer, subject)
	if err != nil {
		return false, err
	}
	return RedeemInvite(ctx, e.host.DB, u, code)
}

func RedeemInvite(ctx context.Context, db store.Membership, u model.User, code string) (bool, error) {
	if u.Status != model.UserStatusPendingInvite || strings.TrimSpace(code) == "" {
		return false, watches.ErrForbidden
	}
	return db.RedeemInviteForUser(ctx, code, u.ID)
}

// CancelLogin interrupts an uncommitted password attempt for this account.
func (s *Session) CancelLogin(ctx context.Context) error {
	_, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	s.h.DB.CancelActiveCredentialAttempt(u.ID)
	return nil
}

// Disconnect removes stored credentials and pauses searches. No external
// appointment is cancelled. Browser sign-out remains a provider operation.
func (s *Session) Disconnect(ctx context.Context) error {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	return Disconnect(ctx, s.h.DB, u)
}

type LoginRemoval interface {
	CancelActiveCredentialAttempt(int64)
	DeleteLuxMedAccount(context.Context, int64) error
}

func Disconnect(ctx context.Context, db LoginRemoval, u model.User) error {
	if !u.IsActive() {
		return watches.ErrForbidden
	}
	db.CancelActiveCredentialAttempt(u.ID)
	return db.DeleteLuxMedAccount(ctx, u.ID)
}

func (s *Session) Watch(ctx context.Context, id int64) (model.Watch, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return model.Watch{}, err
	}
	defer done()
	return s.h.Watches.Get(ctx, u, id)
}

func (s *Session) Referrals(ctx context.Context) ([]model.Procedure, error) {
	return catalog(ctx, s, func(ctx context.Context, c portal.Client) ([]model.Procedure, error) {
		p, ok := c.(portal.Referrals)
		if !ok {
			return nil, portal.ErrUnsupported
		}
		return p.GetReferredProcedures(ctx)
	})
}
