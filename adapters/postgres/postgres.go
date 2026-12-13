// Package postgres opens Watcher's PostgreSQL storage. Use a dedicated schema
// with its own search path. Startup refuses unversioned application data.
package postgres

import (
	"context"

	"github.com/maksimsurmach/luxmed-watcher/internal/storage"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
)

// DB implements the shared contracts while exposing PostgreSQL maintenance.
type DB = storage.DB

var _ store.EngineBackend = (*DB)(nil)

func Open(ctx context.Context, dsn string) (*DB, error) {
	return storage.OpenPostgres(ctx, dsn)
}
