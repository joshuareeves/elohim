package accounts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// The actions of the audit entries for signing in and out.
const (
	signInCompletedAction = "sign_in.completed"
	// passwordAcceptedAction is for a right password that a step follows.
	passwordAcceptedAction = "sign_in.password_accepted"
	// signInFailedAction is for a wrong password, and for a wrong code at the step
	// after it.
	signInFailedAction     = "sign_in.failed"
	signOutCompletedAction = "sign_out.completed"
)

// The details of the audit entries for a sign-in with a temporary password.
const (
	// temporaryPasswordDetail is on the entry for a right one.
	temporaryPasswordDetail = "temporaryPassword"
	// temporaryPasswordRanOutDetail is on the failure of one that would have been right
	// within its hour. Nobody else is told.
	temporaryPasswordRanOutDetail = "temporaryPasswordRanOut"
)

// Credentials are what someone signs in with, as they were typed.
type Credentials struct {
	Username string
	Password string
}

// Replaced is what a sign-in's request came with, and what ends when the sign-in puts
// something new in its place.
type Replaced struct {
	// SessionID is the ID of its session, or "".
	SessionID string
	// SignInToken is the token of its unfinished sign-in, or "". It may be any text
	// from a client.
	SignInToken string
}

// PasswordResult is what a right password gives: either a session, or an unfinished
// sign-in while a step is still missing.
type PasswordResult struct {
	// SignIn is the zero one if a step is missing.
	SignIn
	// UnfinishedSignIn is nil if none is.
	UnfinishedSignIn *StartedSignIn
}

// SignIn begins a session of the user with these credentials, or an unfinished
// sign-in if a step is missing: their second factor is on, their password is a temporary
// one, or their role needs a second factor (Step says which step is next). The session
// that the request came with ends only when the new one begins. sourceIP is the caller's
// address ("" if unknown): it's what the limit per address goes by.
//
// It returns ErrWrongPassword for a wrong username or password, or a temporary password
// that has run out, without saying which, after the same work for each, a *WaitError if
// the username or the address has to wait, and ErrHashingBusy. Failures are audited,
// those that a *WaitError or ErrHashingBusy refused aren't. An allowance for the address
// (AllowSignIns) skips the waits, but its failures count towards them as any other. A
// right password that a step follows counts for nothing, and leaves the allowance as it
// was.
func (store *Store) SignIn(ctx context.Context, credentials Credentials, replaced Replaced, sourceIP string) (PasswordResult, error) {
	allowanceID, allowanceError := store.useAllowance(ctx, sourceIP)
	if allowanceError != nil {
		return PasswordResult{}, allowanceError
	}
	limitingKeys := []limitedKey{store.limits.username(credentials.Username), store.limits.address(sourceIP)}
	attempt, waitError := store.limits.begin(limitingKeys)
	hasSkippedWait := waitError != nil && allowanceID != ""
	var skippedKeys []limitedKey
	failureDetails := map[string]any{}
	switch {
	case hasSkippedWait:
		attempt, skippedKeys = &countedAttempt{limits: store.limits}, limitingKeys
		failureDetails[waitSkippedDetail] = true
	case waitError != nil:
		return PasswordResult{}, waitError
	}
	var result PasswordResult
	attemptError := store.runAttempt(ctx, passwordAttempt{
		countedAttempt: attempt, username: credentials.Username, sourceIP: sourceIP,
		allowanceID: allowanceID, skippedKeys: skippedKeys,
		failureEntry: audit.Entry{
			ActorType: audit.ActorAnonymous, Action: signInFailedAction, Result: audit.ResultFailure, SourceIP: sourceIP, Details: failureDetails,
		},
		failureMessage: "a sign-in failed",
		isPasswordRight: func(hash passwordHash) bool {
			if !hash.isOf(credentials.Password) {
				return false
			}
			if hash.hasRunOut(store.now()) {
				failureDetails[temporaryPasswordRanOutDetail] = true
				return false
			}
			return true
		},
		complete: func(user User, hash passwordHash) error {
			var startError error
			result, startError = store.followPassword(ctx, user, hash, replaced, sourceIP, hasSkippedWait)
			return startError
		},
	})
	if attemptError != nil {
		return PasswordResult{}, attemptError
	}
	return result, nil
}

// userWithHash returns the user with this username, which may be any text from a
// client, and their password's hash. If there is no such user it returns the zero
// User and a hash that takes as long to check.
func (store *Store) userWithHash(ctx context.Context, username string) (User, passwordHash, error) {
	var user User
	var hash passwordHash
	var temporaryPasswordAt sql.NullInt64
	readError := store.mainDatabase.QueryRowContext(ctx, `
		SELECT id, username, role, password_hash, password_salt, password_memory_kibibytes, password_passes, password_lanes, temporary_password_at
		FROM users WHERE username = ?`, username).
		Scan(&user.ID, &user.Username, &user.Role, &hash.key, &hash.salt, &hash.cost.memoryKibibytes, &hash.cost.passes, &hash.cost.lanes, &temporaryPasswordAt)
	if errors.Is(readError, sql.ErrNoRows) {
		return User{}, passwordHash{key: make([]byte, keyBytes), salt: make([]byte, saltBytes), cost: newHashCost}, nil
	}
	if readError != nil {
		return User{}, passwordHash{}, fmt.Errorf("reading a user: %w", readError)
	}
	if temporaryPasswordAt.Valid {
		hash.resetAt = time.UnixMilli(temporaryPasswordAt.Int64)
	}
	return user, hash, nil
}

