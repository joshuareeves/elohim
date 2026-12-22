package accounts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// The actions of the audit entries for signing in and out.
const (
	signInCompletedAction  = "sign_in.completed"
	signInFailedAction     = "sign_in.failed"
	signOutCompletedAction = "sign_out.completed"
)

// Credentials are what someone signs in with, as they were typed.
type Credentials struct {
	Username string
	Password string
}

// SignIn begins a session of the user with these credentials. replacedSessionID
// is the session that the request came with, which ends then, or "". sourceIP is
// the caller's address ("" if unknown): it's what the limit per address goes by.
//
// It returns ErrWrongPassword for a wrong username or password, without saying
// which, after the same work for both, a *WaitError if the username or the
// address has to wait, and ErrHashingBusy. Failures are audited, those that a
// *WaitError or ErrHashingBusy refused aren't. An allowance for the address
// (AllowSignIns) skips the waits, but its failures count towards them as any
// other.
func (store *Store) SignIn(ctx context.Context, credentials Credentials, replacedSessionID, sourceIP string) (SignIn, error) {
	allowanceID, allowanceError := store.useAllowance(ctx, sourceIP)
	if allowanceError != nil {
		return SignIn{}, allowanceError
	}
	limitingKeys := []limitedKey{store.limits.username(credentials.Username), store.limits.address(sourceIP)}
	attempt, waitError := store.limits.begin(limitingKeys)
	hasSkippedWait := waitError != nil && allowanceID != ""
	var skippedKeys []limitedKey
	var failureDetails map[string]any
	switch {
	case hasSkippedWait:
		attempt, skippedKeys = &countedAttempt{limits: store.limits}, limitingKeys
		failureDetails = map[string]any{waitSkippedDetail: true}
	case waitError != nil:
		return SignIn{}, waitError
	}
	var signIn SignIn
	attemptError := store.runAttempt(ctx, passwordAttempt{
		countedAttempt: attempt, username: credentials.Username, sourceIP: sourceIP,
		allowanceID: allowanceID, skippedKeys: skippedKeys,
		failureEntry: audit.Entry{
			ActorType: audit.ActorAnonymous, Action: signInFailedAction, Result: audit.ResultFailure, SourceIP: sourceIP, Details: failureDetails,
		},
		failureMessage:  "a sign-in failed",
		isPasswordRight: func(hash passwordHash) bool { return hash.isOf(credentials.Password) },
		complete: func(user User, hash passwordHash) error {
			var startError error
			signIn, startError = store.startVerifiedSession(ctx, user, hash, replacedSessionID, sourceIP, hasSkippedWait)
			return startError
		},
	})
	if attemptError != nil {
		return SignIn{}, attemptError
	}
	return signIn, nil
}

// userWithHash returns the user with this username, which may be any text from a
// client, and their password's hash. If there is no such user it returns the zero
// User and a hash that takes as long to check.
func (store *Store) userWithHash(ctx context.Context, username string) (User, passwordHash, error) {
	var user User
	var hash passwordHash
	readError := store.mainDatabase.QueryRowContext(ctx, `
		SELECT id, username, role, password_hash, password_salt, password_memory_kibibytes, password_passes, password_lanes
		FROM users WHERE username = ?`, username).
		Scan(&user.ID, &user.Username, &user.Role, &hash.key, &hash.salt, &hash.cost.memoryKibibytes, &hash.cost.passes, &hash.cost.lanes)
	if errors.Is(readError, sql.ErrNoRows) {
		return User{}, passwordHash{key: make([]byte, keyBytes), salt: make([]byte, saltBytes), cost: newHashCost}, nil
	}
	if readError != nil {
		return User{}, passwordHash{}, fmt.Errorf("reading a user: %w", readError)
	}
	return user, hash, nil
}

// startVerifiedSession begins a session of the user, whose password was checked
// against hash, and ends the one with replacedSessionID. It returns
// errPasswordReplaced if the user has another hash by now, so that no sign-in with
// the old password outlives a change of it. It ends the allowance of sourceIP, and
// hasSkippedWait says for the audit entry that the sign-in needed that.
func (store *Store) startVerifiedSession(
	ctx context.Context, user User, hash passwordHash, replacedSessionID, sourceIP string, hasSkippedWait bool,
) (SignIn, error) {
	var signIn SignIn
	startError := database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
		// It begins with a write, so the hash can't change after it's compared.
		var insertError error
		if signIn, insertError = store.startSession(ctx, transaction, user); insertError != nil {
			return insertError
		}
		var isCurrentHash bool
		readError := transaction.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE id = ? AND password_hash = ?)", user.ID, hash.key).
			Scan(&isCurrentHash)
		if readError != nil {
			return fmt.Errorf("comparing the password's hash: %w", readError)
		}
		if !isCurrentHash {
			return errPasswordReplaced
		}
		if _, deleteError := transaction.ExecContext(ctx, "DELETE FROM sessions WHERE id = ?", replacedSessionID); deleteError != nil {
			return fmt.Errorf("ending the replaced session: %w", deleteError)
		}
		if endError := endAllowance(ctx, transaction, sourceIP); endError != nil {
			return endError
		}
		entry := userEntry(signIn.Session, signInCompletedAction, sourceIP)
		entry.Details = map[string]any{}
		if replacedSessionID != "" {
			entry.Details["replacedSession"] = replacedSessionID
		}
		if hasSkippedWait {
			entry.Details[waitSkippedDetail] = true
		}
		return store.auditLog.Append(ctx, entry)
	})
	if startError != nil {
		return SignIn{}, fmt.Errorf("signing a user in: %w", startError)
	}
	if replacedSessionID != "" {
		store.reportEnded([]string{replacedSessionID})
	}
	return signIn, nil
}

// SignOut ends the session, for good. Its token leads to nothing from then on.
// Nothing happens if it has ended already.
func (store *Store) SignOut(ctx context.Context, session Session, sourceIP string) error {
	signOutError := database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
		deleteResult, deleteError := transaction.ExecContext(ctx, "DELETE FROM sessions WHERE id = ?", session.ID)
		if deleteError != nil {
			return fmt.Errorf("deleting the session: %w", deleteError)
		}
		deletedRows, countError := deleteResult.RowsAffected()
		if countError != nil {
			return fmt.Errorf("deleting the session: %w", countError)
		}
		if deletedRows == 0 {
			return nil
		}
		return store.auditLog.Append(ctx, userEntry(session, signOutCompletedAction, sourceIP))
	})
	if signOutError != nil {
		return fmt.Errorf("signing a user out: %w", signOutError)
	}
	store.reportEnded([]string{session.ID})
	return nil
}

// userEntry returns the audit entry for what the session's user did with their own
// account.
func userEntry(session Session, action, sourceIP string) audit.Entry {
	user := session.User
	return audit.Entry{
		ActorType: audit.ActorUser, ActorID: user.ID, ActorName: user.Username, Action: action,
		TargetType: "user", TargetID: user.ID, TargetName: user.Username,
		Result: audit.ResultSuccess, SourceIP: sourceIP, SessionID: session.ID,
	}
}
