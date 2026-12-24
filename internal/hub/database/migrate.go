package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/pressly/goose/v3"
)

// snapshotVersionsKept is of how many schema versions a pre-migration snapshot
// stays on disk, the newest of each; the others are deleted after each new
// snapshot. A plain number of snapshots wouldn't do: a migration that fails at
// every restart would soon push out the one from before the update.
const snapshotVersionsKept = 3

// snapshotTimeLayout is a fixed-width UTC timestamp, so snapshot file names
// sort in the order they were taken.
const snapshotTimeLayout = "20060102T150405Z"

// snapshotNamePattern matches the files writeSnapshot creates and nothing
// else, so pruning never deletes a file an operator put in the snapshots
// directory. Its group is the schema version.
var snapshotNamePattern = regexp.MustCompile(`^elohim-\d{8}T\d{6}Z-v(\d+)\.db$`)

// MigrateMain brings the main database (elohim.db) up to the newest of
// migrations, following its forward-only policy (ARCHITECTURE.md §10.1):
//
//   - a schema newer than the newest migration is refused with an error
//     naming both versions, and the database is left as it was;
//   - when migrations are pending on a database that already has a schema,
//     a consistent snapshot is written to snapshotDirectory first, and only
//     the newest one of each of the last few schema versions is kept. If the
//     snapshot fails, nothing is applied;
//   - a new database, or one with nothing pending, gets no snapshot.
//
// Call it at startup before anything else uses the database. Other databases
// have other policies (audit.db is additive-only) and must not use it.
func MigrateMain(ctx context.Context, mainDatabase *sql.DB, migrations fs.FS, snapshotDirectory string, logger *slog.Logger) error {
	provider, providerError := goose.NewProvider(goose.DialectSQLite3, mainDatabase, migrations)
	if providerError != nil {
		return fmt.Errorf("loading main migrations: %w", providerError)
	}
	currentVersion, newestVersion, versionsError := provider.GetVersions(ctx)
	if versionsError != nil {
		return fmt.Errorf("reading the main schema version: %w", versionsError)
	}
	if currentVersion > newestVersion {
		return fmt.Errorf("the main database has schema version %d, newer than this hub's newest migration %d: run a newer hub, or restore a snapshot taken before the upgrade", currentVersion, newestVersion)
	}
	hasPending, pendingError := provider.HasPending(ctx)
	if pendingError != nil {
		return fmt.Errorf("checking for pending main migrations: %w", pendingError)
	}
	if !hasPending {
		return nil
	}

	// Version 0 means no migration has ever run: there's nothing to lose.
	if currentVersion > 0 {
		snapshotPath, snapshotError := writeSnapshot(ctx, mainDatabase, snapshotDirectory, currentVersion)
		if snapshotError != nil {
			return fmt.Errorf("snapshotting the main database before migrating; no migrations were applied: %w", snapshotError)
		}
		logger.Info("snapshotted the main database before migrating", "snapshot", snapshotPath, "schema_version", currentVersion)
		if pruneError := pruneSnapshots(ctx, snapshotDirectory); pruneError != nil {
			return fmt.Errorf("deleting old main database snapshots: %w", pruneError)
		}
	}

	if _, upError := provider.Up(ctx); upError != nil {
		return fmt.Errorf("applying main migrations: %w", upError)
	}
	logger.Info("migrated the main database", "from_version", currentVersion, "to_version", newestVersion)
	return nil
}