// followPassword begins what the user's right password gives, once it was checked
// against hash. It returns errPasswordReplaced if the user has another hash by now, so
// that no sign-in with the old password outlives a change of it. hasSkippedWait says
// for the audit entry that the password needed the allowance of sourceIP.
func (store *Store) followPassword(
	ctx context.Context, user User, hash passwordHash, replaced Replaced, sourceIP string, hasSkippedWait bool,
) (PasswordResult, error) {
	var result PasswordResult
	details := map[string]any{}
	if hasSkippedWait {
		details[waitSkippedDetail] = true
	}
	startError := database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
		// It begins with a write, so neither the hash nor whether a step is missing can
		// change after it's looked at.
		replacedHash := hashToken(replaced.SignInToken)
		if _, deleteError := transaction.ExecContext(ctx, "DELETE FROM unfinished_sign_ins WHERE token_hash = ?", replacedHash[:]); deleteError != nil {
			return fmt.Errorf("ending the replaced sign-in: %w", deleteError)
		}
		if hashError := checkCurrentHash(ctx, transaction, user.ID, hash); hashError != nil {
			return hashError
		}
		step, readError := missingStep(ctx, transaction, user.ID, "")
		if readError != nil {
			return readError
		}
		var entry audit.Entry
		var beginError error
		if step != "" {
			if result.UnfinishedSignIn, beginError = store.beginUnfinishedSignIn(ctx, transaction, user, step); beginError != nil {
				return beginError
			}
			entry = result.UnfinishedSignIn.auditEntry(passwordAcceptedAction, audit.ResultSuccess, sourceIP)
			if hash.isTemporary() {
				result.UnfinishedSignIn.passwordKind = PasswordTemporary
				details[temporaryPasswordDetail] = true
			}
			maps.Copy(entry.Details, details)
		} else if result.SignIn, entry, beginError = store.beginSession(ctx, transaction, user, replaced.SessionID, sourceIP, details); beginError != nil {
			return beginError
		}
		return store.auditLog.Append(ctx, entry)
	})
	if startError != nil {
		return PasswordResult{}, fmt.Errorf("signing a user in: %w", startError)
	}
	if result.UnfinishedSignIn == nil {
		store.reportReplaced(replaced.SessionID)
	}
	return result, nil
}

// checkCurrentHash returns errPasswordReplaced if hash, which a password was checked
// against, isn't the user's any more. The transaction must have written before.
func checkCurrentHash(ctx context.Context, transaction *sql.Tx, userID string, hash passwordHash) error {
	var isCurrentHash bool
	readError := transaction.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE id = ? AND password_hash = ?)", userID, hash.key).
		Scan(&isCurrentHash)
	if readError != nil {
		return fmt.Errorf("comparing the password's hash: %w", readError)
	}
	if !isCurrentHash {
		return errPasswordReplaced
	}
	return nil
}

// beginSession begins a session of the user, who has done every step, in transaction.
// It ends the session with replacedSessionID and the allowance of sourceIP, and returns
// the audit entry for the sign-in, with details, which the caller has to append. Call
// reportReplaced once that is stored.
func (store *Store) beginSession(
	ctx context.Context, transaction *sql.Tx, user User, replacedSessionID, sourceIP string, details map[string]any,
) (signIn SignIn, completedEntry audit.Entry, beginError error) {
	signIn, startError := store.startSession(ctx, transaction, user)
	if startError != nil {
		return SignIn{}, audit.Entry{}, startError
	}
	if _, deleteError := transaction.ExecContext(ctx, "DELETE FROM sessions WHERE id = ?", replacedSessionID); deleteError != nil {
		return SignIn{}, audit.Entry{}, fmt.Errorf("ending the replaced session: %w", deleteError)
	}
	if endError := endAllowance(ctx, transaction, sourceIP); endError != nil {
		return SignIn{}, audit.Entry{}, endError
	}
	if replacedSessionID != "" {
		details["replacedSession"] = replacedSessionID
	}
	completedEntry = userEntry(signIn.Session, signInCompletedAction, sourceIP)
	completedEntry.Details = details
	return signIn, completedEntry, nil
}

// reportReplaced reports that the session with this ID has ended, unless it's "".
func (store *Store) reportReplaced(sessionID string) {
	if sessionID != "" {
		store.reportEnded([]string{sessionID})
	}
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
