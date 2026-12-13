package store

import "context"

// Links binds a proof of possession to a target identity. Confirmation is
// single-use and can never transfer an identity from another account.
type Links interface {
	LinkedTelegram(ctx context.Context, owner int64, sourceIssuer, sourceSubject string) (int64, error)
	StartLink(ctx context.Context, owner int64, sourceIssuer, sourceSubject, issuer, subject, digest string) error
	AcceptLink(ctx context.Context, issuer, subject, digest string) error
	RevokeLink(ctx context.Context, owner int64, sourceIssuer, sourceSubject, issuer, subject string) error
}
