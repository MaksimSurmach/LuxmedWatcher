package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

type bindingStore interface {
	ProvisionIdentity(context.Context, string, string, int64, string) (model.User, error)
	BindWebLogin(context.Context, int64, string, string) (model.User, error)
	ResolveIdentity(context.Context, string, string) (model.User, error)
	IsPrimaryIdentity(context.Context, int64, string, string) (bool, error)
	ReconcileWebhooks(context.Context, map[int64]string) error
}

// Bindings are an operator-created allowlist. Matching an email, address or
// numeric subject never binds a provider identity to an existing user.
type Binding struct {
	Issuer     string `json:"issuer"`
	Subject    string `json:"subject"`
	Profile    int64  `json:"profile"`
	TelegramID int64  `json:"telegram_id,omitempty"`
	Webhook    string `json:"webhook,omitempty"`
}

func parseBindings(raw string) ([]Binding, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var rows []Binding
	if dec.Decode(&rows) != nil || dec.Decode(new(any)) != io.EOF || len(rows) == 0 {
		return nil, errors.New("WATCHER_IDENTITIES must be a non-empty JSON array")
	}
	subjects := map[[2]string]bool{}
	profiles := map[int64]bool{}
	targets := map[string]bool{}
	for i, b := range rows {
		pair := [2]string{b.Issuer, b.Subject}
		if b.TelegramID < 0 || b.TelegramID != 0 && b.Profile != b.TelegramID {
			return nil, fmt.Errorf("telegram_id requires its matching positive profile at entry %d", i)
		}
		if strings.TrimSpace(b.Issuer) == "" || strings.TrimSpace(b.Subject) == "" || b.Issuer == "telegram" || subjects[pair] || b.Profile < 0 || b.Profile > 9007199254740991 || b.Profile != 0 && profiles[b.Profile] || b.Webhook != "" && targets[b.Webhook] {
			return nil, fmt.Errorf("invalid or duplicate WATCHER_IDENTITIES entry %d", i)
		}
		subjects[pair], profiles[b.Profile], targets[b.Webhook] = true, true, true
	}
	return rows, nil
}

func (a *App) provision(ctx context.Context, db bindingStore) error {
	targets := make(map[int64]string)
	for i, b := range a.cfg.Bindings {
		var u model.User
		var err error
		if b.TelegramID > 0 {
			u, err = db.BindWebLogin(ctx, b.TelegramID, b.Issuer, b.Subject)
		} else {
			u, err = db.ProvisionIdentity(ctx, b.Issuer, b.Subject, b.Profile, a.cfg.DefaultLocale)
			if err == nil {
				var primary bool
				primary, err = db.IsPrimaryIdentity(ctx, u.ID, b.Issuer, b.Subject)
				if err == nil && !primary {
					return fmt.Errorf("explicit telegram_id required at entry %d", i)
				}
			}
		}
		if err != nil {
			return fmt.Errorf("provision identity %d: %w", i, err)
		}
		if u.ProfileKey != b.Profile {
			return fmt.Errorf("refusing to reassign profile at WATCHER_IDENTITIES entry %d", i)
		}
		if _, exists := targets[u.ID]; exists {
			return errors.New("duplicate webhook owner")
		}
		targets[u.ID] = b.Webhook
	}
	return db.ReconcileWebhooks(ctx, targets)
}

// Every dashboard request must satisfy the current operator allowlist, even
// when the database still holds a binding from an earlier deployment.
func (a *App) resolveWeb(db bindingStore) func(context.Context, string, string) (model.User, error) {
	return func(ctx context.Context, issuer, subject string) (model.User, error) {
		for _, b := range a.cfg.Bindings {
			if b.Issuer != issuer || b.Subject != subject {
				continue
			}
			u, err := db.ResolveIdentity(ctx, issuer, subject)
			if err != nil {
				return model.User{}, err
			}
			if !u.IsActive() || u.ProfileKey != b.Profile {
				break
			}
			primary, err := db.IsPrimaryIdentity(ctx, u.ID, issuer, subject)
			if err != nil {
				return model.User{}, err
			}
			if (primary && b.TelegramID == 0) || (!primary && b.TelegramID > 0 && u.TelegramUserID == b.TelegramID) {
				return u, nil
			}
			break
		}
		return model.User{}, sql.ErrNoRows
	}
}
