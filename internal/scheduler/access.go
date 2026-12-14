package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
)

// waitAccount waits for an in-flight operation without retrying any portal request.
func (r *Runner) waitAccount(ctx context.Context, userID int64) *accountCheck {
	for ctx.Err() == nil {
		state, done := r.acquireAccount(userID, false)
		if state != nil {
			return state
		}
		select {
		case <-done:
		case <-ctx.Done():
			return nil
		}
	}
	return nil
}

// WithLuxMedClient runs a catalog operation under the same account ownership and
// upstream backoff as scheduled searches. The client is only valid in operation.
func (r *Runner) WithLuxMedClient(
	ctx context.Context,
	user domain.User,
	operation func(portal.Client) error,
) error {
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	state := r.waitAccount(wait, user.ID)
	cancel()
	if state == nil {
		return portal.ErrBrowserBusy
	}
	defer r.releaseAccount(state)
	if time.Now().Before(state.retryAfter) {
		return portal.ErrUnavailable
	}
	browser := r.browsers[user.ProfileKey]
	account, err := r.db.LoginAccount(ctx, user.ID, browser != nil)
	switch {
	case errors.Is(err, sql.ErrNoRows) && browser != nil:
		err = operation(browser.PortalClient())
	case errors.Is(err, sql.ErrNoRows):
		return portal.ErrAuthentication
	case err == nil:
		var client portal.Client
		client, err = r.passwordClient(ctx, account, state)
		if err == nil {
			err = operation(client)
			err = r.recordPasswordAccessFailure(ctx, state, account, err)
		}
	}
	r.noteAccessFailure(state, err)
	return err
}

// SaveCredentials verifies a candidate within the gateway request budget. The
// revision check at commit gives a concurrent Chrome choice or logout priority.
func (r *Runner) SaveCredentials(ctx context.Context, user domain.User, creds portal.Credentials) error {
	return r.SaveCredentialsForAttempt(ctx, user, creds, "")
}

func (r *Runner) SaveCredentialsForAttempt(ctx context.Context, user domain.User, creds portal.Credentials, id string) error {
	attempt, err := r.db.StartCredentialAttempt(ctx, user, id)
	if errors.Is(err, store.ErrCredentialAttemptBusy) {
		return portal.ErrBrowserBusy
	}
	if err != nil {
		return err
	}
	return r.VerifyCredentialAttempt(user, creds, attempt)
}

// VerifyCredentialAttempt authenticates before saving. The scheduled search
// verifies access to protected results.
func (r *Runner) VerifyCredentialAttempt(
	user domain.User, creds portal.Credentials, attempt *store.CredentialAttempt,
) error {
	defer attempt.Finish()
	ctx, cancel := context.WithTimeout(attempt.Context(), 15*time.Second)
	defer cancel()
	state, _ := r.acquireAccount(user.ID, false)
	if state == nil {
		return portal.ErrBrowserBusy
	}
	defer r.releaseAccount(state)
	if time.Now().Before(state.retryAfter) {
		return portal.ErrUnavailable
	}

	current, err := r.db.UserByID(ctx, user.ID)
	if err != nil {
		return fmt.Errorf("load LuxMed credential owner: %w", err)
	}
	modeChanged := current.CredentialRevision != user.CredentialRevision
	saveCanceled := current.CredentialSaveRevision != user.CredentialSaveRevision
	if modeChanged || saveCanceled || !current.IsActive() {
		return store.ErrCredentialsChanged
	}
	if err := r.db.PrepareCredentialAttempt(ctx, r.cryptor, user, creds, attempt); err != nil {
		return err
	}
	client := r.newClient(r.rawPayloads)
	if client == nil {
		return portal.ErrUnavailable
	}
	// Leave time to commit and return a response after verification.
	probeCtx, stop := context.WithTimeout(ctx, 12*time.Second)
	err = client.Authenticate(probeCtx, creds)
	err = errors.Join(probeCtx.Err(), err)
	stop()
	if err != nil {
		r.noteAccessFailure(state, err)
		return err
	}
	sealed, err := r.db.SaveCredentialAttempt(ctx, attempt)
	if err != nil {
		return fmt.Errorf("save verified LuxMed credentials: %w", err)
	}
	state.useCredentialRevision(user.CredentialRevision + 1)
	state.client = client
	state.encryptedPassword = sealed
	state.authenticatedAt = time.Now()
	state.recoveryPending = false
	state.rejectedReconnectWatch = nil
	state.nextProbeFilter = 0
	return nil
}

func (r *Runner) noteAccessFailure(state *accountCheck, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state.applyRetryAfter(time.Now(), err)
}

func (r *Runner) recordPasswordAccessFailure(
	ctx context.Context,
	state *accountCheck,
	account domain.LuxMedAccount,
	err error,
) error {
	if !errors.Is(err, portal.ErrAuthentication) || errors.Is(err, portal.ErrUnavailable) {
		return err
	}
	state.client = nil
	state.recoveryPending = false
	if account.UserID != 0 && errors.Is(err, portal.ErrCredentialsRejected) {
		return errors.Join(err, r.recordAuthFailure(ctx, account))
	}
	return err
}
