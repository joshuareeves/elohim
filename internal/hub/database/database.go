// Package database opens the hub's SQLite databases and applies their
// migrations (ARCHITECTURE.md §10.1).
package database

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"

	// Registers the pure-Go "sqlite" driver; the hub builds with CGO_ENABLED=0.
	_ "modernc.org/sqlite"
)

// busyTimeoutMilliseconds is how long a connection waits for another
// connection's write lock before failing with SQLITE_BUSY.
const busyTimeoutMilliseconds = 5000

//go:embed migrations/main/*.sql
var mainMigrationFiles embed.FS

//go:embed migrations/audit/*.sql
var auditMigrationFiles embed.FS

// MainMigrations returns the embedded goose migrations of elohim.db, for
// MigrateMain. They are forward-only: there are no down migrations.
func MainMigrations() fs.FS {
	migrations, subError := fs.Sub(mainMigrationFiles, "migrations/main")
	if subError != nil {
		// fs.Sub only fails on an invalid path, and the path is a constant.
		panic(fmt.Sprintf("embedded main migrations: %v", subError))
	}
	return migrations
}

// AuditMigrations returns the embedded goose migrations of audit.db, for
// MigrateAudit. They are additive only (ARCHITECTURE.md §10.1): they add
// tables, nullable or defaulted columns and indexes, and never drop, rename
// or alter anything, so an older hub can use a newer audit.db.
func AuditMigrations() fs.FS {
	migrations, subError := fs.Sub(auditMigrationFiles, "migrations/audit")
	if subError != nil {
		// fs.Sub only fails on an invalid path, and the path is a constant.
		panic(fmt.Sprintf("embedded audit migrations: %v", subError))
	}
	return migrations
}

// Open opens the SQLite database at path, creating the file if it's missing,
// and checks that it's usable. Every pooled connection runs in WAL mode with
// foreign keys enforced and a busy timeout, so callers never set those
// pragmas themselves. The caller owns the returned pool and must Close it;
// closing the last connection checkpoints the WAL and removes the -wal file.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	absolutePath, absoluteError := filepath.Abs(path)
	if absoluteError != nil {
		return nil, fmt.Errorf("resolving database path %s: %w", path, absoluteError)
	}
	pragmas := url.Values{}
	pragmas.Add("_pragma", "journal_mode(WAL)")
	pragmas.Add("_pragma", "foreign_keys(1)")
	pragmas.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMilliseconds))
	// A file: URI percent-encodes the path, so a '?' or '#' in the data
	// directory can't be mistaken for the start of the parameters.
	dataSourceName := (&url.URL{Scheme: "file", Path: absolutePath, RawQuery: pragmas.Encode()}).String()

	pool, openError := sql.Open("sqlite", dataSourceName)
	if openError != nil {
		return nil, fmt.Errorf("opening database %s: %w", absolutePath, openError)
	}
	if pingError := pool.PingContext(ctx); pingError != nil {
		closeError := pool.Close()
		return nil, fmt.Errorf("opening database %s: %w", absolutePath, errors.Join(pingError, closeError))
	}
	return pool, nil
}
