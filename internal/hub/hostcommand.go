package hub

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"

	"elohim/internal/hub/database"
	"elohim/internal/hub/restore"
)

// workOnDatabases does a command's work on the databases of a hub that has
// started before, which may be running. It changes nothing but what work does:
// it creates no folder and no database and migrates nothing, so that a mistyped
// folder can't look like a success. Whatever is missing, open to others or of
// another version gives an error that says what to do, and work isn't called.
// Only a newer audit.db is accepted, as by the hub's start, so that the commands
// still work on a hub that went back a version. No restore moves the databases meanwhile
// (restore.LockForCommand). Warnings go to logger.
func workOnDatabases(ctx context.Context, dataDirectory string, logger *slog.Logger, work func(mainDatabase, auditDatabase *sql.DB) error) error {
	workError := openAndWork(ctx, dataDirectory, logger, work)
	switch {
	case database.IsLocked(workError):
		return fmt.Errorf("another program keeps the hub's databases locked; try again and, if that doesn't help, stop the hub first: %w", workError)
	case errors.Is(workError, fs.ErrPermission):
		return fmt.Errorf("run this as the user that the hub runs as, or as root: %w", workError)
	}
	return workError
}

func openAndWork(ctx context.Context, dataDirectory string, logger *slog.Logger, work func(mainDatabase, auditDatabase *sql.DB) error) error {
	directoryError := checkDataDirectory(dataDirectory)
	if errors.Is(directoryError, os.ErrNotExist) {
		return fmt.Errorf("ELOHIM_DATA_DIR (--data-dir) %s doesn't exist; give the data folder of a hub that has started before", dataDirectory)
	}
	if directoryError != nil {
		return directoryError
	}
	unlock, lockError := restore.LockForCommand(ctx, dataDirectory)
	if lockError != nil {
		return lockError
	}
	defer unlock()
	mainDatabase, openError := openForCommand(ctx, mainDatabasePath(dataDirectory), database.MainMigrations(), false, logger)
	if openError != nil {
		return openError
	}
	defer closeAfterCommand(mainDatabase, logger)
	if temporaryFilesError := database.KeepTemporaryFilesIn(ctx, mainDatabase, dataDirectory); temporaryFilesError != nil {
		return temporaryFilesError
	}
	auditDatabase, openAuditError := openForCommand(ctx, auditDatabasePath(dataDirectory), database.AuditMigrations(), true, logger)
	if openAuditError != nil {
		return openAuditError
	}
	defer closeAfterCommand(auditDatabase, logger)
	return work(mainDatabase, auditDatabase)
}

// openForCommand opens the hub's database at path, which must exist and have the
// schema that this version's migrations lead to, or a newer one if acceptsNewer.
// The caller closes it with closeAfterCommand. Run by root for a hub of another
// user, it leaves no file that the hub can't open: SQLite gives the -wal and
// -shm files that it creates to the owner of the database.
func openForCommand(ctx context.Context, path string, migrations fs.FS, acceptsNewer bool, logger *slog.Logger) (*sql.DB, error) {
	exists, inspectError := fileExists(path)
	if inspectError != nil {
		return nil, inspectError
	}
	if !exists {
		return nil, fmt.Errorf("%s doesn't exist, so this isn't the data folder of a hub that has started before; check ELOHIM_DATA_DIR (--data-dir)", path)
	}
	pool, openError := database.OpenExisting(ctx, path)
	if openError != nil {
		return nil, openError
	}
	if versionError := requireUsableSchema(ctx, pool, path, migrations, acceptsNewer); versionError != nil {
		closeAfterCommand(pool, logger)
		return nil, versionError
	}
	return pool, nil
}

// requireUsableSchema returns an error unless pool, the database at path, has
// the version that migrations lead to, or a newer one if acceptsNewer.
func requireUsableSchema(ctx context.Context, pool *sql.DB, path string, migrations fs.FS, acceptsNewer bool) error {
	currentVersion, newestVersion, versionsError := database.SchemaVersions(ctx, pool, migrations)
	switch {
	case versionsError != nil:
		return fmt.Errorf("checking %s: %w", path, versionsError)
	case currentVersion < newestVersion:
		return fmt.Errorf("%s has schema version %d, older than this program's %d; start this version of the hub once first, which updates it",
			path, currentVersion, newestVersion)
	case currentVersion > newestVersion && !acceptsNewer:
		return fmt.Errorf("%s has schema version %d, newer than this program's %d; use the elohim-hub of the version that the hub has now",
			path, currentVersion, newestVersion)
	}
	return nil
}

// closeAfterCommand closes a database of the hub. A failure is only a warning:
// whatever was committed is on the disk, and the hub reads it from there.
func closeAfterCommand(pool *sql.DB, logger *slog.Logger) {
	if closeError := pool.Close(); closeError != nil {
		logger.Warn("closing a database of the hub failed", "error", closeError)
	}
}
