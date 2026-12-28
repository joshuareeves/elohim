package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"

	"github.com/pressly/goose/v3"
)

// NewerSchemaError is MigrateMain's refusal of a main database that a newer hub has changed.
type NewerSchemaError struct {
	// SchemaVersion is that of the database, and NewestVersion the newest that this hub knows.
	SchemaVersion, NewestVersion int64
	// MigratingVersion is VersionRecord.MigratingVersion: the version that has changed it.
	MigratingVersion string
}

// Error implements error. It leaves MigratingVersion out, whose form nobody has checked.
func (schemaError *NewerSchemaError) Error() string {
	return fmt.Sprintf("the main database has schema version %d, newer than this hub's newest migration %d", schemaError.SchemaVersion, schemaError.NewestVersion)
}

// MigrateMain brings the main database (elohim.db) up to the newest of
// migrations, following its forward-only policy (ARCHITECTURE.md §10.1):
//
//   - a schema newer than the newest migration is refused with a
//     *NewerSchemaError, and the database is left as it was;
//   - when migrations are pending on a database that already has a schema,
//     a consistent snapshot is written to snapshotDirectory first, and older
//     ones that nobody needs are deleted (pruneSnapshots). If the snapshot
//     fails, nothing is applied;
//   - a new database, or one with nothing pending, gets no snapshot;
//   - before it applies anything, it stores in the database that hubVersion, which is
//     version.String(), has begun to (VersionRecord.MigratingVersion).
//
// Call it at startup before anything else uses the database. Other databases
// have another policy (they are additive-only) and must not use it.
func MigrateMain(ctx context.Context, mainDatabase *sql.DB, migrations fs.FS, hubVersion, snapshotDirectory string, logger *slog.Logger) error {
	provider, providerError := goose.NewProvider(goose.DialectSQLite3, mainDatabase, migrations)
	if providerError != nil {
		return fmt.Errorf("loading main migrations: %w", providerError)
	}
	currentVersion, newestVersion, versionsError := provider.GetVersions(ctx)
	if versionsError != nil {
		return fmt.Errorf("reading the main schema version: %w", versionsError)
	}
	if currentVersion > newestVersion {
		record, recordError := ReadVersionRecord(ctx, mainDatabase)
		return errors.Join(&NewerSchemaError{SchemaVersion: currentVersion, NewestVersion: newestVersion, MigratingVersion: record.MigratingVersion}, recordError)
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
		if pruneError := pruneSnapshots(ctx, snapshotDirectory, filepath.Base(snapshotPath)); pruneError != nil {
			return fmt.Errorf("deleting old main database snapshots: %w", pruneError)
		}
	}

	isRecorded, recordError := recordMigration(ctx, mainDatabase, hubVersion)
	if recordError != nil {
		return recordError
	}
	if _, upError := provider.Up(ctx); upError != nil {
		return fmt.Errorf("applying main migrations: %w", upError)
	}
	// Only now is there a table for it in a database from before the record.
	if !isRecorded {
		if _, recordError = recordMigration(ctx, mainDatabase, hubVersion); recordError != nil {
			return recordError
		}
	}
	logger.Info("migrated the main database", "from_version", currentVersion, "to_version", newestVersion)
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

// MigrateMetrics brings the metrics database (metrics.db) up to the newest
// of migrations, and reports whether it was empty before, with no schema at
// all. Like audit.db it's additive-only (ARCHITECTURE.md §10.1):
//
//   - a schema newer than the newest migration is accepted with a warning: a
//     newer hub only ever added to it, so this hub can still read and store
//     samples;
//   - pending migrations are applied without a snapshot.
//
// An error for which IsUnreadable is true means that the file is corrupt, and
// the caller may replace it: only the history is lost with it. Call it before
// anything else uses the database. The main and the audit database can't be
// given up, and have functions of their own.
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
		logger.Warn("the metrics database has a newer schema than this hub knows; using it, since metrics migrations only ever add",
			"schema_version", currentVersion, "newest_known_version", newestVersion)
		return false, nil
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

// NewestVersion returns the version of the newest of migrations, which a hub of this
// version brings a database up to. Use it to judge a schema version without the
// database at hand; SchemaVersions reads both.
func NewestVersion(migrations fs.FS) (int64, error) {
	entries, listError := fs.ReadDir(migrations, ".")
	if listError != nil {
		return 0, fmt.Errorf("listing migrations: %w", listError)
	}
	var newestVersion int64
	for _, entry := range entries {
		migrationVersion, parseError := goose.NumericComponent(entry.Name())
		if parseError != nil {
			return 0, fmt.Errorf("reading the version of a migration: %w", parseError)
		}
		newestVersion = max(newestVersion, migrationVersion)
	}
	return newestVersion, nil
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
