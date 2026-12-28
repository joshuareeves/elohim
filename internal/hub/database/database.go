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
	"os"
	"path/filepath"

	// Also registers the pure-Go "sqlite" driver; the hub builds with
	// CGO_ENABLED=0.
	"modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

// busyTimeoutMilliseconds is how long a connection waits for another
// connection's write lock before failing with SQLITE_BUSY.
const busyTimeoutMilliseconds = 5000

// maximumConnections is how many connections a pool opens at most. Without a
// limit every request at the same time opens one of its own, and those of
// clients that give up pile up while they do: 400 such clients took the hub to
// 2 GiB in 5 seconds. With 16 it answered the most: 8 were slower, and 32 no
// faster.
const maximumConnections = 16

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
// tables, nullable or defaulted columns and ordinary indexes, and never change
// anything that is there, rows included, so an older hub can use a newer
// audit.db.
func AuditMigrations() fs.FS {
	migrations, subError := fs.Sub(auditMigrationFiles, "migrations/audit")
	if subError != nil {
		// fs.Sub only fails on an invalid path, and the path is a constant.
		panic(fmt.Sprintf("embedded audit migrations: %v", subError))
	}
	return migrations
}

// MetricsMigrations returns the embedded goose migrations of metrics.db, for
// MigrateMetrics. They are additive only, as AuditMigrations are, so an older
// hub can use a newer metrics.db.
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
//
// The pool has maximumConnections at most, or fewer if its owner lowers that.
// Whoever needs another waits until one is free, its ctx ends or the pool is
// closed. So never ask a pool for a connection while holding one of the same
// pool, which a transaction does, and so do rows that aren't closed yet: neither
// directly nor in what is called meanwhile. Once all of them are held like that,
// each waits for the others for good.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	return open(ctx, path, url.Values{"_pragma": {"journal_mode(WAL)"}})
}

// OpenExisting is Open for a command that works on a hub's database, also while
// the hub runs, and for a look into it before the hub's start changes anything: it fails if there's no file at path, and opening changes
// nothing in the file. It leaves the journal mode as it is, which is WAL once a
// hub has used Open. The caller must Close the pool as Open's.
func OpenExisting(ctx context.Context, path string) (*sql.DB, error) {
	return open(ctx, path, url.Values{"mode": {"rw"}})
}

// OpenForReading opens the database at path, which nobody may be writing to, such as a snapshot or that
// of a hub that has stopped. Unlike with OpenExisting, neither the file changes nor the WAL beside it,
// if a hub that was killed has left one: SQLite only makes its -shm file anew then. Without a WAL, it
// creates no file. The caller must Close the pool.
func OpenForReading(ctx context.Context, path string) (*sql.DB, error) {
	parameters := url.Values{"mode": {"ro"}}
	_, walError := os.Lstat(path + "-wal")
	_, journalError := os.Lstat(path + "-journal")
	if errors.Is(walError, fs.ErrNotExist) && errors.Is(journalError, fs.ErrNotExist) {
		parameters.Set("immutable", "1")
	}
	return open(ctx, path, parameters)
}

// open opens the database at path with parameters, those of the driver and of
// SQLite's URIs, and what every connection of the hub has.
func open(ctx context.Context, path string, parameters url.Values) (*sql.DB, error) {
	absolutePath, absoluteError := filepath.Abs(path)
	if absoluteError != nil {
		return nil, fmt.Errorf("resolving database path %s: %w", path, absoluteError)
	}
	parameters.Add("_pragma", "foreign_keys(1)")
	parameters.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMilliseconds))
	// A file: URI percent-encodes the path, so a '?' or '#' in the data
	// directory can't be mistaken for the start of the parameters.
	dataSourceName := (&url.URL{Scheme: "file", Path: absolutePath, RawQuery: parameters.Encode()}).String()

	pool, openError := sql.Open("sqlite", dataSourceName)
	if openError != nil {
		return nil, fmt.Errorf("opening database %s: %w", absolutePath, openError)
	}
	pool.SetMaxOpenConns(maximumConnections)
	// By default all but two are closed after each use, and opened anew.
	pool.SetMaxIdleConns(maximumConnections)
	if pingError := pool.PingContext(ctx); pingError != nil {
		closeError := pool.Close()
		return nil, fmt.Errorf("opening database %s: %w", absolutePath, errors.Join(pingError, closeError))
	}
	return pool, nil
}

