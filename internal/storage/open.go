package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/lib/pq"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/watcher/access"
	"github.com/maksimsurmach/luxmed-watcher/watcher/store"
	_ "modernc.org/sqlite"
)

type DB struct {
	sql                *guardedDB
	postgres           bool
	reconnectDirectory string
	*access.Coordinator
	pendingRejections sync.Map // reconnectJournalKey to an outcome awaiting a durable write
}

func Open(ctx context.Context, path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create SQLite directory: %w", err)
	}
	dsn := path + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate&_time_format=sqlite"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open SQLite: %w", err)
	}
	db.SetMaxOpenConns(1)
	return open(ctx, &DB{sql: &guardedDB{DB: db}, reconnectDirectory: path + ".reconnect"})
}

func OpenPostgres(ctx context.Context, dsn string) (*DB, error) {
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || len(u.Path) < 2 {
		return nil, errors.New("DATABASE_URL must be a valid PostgreSQL URL")
	}
	parameters, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, errors.New("DATABASE_URL contains invalid connection options")
	}
	if !parameters.Has("connect_timeout") {
		parameters.Set("connect_timeout", "5")
	}
	u.RawQuery = parameters.Encode()
	connector, err := pq.NewConnector(u.String())
	if err != nil {
		return nil, errors.New("DATABASE_URL contains invalid PostgreSQL connection options")
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(2)
	db.SetConnMaxIdleTime(5 * time.Minute)
	return open(ctx, &DB{sql: &guardedDB{DB: db, postgres: true}, postgres: true})
}

func open(ctx context.Context, db *DB) (*DB, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := db.sql.PingContext(ctx); err != nil {
		db.Close()
		if db.postgres {
			var pgErr *pq.Error
			if errors.As(err, &pgErr) {
				return nil, fmt.Errorf("connect to PostgreSQL (SQLSTATE %s)", pgErr.Code)
			}
			return nil, errors.New("could not connect to PostgreSQL; check DATABASE_URL and database availability")
		}
		return nil, fmt.Errorf("connect to SQLite: %w", err)
	}
	if err := db.Migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	db.Coordinator = access.New(db)
	return db, nil
}

func (db *DB) Ping(ctx context.Context) error {
	return db.sql.PingContext(ctx)
}

func (db *DB) Close() error {
	return db.sql.Close()
}

var ErrIncompatibleSchema = errors.New("incompatible Watcher schema: retain this database and configure a fresh database for the v0 schema")

// The v0 baseline requires destination-scoped receipts. Earlier schemas
// must be explicitly replaced by the operator. Never drop user data.
const schemaVersion = 4

const schemaVersionDDL = `
CREATE TABLE watcher_schema (
	singleton INTEGER PRIMARY KEY CHECK (singleton=1),
	version INTEGER NOT NULL
);
`

const sqliteHistorySequence = `
CREATE TABLE appointment_history_sequence (
	singleton INTEGER PRIMARY KEY CHECK(singleton=1), high_id INTEGER NOT NULL
);
INSERT INTO appointment_history_sequence VALUES (1,0);
CREATE TRIGGER remember_appointment_id AFTER INSERT ON appointment_history
BEGIN UPDATE appointment_history_sequence SET high_id=MAX(high_id,NEW.id) WHERE singleton=1; END;
`

func (db *DB) Migrate(ctx context.Context) error {
	tx, err := db.sql.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema transaction: %w", err)
	}
	defer tx.Rollback()
	if db.postgres {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('luxmed-watcher:storage:migration'))`); err != nil {
			return fmt.Errorf("lock PostgreSQL migration: %w", err)
		}
	}
	// Reject partial and pre-Core databases before creating any objects.
	check := `SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE name='watcher_schema'),
		EXISTS (SELECT 1 FROM sqlite_schema WHERE name IN ('users','watches','bookings','appointment_history','engine_owner'))`
	if db.postgres {
		check = `SELECT to_regclass('watcher_schema') IS NOT NULL,
			to_regclass('users') IS NOT NULL OR to_regclass('watches') IS NOT NULL OR to_regclass('bookings') IS NOT NULL
			OR to_regclass('appointment_history') IS NOT NULL OR to_regclass('engine_owner') IS NOT NULL`
	}
	var versioned, old bool
	if err := tx.QueryRowContext(ctx, check).Scan(&versioned, &old); err != nil {
		return fmt.Errorf("inspect Watcher schema: %w", err)
	}
	version := schemaVersion
	if !versioned {
		if old {
			return ErrIncompatibleSchema
		}
		if err := db.createSchema(ctx, tx); err != nil {
			return err
		}
	} else {
		if err := tx.QueryRowContext(ctx, "SELECT version FROM watcher_schema WHERE singleton=1").Scan(&version); err != nil {
			return fmt.Errorf("read schema version: %w", err)
		}
		if version != 3 && version != schemaVersion {
			return fmt.Errorf("%w (database version %d, supported version %d)", ErrIncompatibleSchema, version, schemaVersion)
		}
	}
	// Opening a second handle never changes data while an engine is active.
	if err := db.sql.fence(ctx, tx); err != nil {
		if errors.Is(err, store.ErrOwnerLost) {
			if version == schemaVersion {
				return nil
			}
			return fmt.Errorf("cannot upgrade v3 while an owner is recorded: stop the old watcher cleanly or, after a crash, recover the expired epoch with the v3 binary first: %w", err)
		}
		return err
	}
	if version == 3 {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE watches ADD COLUMN doctor_rules TEXT NOT NULL DEFAULT '{}';`+interfaceSchema+pushSchema); err != nil {
			return fmt.Errorf("upgrade Watcher schema from v3: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE watcher_schema SET version=$1 WHERE singleton=1", schemaVersion); err != nil {
			return fmt.Errorf("record Watcher schema upgrade: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO booking_messages(booking_id,kind,due_at)
		SELECT id,'unknown',$1 FROM bookings WHERE status='pending' AND date_time > $2
		ON CONFLICT(booking_id,kind) DO NOTHING`, time.Now().Add(2*time.Minute).UTC(), time.Now().UTC()); err != nil {
		return fmt.Errorf("restore pending booking notices: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM luxmed_procedures WHERE is_recent = TRUE`); err != nil {
		return fmt.Errorf("remove private procedures from shared cache: %w", err)
	}
	if err := quarantineUnreadableWatches(ctx, tx); err != nil {
		return fmt.Errorf("pause searches with unreadable filters: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit Watcher schema transaction: %w", err)
	}
	return nil
}

func (db *DB) createSchema(ctx context.Context, tx *sql.Tx) error {
	id, integer, timestamp := "INTEGER PRIMARY KEY AUTOINCREMENT", "INTEGER", "TIMESTAMP"
	ddl := schemaVersionDDL + ownerSchema + schema + identitySchema + linkSchema + outboxSchema + notificationSchema + interfaceSchema + pushSchema
	if db.postgres {
		id, integer, timestamp = "BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY", "BIGINT", "TIMESTAMPTZ"
	} else {
		ddl += sqliteHistorySequence
	}
	ddl = fmt.Sprintf(ddl, domain.WatchStatusActive, domain.WatchStatusPaused, domain.WatchStatusDeleted, id, integer, timestamp)
	if _, err := tx.ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("create Watcher schema: %w", err)
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO watcher_schema(singleton,version) VALUES(1,$1)", schemaVersion)
	return err
}
