package accounts

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"elohim/internal/hub/audit"
)

const (
	// UnfinishedSignInMaximumAge is how long after the password an unfinished sign-in
	// ends at the latest, whichever step it's at. It's how long a browser needs to
	// keep its token.
	UnfinishedSignInMaximumAge = 30 * time.Minute
	// codeStepTime is how long after the password a code can be entered.
	codeStepTime = 5 * time.Minute
)

// ErrNoUnfinishedSignIn is returned for a token that no unfinished sign-in has, or one
// whose sign-in has ended: it ran out, was completed or started over, or the user's
// password or second factor was changed.
var ErrNoUnfinishedSignIn = errors.New("no unfinished sign-in has this token")

// UnfinishedSignIn is what the right password gives while a step of signing in is
// still missing. It opens nothing but the steps.
type UnfinishedSignIn struct {
	// ID names it in the audit log. It is no secret, unlike the token.
	ID   string
	User User
	// startedAt is when the password was right.
	startedAt time.Time
}

// StartedSignIn is an unfinished sign-in that has just begun.
type StartedSignIn struct {
	UnfinishedSignIn
	// Token is what the requests of its steps prove themselves with. Give it to the
	// client and to nobody else, the log included: the store has only its hash.
	Token string
}

// SignInStep is the step that an unfinished sign-in is at: the user has to enter a
// code.
type SignInStep struct {
	User User
	// Remaining is how long there is still time for it.
	Remaining time.Duration
	// Wait is how long a code has to wait, and why. Its Remaining is 0 if one can be
	// entered now.
	Wait WaitError
}

// beginUnfinishedSignIn stores an unfinished sign-in of the user, in the transaction
// that has compared their password's hash, and deletes every one that has run out.
// It audits the password with details.
func (store *Store) beginUnfinishedSignIn(
	ctx context.Context, transaction *sql.Tx, user User, sourceIP string, details map[string]any,
) (*StartedSignIn, error) {
	now := store.now()
	// Also one from the future: the clock was set back, and it could last for long.
	_, deleteError := transaction.ExecContext(ctx, "DELETE FROM unfinished_sign_ins WHERE created_at <= ? OR created_at > ?",
		now.Add(-codeStepTime).UnixMilli(), now.UnixMilli())
	if deleteError != nil {
		return nil, fmt.Errorf("deleting the sign-ins that have run out: %w", deleteError)
	}
	signIn := &StartedSignIn{
		UnfinishedSignIn: UnfinishedSignIn{ID: strings.ToLower(rand.Text()), User: user, startedAt: now}, Token: newToken(),
	}
	hash := hashToken(signIn.Token)
	_, insertError := transaction.ExecContext(ctx, "INSERT INTO unfinished_sign_ins (id, token_hash, user_id, created_at) VALUES (?, ?, ?, ?)",
		signIn.ID, hash[:], user.ID, now.UnixMilli())
	if insertError != nil {
		return nil, fmt.Errorf("storing an unfinished sign-in: %w", insertError)
	}
	entry := signIn.auditEntry(passwordAcceptedAction, audit.ResultSuccess, sourceIP)
	for detailName, detail := range details {
		entry.Details[detailName] = detail
	}
	return signIn, store.auditLog.Append(ctx, entry)
}

// auditEntry returns the audit entry for what happens in the sign-in before it's a
// session. Nobody has proven yet to be the user, so they are only its target.
func (signIn UnfinishedSignIn) auditEntry(action string, result audit.Result, sourceIP string) audit.Entry {
	return audit.Entry{
		ActorType: audit.ActorAnonymous, Action: action, TargetType: "user", TargetID: signIn.User.ID, TargetName: signIn.User.Username,
		Result: result, SourceIP: sourceIP, Details: map[string]any{unfinishedSignInDetail: signIn.ID},
	}
}

// UnfinishedSignIn returns the unfinished sign-in with this token, which may be any
// text from a client, or ErrNoUnfinishedSignIn.
func (store *Store) UnfinishedSignIn(ctx context.Context, token string) (UnfinishedSignIn, error) {
	now := store.now()
	hash := hashToken(token)
	var signIn UnfinishedSignIn
	var createdAt int64
	// As for a session's token, the time to find a hash gives nothing away.
	readError := store.mainDatabase.QueryRowContext(ctx, `
		SELECT unfinished_sign_ins.id, unfinished_sign_ins.created_at, users.id, users.username, users.role
		FROM unfinished_sign_ins JOIN users ON users.id = unfinished_sign_ins.user_id
		WHERE unfinished_sign_ins.token_hash = ? AND unfinished_sign_ins.created_at > ? AND unfinished_sign_ins.created_at <= ?`,
		hash[:], now.Add(-codeStepTime).UnixMilli(), now.UnixMilli()).
		Scan(&signIn.ID, &createdAt, &signIn.User.ID, &signIn.User.Username, &signIn.User.Role)
	if errors.Is(readError, sql.ErrNoRows) {
		return UnfinishedSignIn{}, ErrNoUnfinishedSignIn
	}
	if readError != nil {
		return UnfinishedSignIn{}, fmt.Errorf("reading an unfinished sign-in: %w", readError)
	}
	signIn.startedAt = time.UnixMilli(createdAt)
	return signIn, nil
}