// writeSnapshot copies the database with VACUUM INTO, which gives a
// consistent copy while other connections stay open, and returns its path.
// If the copy fails, for example because ctx was cancelled by a shutdown
// signal, the partial file is removed so pruning never counts it as a
// snapshot.
func writeSnapshot(ctx context.Context, source *sql.DB, snapshotDirectory string, schemaVersion int64) (_ string, snapshotError error) {
	if createDirectoryError := os.MkdirAll(snapshotDirectory, 0o700); createDirectoryError != nil {
		return "", fmt.Errorf("creating %s: %w", snapshotDirectory, createDirectoryError)
	}
	snapshotRoot, openRootError := os.OpenRoot(snapshotDirectory)
	if openRootError != nil {
		return "", fmt.Errorf("opening %s: %w", snapshotDirectory, openRootError)
	}
	defer func() {
		if closeError := snapshotRoot.Close(); closeError != nil {
			snapshotError = errors.Join(snapshotError, fmt.Errorf("closing %s: %w", snapshotDirectory, closeError))
		}
	}()
	name := fmt.Sprintf("elohim-%s-v%d.db", time.Now().UTC().Format(snapshotTimeLayout), schemaVersion)
	snapshotPath := filepath.Join(snapshotDirectory, name)

	// Creating the file exclusively first (VACUUM INTO accepts an empty
	// file) means a failure below only ever removes a file this call made,
	// never an existing snapshot that happens to share the name.
	snapshotFile, createError := snapshotRoot.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if createError != nil {
		return "", fmt.Errorf("creating %s: %w", snapshotPath, createError)
	}
	if closeError := snapshotFile.Close(); closeError != nil {
		return "", errors.Join(fmt.Errorf("creating %s: %w", snapshotPath, closeError), removePartialSnapshot(snapshotRoot, name))
	}

	if _, vacuumError := source.ExecContext(ctx, "VACUUM INTO ?", snapshotPath); vacuumError != nil {
		return "", errors.Join(fmt.Errorf("writing %s: %w", snapshotPath, vacuumError), removePartialSnapshot(snapshotRoot, name))
	}
	return snapshotPath, nil
}

// removePartialSnapshot deletes a snapshot that failed part-way.
func removePartialSnapshot(snapshotRoot *os.Root, name string) error {
	if removeError := snapshotRoot.Remove(name); removeError != nil {
		return fmt.Errorf("removing the partial snapshot %s: %w", name, removeError)
	}
	return nil
}

// pruneSnapshots deletes all but the newest snapshot of each of the last
// snapshotVersionsKept schema versions, the last being those snapshotted last: after
// a way back to an older version, that isn't the highest number. It stops between
// deletions if ctx is cancelled.
func pruneSnapshots(ctx context.Context, snapshotDirectory string) error {
	entries, readError := os.ReadDir(snapshotDirectory)
	if readError != nil {
		return fmt.Errorf("listing %s: %w", snapshotDirectory, readError)
	}
	keptVersions := make(map[string]struct{}, snapshotVersionsKept)
	// os.ReadDir sorts by name, and names start with a fixed-width timestamp, so
	// the newest snapshot comes last.
	for _, entry := range slices.Backward(entries) {
		nameParts := snapshotNamePattern.FindStringSubmatch(entry.Name())
		if nameParts == nil || !entry.Type().IsRegular() {
			continue
		}
		schemaVersion := nameParts[1]
		if _, hasNewer := keptVersions[schemaVersion]; !hasNewer && len(keptVersions) < snapshotVersionsKept {
			keptVersions[schemaVersion] = struct{}{}
			continue
		}
		if contextError := ctx.Err(); contextError != nil {
			return fmt.Errorf("deleting old snapshots: %w", contextError)
		}
		snapshotPath := filepath.Join(snapshotDirectory, entry.Name())
		if removeError := os.Remove(snapshotPath); removeError != nil {
			return fmt.Errorf("deleting %s: %w", snapshotPath, removeError)
		}
	}
	return nil
}

// MigrateAudit brings the audit database (audit.db) up to the newest of
// migrations, following its additive-only policy (ARCHITECTURE.md §10.1):
//
//   - a schema newer than the newest migration is accepted with a warning,
//     not refused: a newer hub only ever added to it, so this hub can still
//     read and append entries, and refusing would stop auditing altogether;
//   - pending migrations are applied without a snapshot: they never remove
//     anything, so there's nothing to restore.
//
// Call it at startup, before the first entry is appended. The main database
// has the opposite policy on newer schemas and must use MigrateMain.
func MigrateAudit(ctx context.Context, auditDatabase *sql.DB, migrations fs.FS, logger *slog.Logger) error {
	provider, providerError := goose.NewProvider(goose.DialectSQLite3, auditDatabase, migrations)
	if providerError != nil {
		return fmt.Errorf("loading audit migrations: %w", providerError)
	}
	currentVersion, newestVersion, versionsError := provider.GetVersions(ctx)
	if versionsError != nil {
		return fmt.Errorf("reading the audit schema version: %w", versionsError)
	}
	if currentVersion > newestVersion {
		logger.Warn("the audit database has a newer schema than this hub knows; using it, since audit migrations only ever add",
			"schema_version", currentVersion, "newest_known_version", newestVersion)
		return nil
	}
	if currentVersion == newestVersion {
		return nil
	}
	if _, upError := provider.Up(ctx); upError != nil {
		return fmt.Errorf("applying audit migrations: %w", upError)
	}
	logger.Info("migrated the audit database", "from_version", currentVersion, "to_version", newestVersion)
	return nil
}

