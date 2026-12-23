package accounts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// The actions of the audit entries for changes of a password.
const (
	// passwordChangedAction is for the account page and for ChooseNewPassword.
	passwordChangedAction      = "password.changed"
	passwordChangeFailedAction = "password.change_failed"
)

// PasswordChange is what a user gives to change their own password.
type PasswordChange struct {
	CurrentPassword string
	NewPassword     string
}

// ChangePassword changes the password of the session's user and ends all their
// other sessions and their unfinished sign-ins.
//
// It returns an *InvalidInputError for a new password that breaks the rules,
// before it looks at the current one. For a wrong current password it returns
// ErrWrongPassword, which is audited and counts towards the login limits too. A
// *WaitError comes only after such failures of this user, and never because of
// failed sign-ins: otherwise anyone could keep a user from changing their
// password. It returns ErrHashingBusy as SignIn does, and ErrNoSession, with nothing
// changed, if the session has ended in the meantime.
func (store *Store) ChangePassword(ctx context.Context, session Session, change PasswordChange, sourceIP string) error {
	if detail := checkPassword(change.NewPassword); detail != "" {
		return &InvalidInputError{PasswordDetail: detail}
	}
	user := session.User
	attempt, waitError := store.beginOwnPassword(user, sourceIP)
	if waitError != nil {
		return waitError
	}
	failureEntry := userEntry(session, passwordChangeFailedAction, sourceIP)
	failureEntry.Result = audit.ResultFailure
	var newHash passwordHash
	return store.runAttempt(ctx, passwordAttempt{
		countedAttempt: attempt, username: user.Username, sourceIP: sourceIP,
		failureEntry: failureEntry, failureMessage: "a change of a password failed: the current one was wrong",
		// Both hashes in one turn, or giving up between them would show that the
		// current password is right, without an audit entry.
		isPasswordRight: func(currentHash passwordHash) bool {
			if !currentHash.isOf(change.CurrentPassword) {
				return false
			}
			newHash = newPasswordHash(change.NewPassword)
			return true
		},
		complete: func(_ User, currentHash passwordHash) error {
			return store.replacePassword(ctx, session, currentHash, newHash, sourceIP)
		},
	})
}

// beginOwnPassword counts an attempt of a user who is signed in to give their current
// password. It returns a *WaitError only after wrong ones typed by a signed-in user.
func (store *Store) beginOwnPassword(user User, sourceIP string) (*countedAttempt, error) {
	return store.limits.begin([]limitedKey{store.limits.passwordChange(user.ID)},
		store.limits.username(user.Username), store.limits.address(sourceIP))
}

// replacePassword stores newHash for the session's user and ends their other
// sessions and their unfinished sign-ins. It returns errPasswordReplaced if
// currentHash, which the current password was checked against, is no longer the
// user's, and ErrNoSession if the session has ended.
func (store *Store) replacePassword(ctx context.Context, session Session, currentHash, newHash passwordHash, sourceIP string) error {
	var endedSessionIDs []string
	replaceError := database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
		// It begins with a write, so neither the hash nor the session can change after
		// it's looked at.
		claimResult, claimError := transaction.ExecContext(ctx, "UPDATE users SET id = id WHERE id = ? AND password_hash = ?", session.User.ID, currentHash.key)
		if hashError := changedOne(claimResult, claimError, "comparing the password's hash", errPasswordReplaced); hashError != nil {
			return hashError
		}
		if sessionError := checkSessionStored(ctx, transaction, session.ID); sessionError != nil {
			return sessionError
		}
		if storeError := storePassword(ctx, transaction, session.User.ID, newHash); storeError != nil {
			return storeError
		}
		var deleteError error
		if endedSessionIDs, deleteError = endOtherSignIns(ctx, transaction, session); deleteError != nil {
			return deleteError
		}
		return store.auditLog.Append(ctx, userEntry(session, passwordChangedAction, sourceIP))
	})
	if replaceError != nil {
		return fmt.Errorf("changing a password: %w", replaceError)
	}
	store.reportEnded(endedSessionIDs)
	return nil
}

// storePassword makes the password with this hash the user's, in place of any other.
func storePassword(ctx context.Context, transaction *sql.Tx, userID string, hash passwordHash) error {
	resetAt := sql.NullInt64{Int64: hash.resetAt.UnixMilli(), Valid: hash.isTemporary()}
	_, updateError := transaction.ExecContext(ctx, `
		UPDATE users SET password_hash = ?, password_salt = ?, password_memory_kibibytes = ?, password_passes = ?, password_lanes = ?,
			temporary_password_at = ?
		WHERE id = ?`, hash.key, hash.salt, hash.cost.memoryKibibytes, hash.cost.passes, hash.cost.lanes, resetAt, userID)
	if updateError != nil {
		return fmt.Errorf("storing the password: %w", updateError)
	}
	return nil
}

// endOtherSignIns ends the sessions of the session's user but that one, whose IDs it
// returns, and all their unfinished sign-ins.
func endOtherSignIns(ctx context.Context, transaction *sql.Tx, session Session) (endedSessionIDs []string, endError error) {
	if unfinishedError := endUnfinishedSignIns(ctx, transaction, session.User.ID); unfinishedError != nil {
		return nil, unfinishedError
	}
	endedSessionIDs, deleteError := deleteOtherSessions(ctx, transaction, session)
	if deleteError != nil {
		return nil, fmt.Errorf("ending the user's other sessions: %w", deleteError)
	}
	return endedSessionIDs, nil
}

// deleteOtherSessions deletes the sessions of the session's user but that one, and
// returns their IDs.
func deleteOtherSessions(ctx context.Context, transaction *sql.Tx, session Session) (_ []string, deleteError error) {
	rows, queryError := transaction.QueryContext(ctx,
		"DELETE FROM sessions WHERE user_id = ? AND id <> ? RETURNING id", session.User.ID, session.ID)
	if queryError != nil {
		return nil, queryError
	}
	defer func() {
		deleteError = errors.Join(deleteError, rows.Close())
	}()
	var sessionIDs []string
	for rows.Next() {
		var sessionID string
		if scanError := rows.Scan(&sessionID); scanError != nil {
			return nil, scanError
		}
		sessionIDs = append(sessionIDs, sessionID)
	}
	return sessionIDs, rows.Err()
}
