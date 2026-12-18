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

	// Also registers the pure-Go "sqlite" driver; the hub builds with
	// CGO_ENABLED=0.
	"modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

// busyTimeoutMilliseconds is how long a connection waits for another
// connection's write lock before failing with SQLITE_BUSY.
const busyTimeoutMilliseconds = 5000

//go:embed migrations/main/*.sql
var mainMigrationFiles embed.FS

//go:embed migrations/audit/*.sql
var auditMigrationFiles embed.FS

//go:embed migrations/metrics/*.sql
var metricsMigrationFiles embed.FS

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

// MetricsMigrations returns the embedded goose migrations of metrics.db, for
// MigrateMetrics. They are forward-only.
func MetricsMigrations() fs.FS {
	migrations, subError := fs.Sub(metricsMigrationFiles, "migrations/metrics")
	if subError != nil {
		// fs.Sub only fails on an invalid path, and the path is a constant.
		panic(fmt.Sprintf("embedded metrics migrations: %v", subError))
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

// primaryCodeMask leaves the primary code of a SQLite result code, whose
// higher bits may say more (SQLITE_CORRUPT_INDEX is a SQLITE_CORRUPT).
const primaryCodeMask = 0xff

// IsUnreadable reports whether failure is SQLite saying that the file isn't
// a database or is corrupt: the failures that trying again, or freeing disk
// space, can't cure. Use it to decide whether a database whose content can
// be given up is replaced. A missing permission, a full disk, a lock or a
// failed migration isn't one, however the file was opened.
func IsUnreadable(failure error) bool {
	sqliteError, isSQLiteError := errors.AsType[*sqlite.Error](failure)
	if !isSQLiteError {
		return false
	}
	primaryCode := sqliteError.Code() & primaryCodeMask
	return primaryCode == sqlitecodes.SQLITE_NOTADB || primaryCode == sqlitecodes.SQLITE_CORRUPT
}

// InTransaction runs change in a transaction on pool and commits it only if
// change returns nil; otherwise it rolls back and returns change's error. A
// change that creates something audited appends its audit entry last, so the
// entry is written before what it describes becomes durable: a failure in
// between over-reports, never under-reports.
//
// SQLite in WAL mode fails a transaction that reads and then writes with
// SQLITE_BUSY if another connection wrote in between, so a change that reads
// what it's about to write should start with a write that returns it.
func InTransaction(ctx context.Context, pool *sql.DB, change func(transaction *sql.Tx) error) (transactionError error) {
	transaction, beginError := pool.BeginTx(ctx, nil)
	if beginError != nil {
		return fmt.Errorf("starting a transaction: %w", beginError)
	}
	// Deferred, so a panic in change (which the HTTP server recovers from)
	// can't leave the transaction open, holding the write lock. After a
	// commit there's nothing to roll back, which ErrTxDone says.
	defer func() {
		if rollbackError := transaction.Rollback(); rollbackError != nil && !errors.Is(rollbackError, sql.ErrTxDone) {
			transactionError = errors.Join(transactionError, fmt.Errorf("rolling back: %w", rollbackError))
		}
	}()
	if changeError := change(transaction); changeError != nil {
		return changeError
	}
	if commitError := transaction.Commit(); commitError != nil {
		return fmt.Errorf("committing: %w", commitError)
	}
	return nil
}