// NewerSchemaError is returned by MigrateMetrics for a database whose schema
// a newer hub wrote.
type NewerSchemaError struct {
	// SchemaVersion is the database's, NewestKnownVersion the newest of the
	// migrations it was to be brought up to.
	SchemaVersion, NewestKnownVersion int64
}

func (schemaError *NewerSchemaError) Error() string {
	return fmt.Sprintf("the schema version is %d, newer than this hub's newest migration %d", schemaError.SchemaVersion, schemaError.NewestKnownVersion)
}

// MigrateMetrics brings the metrics database (metrics.db) up to the newest
// of migrations, and reports whether it was empty before, with no schema at
// all. Its policy is that of data that can be given up
// (docs/specs/m1/metrics-store.md):
//
//   - a schema newer than the newest migration gives a *NewerSchemaError,
//     and the database is left as it was: the caller replaces the file;
//   - pending migrations are applied without a snapshot.
//
// An error for which IsUnreadable is true means that the file is corrupt.
// Call it before anything else uses the database. The main and the audit
// database can't be given up, and have functions of their own.
func MigrateMetrics(ctx context.Context, metricsDatabase *sql.DB, migrations fs.FS, logger *slog.Logger) (wasEmpty bool, migrateError error) {
	if _, readError := readSchemaVersion(ctx, metricsDatabase); readError != nil {
		return false, fmt.Errorf("reading the metrics schema version: %w", readError)
	}
	provider, providerError := goose.NewProvider(goose.DialectSQLite3, metricsDatabase, migrations)
	if providerError != nil {
		return false, fmt.Errorf("loading metrics migrations: %w", providerError)
	}
	currentVersion, newestVersion, versionsError := provider.GetVersions(ctx)
	if versionsError != nil {
		return false, fmt.Errorf("reading the metrics schema version: %w", versionsError)
	}
	if currentVersion > newestVersion {
		return false, &NewerSchemaError{SchemaVersion: currentVersion, NewestKnownVersion: newestVersion}
	}
	if currentVersion == newestVersion {
		return false, nil
	}
	if _, upError := provider.Up(ctx); upError != nil {
		return false, fmt.Errorf("applying metrics migrations: %w", upError)
	}
	logger.Info("migrated the metrics database", "from_version", currentVersion, "to_version", newestVersion)
	return currentVersion == 0, nil
}

// SchemaVersions returns the schema version of pool, 0 if it was never
// migrated, and the newest one of migrations, which a hub of this version
// brings it up to. It only reads. Use it to work on a database without
// migrating it; the hub's start, which does, needs one of the Migrate
// functions instead.
func SchemaVersions(ctx context.Context, pool *sql.DB, migrations fs.FS) (currentVersion, newestVersion int64, versionsError error) {
	// Not the provider's own GetVersions, which creates a missing version table.
	provider, providerError := goose.NewProvider(goose.DialectSQLite3, pool, migrations)
	if providerError != nil {
		return 0, 0, fmt.Errorf("loading migrations: %w", providerError)
	}
	currentVersion, readError := readSchemaVersion(ctx, pool)
	if readError != nil {
		return 0, 0, fmt.Errorf("reading the schema version: %w", readError)
	}
	sources := provider.ListSources() // in ascending order, and never empty
	return currentVersion, sources[len(sources)-1].Version, nil
}

// readSchemaVersion reads the version in goose's version table, or 0 if there
// is no table, and returns SQLite's error if that fails. Goose itself takes any
// failure to read it for a missing table and then fails to create it, which
// would hide that the file is corrupt.
func readSchemaVersion(ctx context.Context, pool *sql.DB) (int64, error) {
	var exists bool
	existsError := pool.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE name = ?)", goose.DefaultTablename).Scan(&exists)
	if existsError != nil || !exists {
		return 0, existsError
	}
	var newestVersion sql.NullInt64 // NULL for an empty table
	scanError := pool.QueryRowContext(ctx, "SELECT MAX(version_id) FROM goose_db_version").Scan(&newestVersion)
	return newestVersion.Int64, scanError
}
