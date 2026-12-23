package accounts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// The actions of the audit entries for what the commands on the hub's host reset.
const (
	passwordResetAction     = "password.reset"
	secondFactorResetAction = "second_factor.reset"
)

// wasOffAlreadyDetail is on the entry for the reset of a second factor that was off.
const wasOffAlreadyDetail = "wasOffAlready"

// UnknownUserError is returned for a reset of a user that the hub doesn't have. It
// doesn't have what was given as the username, which may be a password.
type UnknownUserError struct {
	// Usernames has those of all users, for whoever may read the database anyway. It's
	// empty if the hub isn't set up yet.
	Usernames []string
}

// Error implements error, without the usernames.
func (*UnknownUserError) Error() string { return "no user has this username" }

// PasswordReset is what ResetPassword has done.
type PasswordReset struct {
	User User
	// TemporaryPassword is the user's from now on, for TemporaryPasswordLifetime. Give it
	// to whoever asked for the reset and to nobody else, the log included: the store has
	// only its hash.
	TemporaryPassword string
	// IsSecondFactorOn says that signing in with it takes a code too.
	IsSecondFactorOn bool
}

// SecondFactorReset is what ResetSecondFactor has done.
type SecondFactorReset struct {
	User User
	// WasOffAlready says that there was no second factor to remove.
	WasOffAlready bool
	// IsPasswordTemporary says that the user's password is one that ResetPassword made.
	IsPasswordTemporary bool
}

// ResetPassword gives the user with this username, in whichever case, a temporary
// password in place of the one they have, which stops working. It leads only to choosing
// a new one (ChooseNewPassword). All sessions and unfinished sign-ins of the user end.
// Their second factor stays, and so do the waits that failed attempts have caused.
//
// It returns an *UnknownUserError. It's how the command "login reset-password", in a
// process of its own, lets a user back in while the hub runs.
func (store *Store) ResetPassword(ctx context.Context, username string) (PasswordReset, error) {
	reset := PasswordReset{TemporaryPassword: newTemporaryPassword()}
	hash, hashError := store.hashNewPassword(ctx, reset.TemporaryPassword)
	if hashError != nil {
		return PasswordReset{}, hashError
	}
	hash.resetAt = store.now()
	resetError := store.resetUser(ctx, username, func(transaction *sql.Tx, user User) (audit.Entry, error) {
		reset.User = user
		var readError error
		if reset.IsSecondFactorOn, readError = hasSecondFactor(ctx, transaction, user.ID); readError != nil {
			return audit.Entry{}, readError
		}
		return audit.Entry{Action: passwordResetAction}, storePassword(ctx, transaction, user.ID, hash)
	})
	if resetError != nil {
		return PasswordReset{}, fmt.Errorf("resetting a password: %w", resetError)
	}
	return reset, nil
}

// ResetSecondFactor removes the authenticator and the recovery codes of the user with
// this username, in whichever case. If their role needs a second factor, the next sign-in
// leads to setting one up. All sessions, unfinished sign-ins and open setups of the user
// end, also if their second factor is off already. Their password stays, and so do the
// waits that failed attempts have caused.
//
// It returns an *UnknownUserError, and needs no master key. It's how the command "login
// reset-second-factor", in a process of its own, lets a user back in while the hub runs.
func (store *Store) ResetSecondFactor(ctx context.Context, username string) (SecondFactorReset, error) {
	var reset SecondFactorReset
	resetError := store.resetUser(ctx, username, func(transaction *sql.Tx, user User) (audit.Entry, error) {
		reset.User = user
		isOn, readError := hasSecondFactor(ctx, transaction, user.ID)
		if readError != nil {
			return audit.Entry{}, readError
		}
		readError = transaction.QueryRowContext(ctx, "SELECT temporary_password_at IS NOT NULL FROM users WHERE id = ?", user.ID).
			Scan(&reset.IsPasswordTemporary)
		if readError != nil {
			return audit.Entry{}, fmt.Errorf("looking for a temporary password: %w", readError)
		}
		entry := audit.Entry{Action: secondFactorResetAction}
		if !isOn {
			reset.WasOffAlready = true
			entry.Details = map[string]any{wasOffAlreadyDetail: true}
		}
		return entry, removeSecondFactor(ctx, transaction, user.ID)
	})
	if resetError != nil {
		return SecondFactorReset{}, fmt.Errorf("resetting a second factor: %w", resetError)
	}
	return reset, nil
}

// resetUser calls reset for the user with this username, in a transaction that also ends
// their sessions and unfinished sign-ins, and audits what reset returns the action and
// the details of. It returns an *UnknownUserError.
func (store *Store) resetUser(
	ctx context.Context, username string, reset func(transaction *sql.Tx, user User) (audit.Entry, error),
) error {
	var endedSessionIDs []string
	resetError := database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
		// It changes nothing, but the transaction has to begin with a write: whatever a
		// request does at the same time is then either ended here, or finds the reset done.
		var user User
		findError := transaction.QueryRowContext(ctx, "UPDATE users SET id = id WHERE username = ? RETURNING id, username, role", username).
			Scan(&user.ID, &user.Username, &user.Role)
		if errors.Is(findError, sql.ErrNoRows) {
			usernames, listError := listUsernames(ctx, transaction)
			if listError != nil {
				return listError
			}
			return &UnknownUserError{Usernames: usernames}
		}
		if findError != nil {
			return fmt.Errorf("looking for the user: %w", findError)
		}
		entry, changeError := reset(transaction, user)
		if changeError != nil {
			return changeError
		}
		var endError error
		// There is no session to spare: one without an ID ends all of the user's.
		if endedSessionIDs, endError = endOtherSignIns(ctx, transaction, Session{User: user}); endError != nil {
			return endError
		}
		entry.ActorType, entry.Result = audit.ActorSystem, audit.ResultSuccess
		entry.TargetType, entry.TargetID, entry.TargetName = "user", user.ID, user.Username
		return store.auditLog.Append(ctx, entry)
	})
	if resetError != nil {
		return resetError
	}
	store.reportEnded(endedSessionIDs)
	return nil
}

// listUsernames returns the usernames of all users, in their order.
func listUsernames(ctx context.Context, transaction *sql.Tx) (usernames []string, listError error) {
	rows, queryError := transaction.QueryContext(ctx, "SELECT username FROM users ORDER BY username")
	if queryError != nil {
		return nil, fmt.Errorf("listing the usernames: %w", queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil && listError == nil {
			listError = fmt.Errorf("listing the usernames: %w", closeError)
		}
	}()
	for rows.Next() {
		var username string
		if scanError := rows.Scan(&username); scanError != nil {
			return nil, fmt.Errorf("reading a username: %w", scanError)
		}
		usernames = append(usernames, username)
	}
	if rowsError := rows.Err(); rowsError != nil {
		return nil, fmt.Errorf("listing the usernames: %w", rowsError)
	}
	return usernames, nil
}