// KeepTemporaryFilesIn has SQLite write its temporary files, for a large sort or a
// statement that changes many rows, into directory. That goes for every database of
// this process; pool is any that is open. Call it before the first migration:
// otherwise SQLite takes the system's directory for them, and what needs one fails
// where that can't be written to, as in the hub's container. Returns an error if
// directory can't be written to.
func KeepTemporaryFilesIn(ctx context.Context, pool *sql.DB, directory string) error {
	// A PRAGMA takes no parameters, so SQLite itself quotes the path. Its variable
	// SQLITE_TMPDIR would do too, but the Go port reads the variables only once, when
	// it is first used, and ignores a directory that can't be written to.
	var statement string
	if quoteError := pool.QueryRowContext(ctx, "SELECT format('PRAGMA temp_store_directory = %Q', ?)", directory).Scan(&statement); quoteError != nil {
		return fmt.Errorf("quoting %s for SQLite: %w", directory, quoteError)
	}
	if _, setError := pool.ExecContext(ctx, statement); setError != nil {
		return fmt.Errorf("having SQLite keep its temporary files in %s: %w", directory, setError)
	}
	return nil
}

// WriteCopy writes a consistent copy of source, as it is at one moment, to a new file
// called name in directory, readable by its owner only. What was deleted from source
// isn't in the copy. Other connections go on reading and writing meanwhile: the copy
// takes no write lock, but as long as it's made, SQLite can't shorten source's WAL. Use
// it rather than copying the file, which would lack what is only in the WAL.
//
// It never replaces a file. If it fails, for example because ctx was cancelled, it
// leaves none.
func WriteCopy(ctx context.Context, source *sql.DB, directory, name string) (copyError error) {
	root, openRootError := os.OpenRoot(directory)
	if openRootError != nil {
		return fmt.Errorf("opening %s: %w", directory, openRootError)
	}
	defer func() {
		if closeError := root.Close(); closeError != nil {
			copyError = errors.Join(copyError, fmt.Errorf("closing %s: %w", directory, closeError))
		}
	}()
	path := filepath.Join(directory, name)

	// Creating the file exclusively first (VACUUM INTO accepts an empty
	// file) means a failure below only ever removes a file this call made,
	// never an existing one that happens to share the name.
	file, createError := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if createError != nil {
		return fmt.Errorf("creating %s: %w", path, createError)
	}
	if closeError := file.Close(); closeError != nil {
		return errors.Join(fmt.Errorf("creating %s: %w", path, closeError), removePartialCopy(root, name))
	}
	if _, vacuumError := source.ExecContext(ctx, "VACUUM INTO ?", path); vacuumError != nil {
		return errors.Join(fmt.Errorf("writing %s: %w", path, vacuumError), removePartialCopy(root, name))
	}
	return nil
}

// removePartialCopy deletes a copy that failed part-way.
func removePartialCopy(root *os.Root, name string) error {
	if removeError := root.Remove(name); removeError != nil {
		return fmt.Errorf("removing the partial copy %s: %w", name, removeError)
	}
	return nil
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

// WithoutPath returns the error of SQLite in failure, without the path of the database that the
// functions here add. Any other error is returned as it is.
func WithoutPath(failure error) error {
	if sqliteError, isSQLiteError := errors.AsType[*sqlite.Error](failure); isSQLiteError {
		return sqliteError
	}
	return failure
}

// IsLocked reports whether failure is SQLite giving up on another
// connection's lock, after the busy timeout. Use it to tell someone who can
// see to the other program that trying again may help.
func IsLocked(failure error) bool {
	sqliteError, isSQLiteError := errors.AsType[*sqlite.Error](failure)
	return isSQLiteError && sqliteError.Code()&primaryCodeMask == sqlitecodes.SQLITE_BUSY
}

// IsFull reports whether failure is SQLite finding no space on the disk, which it doesn't report as
// syscall.ENOSPC.
func IsFull(failure error) bool {
	sqliteError, isSQLiteError := errors.AsType[*sqlite.Error](failure)
	return isSQLiteError && sqliteError.Code()&primaryCodeMask == sqlitecodes.SQLITE_FULL
}

// InTransaction runs change in a transaction on pool and commits it only if
// change returns nil; otherwise it rolls back and returns change's error. A
// change that creates something audited appends its audit entry last, so the
// entry is written before what it describes becomes durable: a failure in
// between over-reports, never under-reports.
//
// change must do all it does on this database through transaction, and nothing
// through pool: Open says why.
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
	// A commit that fails stores nothing: the driver (modernc.org/sqlite's
	// tx.Commit) rolls the transaction back when COMMIT fails.
	// TestCreationThatFailsToCommitLeavesTheEntryAndNoRecord in hubkeys covers it.
	if commitError := transaction.Commit(); commitError != nil {
		return fmt.Errorf("committing: %w", commitError)
	}
	return nil
}
