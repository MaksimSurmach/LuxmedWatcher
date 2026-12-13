package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
)

const ownerSchema = `
CREATE TABLE engine_owner (
	singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
	owner_id TEXT NOT NULL,
	epoch BIGINT NOT NULL,
	expires_at BIGINT NOT NULL
);
INSERT INTO engine_owner VALUES(1, '', 0, 0);
`

const leaseSeconds = 60

// The database clock is authoritative. SQLite uses an immediate write
// transaction. PostgreSQL uses a shared row lock on the lease for the
// lifetime of each write transaction, serializing handoff against commits.
type guardedDB struct {
	*sql.DB
	postgres  bool
	acquireMu sync.Mutex
	owner     atomic.Pointer[engineOwner]
}

func (g *guardedDB) nowSQL() string {
	if g.postgres {
		return "CAST(FLOOR(EXTRACT(EPOCH FROM clock_timestamp())) AS BIGINT)"
	}
	return "unixepoch()"
}

type engineOwner struct {
	db    *guardedDB
	id    string
	epoch int64
}

// AcquireOwner deliberately does not steal expired leases. An old instance
// could be making an external booking despite being cut off from the database.
func (db *DB) AcquireOwner(ctx context.Context) (store.Owner, error) {
	g := db.sql
	// A released handle may still be referenced by delayed operations. Binding
	// it to a new epoch would silently authorize those operations again.
	g.acquireMu.Lock()
	defer g.acquireMu.Unlock()
	if g.owner.Load() != nil {
		return nil, fmt.Errorf("%w: reopen the database for a new engine", store.ErrOwnerBusy)
	}
	o := &engineOwner{db: g, id: rand.Text()}
	err := g.DB.QueryRowContext(ctx, `UPDATE engine_owner SET owner_id=$1,epoch=epoch+1,expires_at=`+g.nowSQL()+`+$2
		WHERE singleton=1 AND owner_id='' RETURNING epoch`, o.id, leaseSeconds).Scan(&o.epoch)
	if errors.Is(err, sql.ErrNoRows) {
		var epoch int64
		var expired bool
		if err := g.DB.QueryRowContext(ctx, "SELECT epoch,expires_at<="+g.nowSQL()+" FROM engine_owner WHERE singleton=1").Scan(&epoch, &expired); err != nil {
			return nil, err
		}
		if expired {
			return nil, fmt.Errorf("%w: epoch %d expired; verify the previous instance stopped before setting WATCHER_RECOVER_OWNER_EPOCH=%d once", store.ErrOwnerBusy, epoch, epoch)
		}
		return nil, fmt.Errorf("%w (epoch %d)", store.ErrOwnerBusy, epoch)
	}
	if err != nil {
		return nil, err
	}
	g.owner.Store(o)
	return o, nil
}

// RecoverOwner is an explicit operator action. An old recovery setting cannot
// revoke a newer lease or one that the incumbent has successfully renewed.
func (db *DB) RecoverOwner(ctx context.Context, expiredEpoch int64) error {
	g := db.sql
	return checkOwnershipWrite(g.DB.ExecContext(ctx, "UPDATE engine_owner SET owner_id='',expires_at=0 WHERE singleton=1 AND epoch=$1 AND owner_id<>'' AND expires_at<="+g.nowSQL(), expiredEpoch))
}

func (o *engineOwner) renew(ctx context.Context) error {
	now := o.db.nowSQL()
	return checkOwnershipWrite(o.db.DB.ExecContext(ctx, "UPDATE engine_owner SET expires_at="+now+"+$1 WHERE singleton=1 AND owner_id=$2 AND epoch=$3 AND expires_at>"+now, leaseSeconds, o.id, o.epoch))
}

func checkOwnershipWrite(r sql.Result, err error) error {
	err = requireOneRow(r, err)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrOwnerLost
	}
	return err
}

func (o *engineOwner) Run(ctx context.Context) error {
	ticker := time.NewTicker(leaseSeconds * time.Second / 3)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			heartbeat, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := o.renew(heartbeat)
			cancel()
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				return fmt.Errorf("renew engine owner: %w", err)
			}
		}
	}
}

// The handle stays bound to its old epoch after release. Late work cannot
// silently become an unowned database write.
func (o *engineOwner) Release(ctx context.Context) error {
	return checkOwnershipWrite(o.db.DB.ExecContext(ctx, "UPDATE engine_owner SET owner_id='',expires_at=0 WHERE singleton=1 AND owner_id=$1 AND epoch=$2", o.id, o.epoch))
}

func (g *guardedDB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	tx, err := g.DB.BeginTx(ctx, opts)
	if err != nil || opts != nil && opts.ReadOnly {
		return tx, err
	}
	if err := g.fence(ctx, tx); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (g *guardedDB) fence(ctx context.Context, tx *sql.Tx) error {
	q := "SELECT owner_id,epoch,expires_at>" + g.nowSQL() + " FROM engine_owner WHERE singleton=1"
	if g.postgres {
		q += " FOR SHARE"
	}
	var id string
	var epoch int64
	var valid bool
	if err := tx.QueryRowContext(ctx, q).Scan(&id, &epoch, &valid); err != nil {
		return err
	}
	owner := g.owner.Load()
	// An unbound handle can perform offline maintenance only while idle.
	if owner == nil && id == "" {
		return nil
	}
	if owner == nil || owner.id != id || owner.epoch != epoch || !valid {
		return store.ErrOwnerLost
	}
	return nil
}

func (g *guardedDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	tx, err := g.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return r, tx.Commit()
}

type scanFunc func(...any) error

func (scan scanFunc) Scan(dest ...any) error { return scan(dest...) }

// Single-row mutations use RETURNING. Commit after consuming their result.
// Repository reads use SELECT. All other statements go through BeginTx.
func (g *guardedDB) QueryRowContext(ctx context.Context, query string, args ...any) scanner {
	if strings.HasPrefix(strings.TrimSpace(query), "SELECT ") {
		return g.DB.QueryRowContext(ctx, query, args...)
	}
	return scanFunc(func(dest ...any) error {
		tx, err := g.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err = tx.QueryRowContext(ctx, query, args...).Scan(dest...); err != nil {
			return err
		}
		return tx.Commit()
	})
}

func (g *guardedDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if !strings.HasPrefix(strings.TrimSpace(query), "SELECT ") {
		return nil, errors.New("batch mutations require a write transaction")
	}
	return g.DB.QueryContext(ctx, query, args...)
}

// claimFence adds the epoch lock directly to an INSERT ... SELECT. Unlike a
// separate explicit transaction this preserves the reconnect protocol's
// ability to reconcile a committed statement whose result was never received.
func (g *guardedDB) claimFence(args *[]any) string {
	predicate := "owner_id=''"
	if owner := g.owner.Load(); owner != nil {
		predicate = fmt.Sprintf("owner_id=$%d AND epoch=$%d AND expires_at>%s", len(*args)+1, len(*args)+2, g.nowSQL())
		*args = append(*args, owner.id, owner.epoch)
	}
	if g.postgres {
		predicate += " FOR SHARE"
	}
	return " AND EXISTS (SELECT 1 FROM engine_owner WHERE singleton=1 AND " + predicate + ")"
}
