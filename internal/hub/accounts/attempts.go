package accounts

import (
	"context"
	"errors"

	"elohim/internal/hub/audit"
)

// The actions of the audit entries for the waits that failed attempts cause.
const (
	usernameWaitStartedAction = "username.wait_started"
	addressWaitStartedAction  = "address.wait_started"
)

// ErrWrongPassword is returned for a wrong password, and by SignIn for a username
// that no user has too: which of them it was isn't said.
var ErrWrongPassword = errors.New("the username or the password is wrong")

// errPasswordReplaced is returned by the complete of a passwordAttempt if the
// user has another password by now than the one that was checked.
var errPasswordReplaced = errors.New("the password was changed in the meantime")

// passwordAttempt is an attempt to do something that takes a user's password.
type passwordAttempt struct {
	// It counts as a failure already.
	*countedAttempt
	// username is whose password it takes. It may be any text from a client.
	username string
	sourceIP string
	// failureEntry is the audit entry for a wrong password, but for its target,
	// and failureMessage what the log says then.
	failureEntry   audit.Entry
	failureMessage string
	// isPasswordRight says whether the password that was given is the one that hash
	// was made from. It's called in the hashing queue, also if no user has the
	// username.
	isPasswordRight func(hash passwordHash) bool
	// complete does what the password was needed for, once it's right for the user
	// with this hash. It audits that itself.
	complete func(user User, hash passwordHash) error
}

// runAttempt checks the password and completes the attempt, or records its
// failure and returns ErrWrongPassword. It returns ErrHashingBusy, and doesn't
// count the attempt, if there's no place in the queue. It has one until it
// returns, which also bounds how many attempts use the databases at once.
//
// An attempt whose client gives up still counts, also with the right password:
// otherwise the counts would show that it was right, without an audit entry.
func (store *Store) runAttempt(ctx context.Context, attempt passwordAttempt) error {
	// Before the user is looked up: attempts that find the queue full don't count,
	// so anyone could time as many as they like to see whether a user exists.
	leave, busyError := store.hashing.takePlace()
	if busyError != nil {
		attempt.takeBack()
		return busyError
	}
	defer leave()
	// Also for a client that has gone: a wait that begins with this attempt is
	// audited if the user exists.
	user, hash, readError := store.userWithHash(context.WithoutCancel(ctx), attempt.username)
	if readError != nil {
		attempt.takeBack()
		return readError
	}
	isRight := false
	if turnError := store.hashing.takeTurn(ctx, func() { isRight = attempt.isPasswordRight(hash) }); turnError != nil {
		// The client gave up before its turn, so nobody knows whether it's a
		// failure.
		return errors.Join(turnError, store.recordStartedWaits(ctx, attempt.countedAttempt, user, attempt.sourceIP))
	}
	if isRight && user.ID != "" {
		completeError := attempt.complete(user, hash)
		if completeError == nil {
			attempt.takeBack()
			return nil
		}
		if !errors.Is(completeError, errPasswordReplaced) {
			if ctx.Err() != nil {
				return errors.Join(completeError, store.recordStartedWaits(ctx, attempt.countedAttempt, user, attempt.sourceIP))
			}
			attempt.takeBack()
			return completeError
		}
	}
	failureEntry := attempt.failureEntry
	if user.ID != "" {
		failureEntry.TargetType, failureEntry.TargetID, failureEntry.TargetName = "user", user.ID, user.Username
	}
	store.logger.Warn(attempt.failureMessage, "source_ip", attempt.sourceIP, "user_id", user.ID)
	if auditError := store.recordStartedWaits(ctx, attempt.countedAttempt, user, attempt.sourceIP, failureEntry); auditError != nil {
		return auditError
	}
	return ErrWrongPassword
}

// recordStartedWaits audits failureEntries, and then the waits that begin with the
// attempt: that of an address, and that of a username if user has it. Attempts
// during a wait aren't audited, so this is where the audit log says that there
// may have been any. It does so also for a client that has gone, or it could
// guess without a trace.
//
// All entries are one write: a username that exists has one more of them, and a
// write of its own would show in the time of the answer.
func (store *Store) recordStartedWaits(ctx context.Context, attempt *countedAttempt, user User, sourceIP string, failureEntries ...audit.Entry) error {
	entries := failureEntries
	for _, wait := range attempt.startedWaits() {
		entry := audit.Entry{
			ActorType: audit.ActorSystem, Result: audit.ResultSuccess, SourceIP: sourceIP,
			Details: map[string]any{"waitSeconds": wholeSeconds(wait.length)},
		}
		switch wait.counts {
		case &store.limits.addresses:
			entry.Action, entry.TargetType, entry.TargetID = addressWaitStartedAction, "address", wait.key
			store.logger.Warn("an address has to wait after too many failed attempts", "address", wait.key, "wait", wait.length.String())
		case &store.limits.usernames:
			if user.ID == "" {
				continue
			}
			entry.Action, entry.TargetType, entry.TargetID, entry.TargetName = usernameWaitStartedAction, "user", user.ID, user.Username
			store.logger.Warn("a username has to wait after too many failed attempts",
				"user_id", user.ID, "source_ip", sourceIP, "wait", wait.length.String())
		default:
			// The user's own changes of the password: their failures are audited.
			continue
		}
		entries = append(entries, entry)
	}
	if len(entries) == 0 {
		return nil
	}
	return store.auditLog.AppendAll(context.WithoutCancel(ctx), entries)
}