// Step returns the step that the unfinished sign-in is at, for a request from
// sourceIP, whose address may have to wait too. A wait that an allowance of the address
// skips isn't one.
func (store *Store) Step(ctx context.Context, signIn UnfinishedSignIn, sourceIP string) (SignInStep, error) {
	step := SignInStep{User: signIn.User, Remaining: max(0, signIn.startedAt.Add(codeStepTime).Sub(store.now()))}
	wait, waitReadError := store.codeWait(ctx, signIn.User.ID, []limitedKey{store.limits.address(sourceIP)})
	if waitReadError != nil {
		return SignInStep{}, waitReadError
	}
	if wait.Remaining == 0 {
		return step, nil
	}
	allowanceID, allowanceError := store.findAllowance(ctx, sourceIP)
	if allowanceError != nil {
		return SignInStep{}, allowanceError
	}
	if allowanceID == "" {
		step.Wait = wait
	}
	return step, nil
}

// CodeSignIn is a session that a code has just begun.
type CodeSignIn struct {
	SignIn
	// UsedKind is which kind of code it was.
	UsedKind CodeKind
	// RecoveryCodesLeft is how many recovery codes the user still has.
	RecoveryCodesLeft int
}

// EnterCode completes the unfinished sign-in with a code of its user: it begins the
// session, and ends the one with replacedSessionID, the one that the request came
// with, unless that is "".
//
// It returns ErrWrongCode for a wrong or a used code, which is audited, and a
// *WaitError if the user's codes or the address have to wait, which isn't. An
// allowance for the address (AllowSignIns) skips both waits. It returns
// ErrNoUnfinishedSignIn if the sign-in has ended in the meantime. Of calls at the same
// time only one succeeds.
func (store *Store) EnterCode(ctx context.Context, unfinished UnfinishedSignIn, code Code, replacedSessionID, sourceIP string) (CodeSignIn, error) {
	user := unfinished.User
	signIn := CodeSignIn{UsedKind: code.kind}
	attemptError := store.runCodeAttempt(ctx, codeAttempt{
		user: user, code: code, sourceIP: sourceIP, isSignIn: true,
		failureEntry:   unfinished.auditEntry(signInFailedAction, audit.ResultFailure, sourceIP),
		failureMessage: "a sign-in failed at the code",
		claim: func(transaction *sql.Tx) error {
			now := store.now()
			deleteResult, deleteError := transaction.ExecContext(ctx, "DELETE FROM unfinished_sign_ins WHERE id = ? AND created_at > ? AND created_at <= ?",
				unfinished.ID, now.Add(-codeStepTime).UnixMilli(), now.UnixMilli())
			return changedOne(deleteResult, deleteError, "ending the unfinished sign-in", ErrNoUnfinishedSignIn)
		},
		complete: func(transaction *sql.Tx, hasSkippedWait bool) error {
			var countError error
			if signIn.RecoveryCodesLeft, countError = countRecoveryCodes(ctx, transaction, user.ID); countError != nil {
				return countError
			}
			details := map[string]any{unfinishedSignInDetail: unfinished.ID, codeDetail: string(code.kind)}
			if hasSkippedWait {
				details[waitSkippedDetail] = true
			}
			var beginError error
			signIn.SignIn, beginError = store.beginSession(ctx, transaction, user, replacedSessionID, sourceIP, details)
			return beginError
		},
	})
	if errors.Is(attemptError, ErrSecondFactorOff) {
		return CodeSignIn{}, ErrNoUnfinishedSignIn // it ended when the second factor was turned off
	}
	if attemptError != nil {
		return CodeSignIn{}, attemptError
	}
	store.reportReplaced(replacedSessionID)
	return signIn, nil
}

// StartOver ends the unfinished sign-in: its token leads to nothing from then on.
// Nothing happens if it has ended already. It isn't audited, since it opens nothing.
func (store *Store) StartOver(ctx context.Context, signIn UnfinishedSignIn) error {
	if _, deleteError := store.mainDatabase.ExecContext(ctx, "DELETE FROM unfinished_sign_ins WHERE id = ?", signIn.ID); deleteError != nil {
		return fmt.Errorf("ending an unfinished sign-in: %w", deleteError)
	}
	return nil
}

// endUnfinishedSignIns ends all unfinished sign-ins of the user, in the transaction
// that changes what they were begun with.
func endUnfinishedSignIns(ctx context.Context, transaction *sql.Tx, userID string) error {
	if _, deleteError := transaction.ExecContext(ctx, "DELETE FROM unfinished_sign_ins WHERE user_id = ?", userID); deleteError != nil {
		return fmt.Errorf("ending the user's unfinished sign-ins: %w", deleteError)
	}
	return nil
}
