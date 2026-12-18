package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"time"

	"elohim/internal/hub/database"
	"elohim/internal/hub/settings"
)

// setAsideTimeLayout is the UTC time in the name of a file that was set
// aside.
const setAsideTimeLayout = "20060102T150405Z"

// Bounds on ReadHistory and ReadLatest. An agent within its limits can store
// 43 million samples under one name, which would take minutes to read.
const (
	// readTimeout is how long one may take, waiting for its turn included.
	readTimeout = 10 * time.Second
	// maximumConcurrentReads is how many run at once; others wait.
	maximumConcurrentReads = 8
)

// Config is what Open needs.
type Config struct {
	// Path is where metrics.db is, or is to be created.
	Path string
	// IsFirstStart is whether this hub has never run before, so that a
	// missing metrics.db is no loss.
	IsFirstStart bool
	// Settings is read at each retention run for the ages to keep.
	Settings *settings.Store
	// Now is the hub's clock, which decides what is too old to store or to
	// keep: time.Now outside tests.
	Now    func() time.Time
	Logger *slog.Logger
}

// SQLiteStore is the MetricsStore in metrics.db. It's safe for concurrent
// use.
type SQLiteStore struct {
	path string
	// writer has one connection, which everything that writes shares: a
	// transaction waits for its turn there, and never fails on another's
	// lock. Reads go through reader, so that they don't wait for writes nor
	// hold them up. Each read holds one of reader's connections until it's
	// done and never waits for a second, or reads could wait for each other.
	writer *sql.DB
	reader *sql.DB
	// readTimeout is the constant, but for tests of it.
	readTimeout time.Duration
	settings    *settings.Store
	now         func() time.Time
	logger      *slog.Logger
}

var _ MetricsStore = (*SQLiteStore)(nil)

// Open opens metrics.db, bringing its schema up to date, and creates it if
// it's missing. Call Close when done with the store, after RunRetention has
// returned.
//
// Only the history is lost with the file, so one that can't be used doesn't
// stop the hub: if SQLite says it's not a database or corrupt, or if a newer
// hub wrote its schema, Open sets it aside under another name in the same
// directory, logs an error, and starts an empty one. Every other failure,
// such as a full disk, a missing permission or a lock, is returned, and the
// file stays where it is, since it may hold good history.
func Open(ctx context.Context, config Config) (*SQLiteStore, error) {
	store, wasEmpty, openError := openFile(ctx, config)
	if openError == nil {
		if wasEmpty {
			logCreation(config)
		}
		return store, nil
	}
	_, isNewerSchema := errors.AsType[*database.NewerSchemaError](openError)
	if !isNewerSchema && !database.IsUnreadable(openError) {
		return nil, openError
	}

	setAsidePath, setAsideError := setAside(config.Path, config.Now())
	if setAsideError != nil {
		return nil, fmt.Errorf("setting the unusable metrics database aside: %w", errors.Join(openError, setAsideError))
	}
	config.Logger.Error("the metrics database can't be used: it was set aside, and an empty one takes its place",
		"set_aside_as", setAsidePath, "error", openError)
	store, _, reopenError := openFile(ctx, config)
	return store, reopenError
}

// logCreation says that Open created metrics.db, as a warning if there
// should have been one.
func logCreation(config Config) {
	if config.IsFirstStart {
		config.Logger.Info("created the metrics database", "path", config.Path)
		return
	}
	config.Logger.Warn("there was no metrics database: created an empty one, and any earlier metric history is gone", "path", config.Path)
}

// openFile opens and migrates the database at config.Path. wasEmpty is
// whether it had no schema before, as a file that was missing. After an
// error no connection to it is left open.
func openFile(ctx context.Context, config Config) (_ *SQLiteStore, wasEmpty bool, openError error) {
	writer, openWriterError := database.Open(ctx, config.Path)
	if openWriterError != nil {
		return nil, false, openWriterError
	}
	wasEmpty, migrateError := database.MigrateMetrics(ctx, writer, database.MetricsMigrations(), config.Logger)
	if migrateError != nil {
		return nil, false, errors.Join(migrateError, writer.Close())
	}
	// Also closes the spare connections migrating may have left.
	writer.SetMaxOpenConns(1)
	reader, openReaderError := database.Open(ctx, config.Path)
	if openReaderError != nil {
		return nil, false, errors.Join(openReaderError, writer.Close())
	}
	reader.SetMaxOpenConns(maximumConcurrentReads)
	return &SQLiteStore{
		path: config.Path, writer: writer, reader: reader, readTimeout: readTimeout,
		settings: config.Settings, now: config.Now, logger: config.Logger,
	}, wasEmpty, nil
}

// setAside renames the database at path and the files SQLite keeps beside
// it, and returns the database's new path. It never replaces a file. Nothing
// may have the database open.
func setAside(path string, now time.Time) (string, error) {
	setAsidePath := fmt.Sprintf("%s-set-aside-%s.db", strings.TrimSuffix(path, ".db"), now.UTC().Format(setAsideTimeLayout))
	// The database goes last: if the hub is stopped in between, the next
	// start still finds it, and doesn't take it for missing.
	suffixes := []string{"-wal", "-shm", ""}
	for _, suffix := range suffixes {
		_, inspectError := os.Lstat(setAsidePath + suffix)
		if inspectError == nil {
			return "", fmt.Errorf("%s%s already exists", setAsidePath, suffix)
		}
		if !errors.Is(inspectError, fs.ErrNotExist) {
			return "", fmt.Errorf("checking for %s%s: %w", setAsidePath, suffix, inspectError)
		}
	}
	for _, suffix := range suffixes {
		renameError := os.Rename(path+suffix, setAsidePath+suffix)
		// SQLite removes the files beside a database when it closes it
		// cleanly, so usually there are none.
		isAbsentCompanion := suffix != "" && errors.Is(renameError, fs.ErrNotExist)
		if renameError != nil && !isAbsentCompanion {
			return "", fmt.Errorf("renaming %s%s: %w", path, suffix, renameError)
		}
	}
	return setAsidePath, nil
}

// Close closes metrics.db. Call it once nothing writes or reads any more: it
// waits for what is under way, and later calls on the store fail.
func (store *SQLiteStore) Close() error {
	// The writer last: the last connection to close moves what's left in the
	// write-ahead log into the database.
	if closeError := errors.Join(store.reader.Close(), store.writer.Close()); closeError != nil {
		return fmt.Errorf("closing the metrics database: %w", closeError)
	}
	return nil
}

// explain returns failure, with the way out added if it says that the file
// is corrupt: that can show long after Open, which doesn't read all of it.
func (store *SQLiteStore) explain(failure error) error {
	if !database.IsUnreadable(failure) {
		return failure
	}
	return fmt.Errorf("the metrics database is corrupt; stop the hub, remove or rename %s and start the hub again for an empty one: %w", store.path, failure)
}
