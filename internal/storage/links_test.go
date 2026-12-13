package storage

import (
	"context"
	"testing"
)

func TestSecondaryLogins(t *testing.T) {
	testStores(t, func(t *testing.T, ctx context.Context, db *DB) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		a, err := db.ProvisionIdentity(ctx, "local", "a", 0, "en")
		must(err)
		b, err := db.ProvisionIdentity(ctx, "local", "b", 0, "en")
		must(err)
		start := func(target string) error { return db.StartLink(ctx, a.ID, "local", "a", "chat", target, "digest") }
		must(start("old"))
		if _, err = db.sql.ExecContext(ctx, "UPDATE link_challenges SET expires_unix=0"); err != nil {
			t.Fatal(err)
		}
		if db.AcceptLink(ctx, "chat", "old", "digest") == nil {
			t.Fatal("expired link")
		}
		must(start("new"))
		if db.AcceptLink(ctx, "chat", "wrong", "digest") == nil || db.AcceptLink(ctx, "chat", "new", "wrong") == nil {
			t.Fatal("unbound proof")
		}
		accepted := make(chan error, 2)
		for range 2 {
			go func() { accepted <- db.AcceptLink(ctx, "chat", "new", "digest") }()
		}
		if (<-accepted == nil) == (<-accepted == nil) {
			t.Fatal("expected exactly one confirmation")
		}
		u, err := db.ResolveIdentity(ctx, "chat", "new")
		must(err)
		if u.ID != a.ID {
			t.Fatal("wrong owner")
		}
		if db.StartLink(ctx, u.ID, "chat", "new", "sms", "x", "y") == nil || db.RevokeLink(ctx, b.ID, "local", "b", "chat", "new") == nil {
			t.Fatal("unauthorized mutation")
		}
		must(db.RevokeLink(ctx, a.ID, "local", "a", "chat", "new"))
		if _, err = db.ResolveIdentity(ctx, "chat", "new"); err == nil || start("new") == nil {
			t.Fatal("revocation not permanent")
		}
	})
}
