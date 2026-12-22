package hub

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/hubkeys"
	"elohim/internal/hub/vault"
)

// ResetTLSCertificate is the command "tls reset": it replaces the TLS
// certificate of a hub and its key, whatever they are, also ones that can't be
// read, and returns the new certificate's fingerprint. The hub may be running.
// It goes on with the old certificate until its next start, or until it would
// have replaced that one by itself.
//
// It changes only what a hub of this version has set up before
// (workOnDatabases), and creates no master key either: a missing one gives an
// error that says what to do, and nothing is changed. Warnings go to logger.
func ResetTLSCertificate(ctx context.Context, config TLSResetConfig, logger *slog.Logger) (fingerprint string, resetError error) {
	resetError = workOnDatabases(ctx, config.DataDirectory, logger, func(mainDatabase, auditDatabase *sql.DB) error {
		keyVault, openVaultError := vault.OpenExisting(ctx, mainDatabase, config.MasterKeyFile)
		if openVaultError != nil {
			return fmt.Errorf("opening the vault: %w", openVaultError)
		}
		certificateStore := &hubkeys.TLSCertificateStore{
			MainDatabase: mainDatabase, KeyVault: keyVault, AuditLog: audit.New(auditDatabase), HostName: os.Hostname, Now: time.Now, Logger: logger,
		}
		certificate, replaceError := certificateStore.Reset(ctx)
		if replaceError != nil {
			return replaceError
		}
		fingerprint = certificate.Fingerprint()
		return nil
	})
	return fingerprint, resetError
}
