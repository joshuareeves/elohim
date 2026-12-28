package accounts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"elohim/internal/hub/audit"
)

// ErrRecoveryCodeRefused is returned for a recovery code where only a code from the
// authenticator app counts.
var ErrRecoveryCodeRefused = errors.New("a recovery code isn't accepted here")

// UseCodeForRestore uses up a code that the session's user has given to restore the hub's
// data, and returns its time step, which the restored data has to know (EndRestoredSignIns).
// Call it once nothing but the code can keep the restore from beginning. dataName says which
// data it is, for the audit log.
//
// A wrong code counts as one on the account page does, and is audited. The restore itself is for
// the caller to audit. It returns ErrRecoveryCodeRefused, before anything counts, for a recovery
// code: these are only for getting back into an account. The other errors are those of
// StartReplacing.
func (store *Store) UseCodeForRestore(ctx context.Context, session Session, code Code, dataName, sourceIP string) (codeStep int64, useError error) {
	if code.kind != CodeFromAuthenticator {
		return 0, ErrRecoveryCodeRefused
	}
	refusal := userEntry(session, "backup.restore_refused", sourceIP)
	refusal.TargetType, refusal.TargetID, refusal.TargetName = "backup", "", dataName
	refusal.Result, refusal.Details = audit.ResultFailure, map[string]any{}
	useError = store.runCodeAttempt(ctx, codeAttempt{
		user: session.User, code: code, sourceIP: sourceIP,
		failureEntry: refusal, failureMessage: "a restore of the hub's data failed at the code",
		claim: func(transaction *sql.Tx) error { return claimSession(ctx, transaction, session.ID) },
		complete: func(transaction *sql.Tx, _ bool) error {
			readError := transaction.QueryRowContext(ctx, "SELECT last_used_step FROM authenticators WHERE user_id = ?", session.User.ID).Scan(&codeStep)
			if readError != nil {
				return fmt.Errorf("reading the time step of the code: %w", readError)
			}
			return nil
		},
	})
	if useError != nil {
		return 0, useError
	}
	return codeStep, nil
}
