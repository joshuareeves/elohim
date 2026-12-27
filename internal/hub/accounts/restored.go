package accounts

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// EndRestoredSignIns ends all sessions and all unfinished sign-ins in a main database that was
// just restored, with their setups of authenticators, in the transaction that completes the
// restore. The database is from an earlier time: what was signed out since would be signed in
// again.
//
// It also counts every authenticator's codes as used, up to the latest that would be accepted
// now. The restored database doesn't know which ones were, among them the one for the restore
// itself: codeStep is its time step, which can be later still, or 0 if the restore took no code.
// So the first code that works can take up to a minute to show.
//
// Temporary passwords have run out then, since they may have been used too. Such a user needs a new
// one (ResetPassword). The passwords that users have chosen stay.
func EndRestoredSignIns(ctx context.Context, transaction *sql.Tx, now time.Time, codeStep int64) error {
	if _, sessionsError := transaction.ExecContext(ctx, "DELETE FROM sessions"); sessionsError != nil {
		return fmt.Errorf("ending all sessions: %w", sessionsError)
	}
	if _, signInsError := transaction.ExecContext(ctx, "DELETE FROM unfinished_sign_ins"); signInsError != nil {
		return fmt.Errorf("ending all unfinished sign-ins: %w", signInsError)
	}
	usedStep := max(now.Unix()/timeStepSeconds+acceptedStepDistance, codeStep)
	if _, codesError := transaction.ExecContext(ctx, "UPDATE authenticators SET last_used_step = ? WHERE last_used_step < ?", usedStep, usedStep); codesError != nil {
		return fmt.Errorf("marking all codes that are accepted now as used: %w", codesError)
	}
	// 1970, and not just an hour ago: this holds also if the clock is set back.
	if _, passwordsError := transaction.ExecContext(ctx, "UPDATE users SET temporary_password_at = 0 WHERE temporary_password_at IS NOT NULL"); passwordsError != nil {
		return fmt.Errorf("ending all temporary passwords: %w", passwordsError)
	}
	return nil
}
