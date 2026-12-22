package hub

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/hubkeys"
	"elohim/internal/hub/vault"
)

// ResetTLSCertificate is the command "tls reset": it replaces the TLS
// certificate of a hub and its key, whatever they are, also ones that can't be
// read, and returns the new certificate's fingerprint. The hub may be running.
// It goes on with the old certificate until its next start, or until it would
// have replaced that one by itself.
//
// It changes only what a hub of this version has set up before. It creates no
// folder, database or master key and migrates nothing, so that a mistyped
// folder can't look like a success; whatever is missing, open to others or of
// another version gives an error that says what to do, and nothing is changed.
// Only a newer audit.db is accepted, as by the hub's start, so that a hub that
// went back a version can still be reset. Warnings go to logger.
func ResetTLSCertificate(ctx context.Context, config TLSResetConfig, logger *slog.Logger) (fingerprint string, resetError error) {
	fingerprint, resetError = resetTLSCertificate(ctx, config, logger)
	switch {
	case database.IsLocked(resetError):
		return "", fmt.Errorf("another program keeps the hub's databases locked; try again and, if that doesn't help, stop the hub first: %w", resetError)
	case errors.Is(resetError, fs.ErrPermission):
		return "", fmt.Errorf("run this as the user that the hub runs as, or as root: %w", resetError)
	}
	return fingerprint, resetError
}

func resetTLSCertificate(ctx context.Context, config TLSResetConfig, logger *slog.Logger) (string, error) {
	directoryError := checkDataDirectory(config.DataDirectory)
	if errors.Is(directoryError, os.ErrNotExist) {
		return "", fmt.Errorf("ELOHIM_DATA_DIR (--data-dir) %s doesn't exist; give the data folder of a hub that has started before", config.DataDirectory)
	}
	if directoryError != nil {
		return "", directoryError
	}
	mainDatabase, openError := openForReset(ctx, mainDatabasePath(config.DataDirectory), database.MainMigrations(), false, logger)
	if openError != nil {
		return "", openError
	}
	defer closeAfterReset(mainDatabase, logger)
	auditDatabase, openAuditError := openForReset(ctx, auditDatabasePath(config.DataDirectory), database.AuditMigrations(), true, logger)
	if openAuditError != nil {
		return "", openAuditError
	}
	defer closeAfterReset(auditDatabase, logger)
	keyVault, openVaultError := vault.OpenExisting(ctx, mainDatabase, config.MasterKeyFile)
	if openVaultError != nil {
		return "", fmt.Errorf("opening the vault: %w", openVaultError)
	}

	certificateStore := &hubkeys.TLSCertificateStore{
		MainDatabase: mainDatabase, KeyVault: keyVault, AuditLog: audit.New(auditDatabase), HostName: os.Hostname, Now: time.Now, Logger: logger,
	}
	certificate, replaceError := certificateStore.Reset(ctx)
	if replaceError != nil {
		return "", replaceError
	}
	return certificate.Fingerprint(), nil
}

// openForReset opens the hub's database at path, which must exist and have the
// schema that this version's migrations lead to, or a newer one if acceptsNewer.
// The caller closes it with closeAfterReset. Run by root for a hub of another
// user, it leaves no file that the hub can't open: SQLite gives the -wal and
// -shm files that it creates to the owner of the database.
func openForReset(ctx context.Context, path string, migrations fs.FS, acceptsNewer bool, logger *slog.Logger) (*sql.DB, error) {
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
		closeAfterReset(pool, logger)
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

// closeAfterReset closes a database of the hub. A failure is only a warning:
// whatever was committed is on the disk, and the hub reads it from there.
func closeAfterReset(pool *sql.DB, logger *slog.Logger) {
	if closeError := pool.Close(); closeError != nil {
		logger.Warn("closing a database of the hub failed", "error", closeError)
	}
}
