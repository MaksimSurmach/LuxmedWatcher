package core

import (
	"context"
	"errors"

	"github.com/maksimsurmach/luxmed-watcher/watcher/access"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// ViewerIssuer must bind the short-lived result to the adapter's own verified
// session and the supplied profile. It must not log the result.
type ViewerIssuer func(context.Context, int64) (string, error)

func workers(cfg Config) (map[int64]portal.Browser, error) {
	for id, worker := range cfg.Workers {
		if id <= 0 || id > 1<<53-1 || worker == nil {
			return nil, errors.New("invalid browser profile")
		}
	}
	return portal.Profiles(cfg.Workers), nil
}

type LoginMode struct {
	Revisions                                    model.CredentialRevisions
	SavedLogin, HasCredentials, BrowserAvailable bool
}

func (s *Session) LoginMode(ctx context.Context) (LoginMode, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return LoginMode{}, err
	}
	defer done()
	r, saved, stored, err := s.h.DB.BrowserLoginMode(ctx, u.ID)
	return LoginMode{Revisions: r, SavedLogin: saved, HasCredentials: stored, BrowserAvailable: s.workers[u.ProfileKey] != nil}, err
}

// SignInAttempt allows a concurrent, explicit browser choice to supersede
// the same password submission. Use a fresh opaque attempt ID per submission.
func (s *Session) SignInAttempt(ctx context.Context, creds portal.Credentials, id string) error {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	if len(id) == 0 || len(id) > 64 {
		return watches.ErrInvalid
	}
	return s.h.Runner.SaveCredentialsForAttempt(ctx, u, creds, id)
}

// ChooseBrowser switches login mode only with the user's observed revisions.
// Reopening a viewer is separate and never changes the chosen login mode.
func (s *Session) ChooseBrowser(ctx context.Context, mode LoginMode, attemptID string) error {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	if s.workers[u.ProfileKey] == nil || len(attemptID) > 64 {
		return watches.ErrInvalid
	}
	choice := s.h.DB.SelectBrowserLogin(u.ID, attemptID, mode.Revisions, mode.SavedLogin)
	return s.h.DB.ChooseBrowserLogin(ctx, u, choice)
}

func (s *Session) ViewerTicket(ctx context.Context) (string, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	if s.workers[u.ProfileKey] == nil || s.viewer == nil {
		return "", watches.ErrForbidden
	}
	_, saved, _, err := s.h.DB.BrowserLoginMode(ctx, u.ID)
	if err != nil {
		return "", err
	}
	if saved {
		return "", access.ErrCredentialsChanged
	}
	return s.viewer(ctx, u.ProfileKey)
}

type SessionCheck struct{ VerificationPending, NoSavedSearches bool }

func (s *Session) VerifyLogin(ctx context.Context) (SessionCheck, error) {
	ctx, u, done, err := s.begin(ctx)
	if err != nil {
		return SessionCheck{}, err
	}
	defer done()
	state, err := s.h.Runner.CheckBrowserSession(ctx, u)
	return SessionCheck{state.VerificationPending, state.NoSavedSearches}, err
}
