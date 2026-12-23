package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// migrations is the ordered list of schema migrations. Each migration is
// applied exactly once and recorded in the schema_migrations table. Keeping
// the SQL here ensures the compiled binary is self-contained.
var migrations = []migration{
	{
		version: 1,
		name:    "001_initial.sql",
		sql: `-- Initial schema
CREATE TABLE IF NOT EXISTS people (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    color TEXT NOT NULL DEFAULT '#3b82f6',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS locations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    person_id INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE,
    latitude REAL NOT NULL,
    longitude REAL NOT NULL,
    accuracy REAL,
    altitude REAL,
    battery INTEGER,
    timestamp DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    source TEXT NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_locations_person_time ON locations(person_id, timestamp);

CREATE TABLE IF NOT EXISTS device_credentials (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    person_id INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE,
    label TEXT NOT NULL,
    username TEXT UNIQUE,
    token_hash TEXT NOT NULL,
    provider TEXT NOT NULL DEFAULT 'owntracks',
    last_used DATETIME,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_device_credentials_token ON device_credentials(token_hash);

CREATE TABLE IF NOT EXISTS admin_users (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS sessions (
    token TEXT PRIMARY KEY,
    username TEXT NOT NULL,
    csrf_token TEXT NOT NULL DEFAULT '',
    expires_at DATETIME NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
`,
	},
	{
		version: 2,
		name:    "002_add_credential_id.sql",
		sql: `-- Track which device credential reported each location
ALTER TABLE locations ADD COLUMN credential_id INTEGER REFERENCES device_credentials(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_locations_credential_time ON locations(credential_id, timestamp);
`,
	},
	{
		version: 3,
		name:    "003_add_person_hidden.sql",
		sql: `-- Allow hiding a person from the public map while still accepting updates
ALTER TABLE people ADD COLUMN hidden INTEGER NOT NULL DEFAULT 0;
`,
	},
	{
		version: 4,
		name:    "004_add_csrf_token.sql",
		sql: `-- CSRF token per admin session
ALTER TABLE sessions ADD COLUMN csrf_token TEXT NOT NULL DEFAULT '';
`,
	},
	{
		version: 5,
		name:    "005_add_test_credentials.sql",
		sql: `-- Mark credentials as test-only so they log requests instead of updating locations
ALTER TABLE device_credentials ADD COLUMN is_test INTEGER NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS device_test_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    credential_id INTEGER NOT NULL REFERENCES device_credentials(id) ON DELETE CASCADE,
    method TEXT NOT NULL,
    path TEXT NOT NULL,
    query TEXT NOT NULL,
    headers TEXT NOT NULL,
    body TEXT,
    remote_addr TEXT NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_device_test_logs_credential ON device_test_logs(credential_id, created_at);
`,
	},
	{
		version: 6,
		name:    "006_add_device_id.sql",
		sql: `-- Allow identifying a credential by a client-supplied device id
ALTER TABLE device_credentials ADD COLUMN device_id TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_device_credentials_device_id ON device_credentials(device_id);
`,
	},
	{
		version: 7,
		name:    "007_add_test_log_response_status.sql",
		sql: `-- Record the HTTP response status returned for a captured test request
ALTER TABLE device_test_logs ADD COLUMN response_status INTEGER;
`,
	},
	{
		version: 8,
		name:    "008_add_request_bin_logs.sql",
		sql: `-- Capture raw requests to an optional unauthenticated request bin endpoint
CREATE TABLE IF NOT EXISTS request_bin_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    method TEXT NOT NULL,
    path TEXT NOT NULL,
    query TEXT NOT NULL,
    headers TEXT NOT NULL,
    body TEXT,
    remote_addr TEXT NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_request_bin_logs_created ON request_bin_logs(created_at);
`,
	},
}

// migrate runs all pending migrations in order. Each migration is executed in a
// transaction and recorded in the schema_migrations table.
func (s *Store) migrate(ctx context.Context) error {
	if err := s.ensureMigrationTable(ctx); err != nil {
		return err
	}

	current, err := s.currentVersion(ctx)
	if err != nil {
		return err
	}

	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %d: %w", m.version, err)
		}
		if _, err := tx.Exec(m.sql); err != nil {
			_ = tx.Rollback()
			// SQLite does not support ADD COLUMN IF NOT EXISTS. If the column
			// already exists from a previous partial migration, treat it as applied.
			if strings.Contains(err.Error(), "duplicate column name") {
				if _, execErr := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO schema_migrations (version) VALUES (?)`, m.version); execErr != nil {
					return fmt.Errorf("record skipped migration %d: %w", m.version, execErr)
				}
				continue
			}
			return fmt.Errorf("migration %d %s failed: %w", m.version, m.name, err)
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO schema_migrations (version) VALUES (?)`, m.version); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
	}

	return nil
}

func (s *Store) ensureMigrationTable(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY
	)`)
	if err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	return nil
}

func (s *Store) currentVersion(ctx context.Context) (int, error) {
	var version sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		return 0, fmt.Errorf("query current version: %w", err)
	}
	if version.Valid {
		return int(version.Int64), nil
	}
	return 0, nil
}

type migration struct {
	version int
	name    string
	sql     string
}
