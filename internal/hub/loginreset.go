package hub

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/audit"
)

// ResetPassword is the command "login reset-password": it gives the user with
// config.Username a temporary password, and says which (accounts.Store.ResetPassword).
// The hub may be running; whatever the user has open there ends.
//
// It changes only what a hub of this version has set up before (workOnDatabases), and
// otherwise returns an error that says what to do, or an *accounts.UnknownUserError.
// Warnings go to logger, the temporary password never does.
func ResetPassword(ctx context.Context, config LoginResetConfig, logger *slog.Logger) (reset accounts.PasswordReset, resetError error) {
	resetError = workOnDatabases(ctx, config.DataDirectory, logger, func(mainDatabase, auditDatabase *sql.DB) error {
		var storeError error
		reset, storeError = newResettingStore(mainDatabase, auditDatabase, logger).ResetPassword(ctx, config.Username)
		return storeError
	})
	return reset, resetError
}

// ResetSecondFactor is the command "login reset-second-factor": it removes the second
// factor of the user with config.Username, without the master key
// (accounts.Store.ResetSecondFactor). Otherwise it's as ResetPassword.
func ResetSecondFactor(ctx context.Context, config LoginResetConfig, logger *slog.Logger) (reset accounts.SecondFactorReset, resetError error) {
	resetError = workOnDatabases(ctx, config.DataDirectory, logger, func(mainDatabase, auditDatabase *sql.DB) error {
		var storeError error
		reset, storeError = newResettingStore(mainDatabase, auditDatabase, logger).ResetSecondFactor(ctx, config.Username)
		return storeError
	})
	return reset, resetError
}

// newResettingStore returns the users and sessions for a reset, which needs no vault. A
// running hub finds the sessions that it ends by itself (accounts.Store.IsSessionOpen).
func newResettingStore(mainDatabase, auditDatabase *sql.DB, logger *slog.Logger) *accounts.Store {
	return accounts.NewStore(mainDatabase, nil, audit.New(auditDatabase), time.Now, logger, func([]string) {})
}
