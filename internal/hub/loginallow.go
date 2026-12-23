package hub

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/audit"
)

// AllowSignIns is the command "login allow": it lets sign-ins from config.Address
// skip the waits of the login limits for a short time (accounts.Store.AllowSignIns).
// The hub should be running; the allowance holds from the next sign-in on.
//
// It changes only what a hub of this version has set up before (workOnDatabases),
// and otherwise returns an error that says what to do. Warnings go to logger.
func AllowSignIns(ctx context.Context, config LoginAllowConfig, logger *slog.Logger) error {
	return workOnDatabases(ctx, config.DataDirectory, logger, func(mainDatabase, auditDatabase *sql.DB) error {
		// An allowance needs no secret and ends no session.
		accountStore := accounts.NewStore(mainDatabase, nil, audit.New(auditDatabase), time.Now, logger, func([]string) {})
		return accountStore.AllowSignIns(ctx, config.Address)
	})
}
