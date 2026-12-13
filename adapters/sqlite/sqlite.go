// Package sqlite opens the embedded, single-engine Watcher database.
package sqlite

import (
	"context"

	"github.com/maksimsurmach/luxmed-watcher/internal/storage"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
)

// DB implements the shared contracts while exposing SQLite maintenance.
type DB = storage.DB

var _ store.EngineBackend = (*DB)(nil)

func Open(ctx context.Context, path string) (*DB, error) {
	return storage.Open(ctx, path)
}
