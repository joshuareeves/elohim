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

// UnfinishedSignInMaximumAge is how long after the password an unfinished sign-in ends
// at the latest, whichever step it's at. It's how long a browser needs to keep its
// token.
const UnfinishedSignInMaximumAge = 30 * time.Minute

// StepName is a step of signing in that can be missing after the right password.
type StepName string

const (
	// StepCode is entering a code of the user's second factor (EnterCode).
	StepCode StepName = "code"
	// StepSetup is setting up the second factor, for a user who has none and whose role
	// needs one (SignInSetup, ConfirmSignInSetup).
	StepSetup StepName = "setup"
)

// stepTimes has how long after the password there is time for each step.
var stepTimes = map[StepName]time.Duration{StepCode: 5 * time.Minute, StepSetup: UnfinishedSignInMaximumAge}

// ErrNoUnfinishedSignIn is returned for a token that no unfinished sign-in has, or one
// whose sign-in has ended: it ran out, was completed or started over, or the user's
// password or second factor was changed.
var ErrNoUnfinishedSignIn = errors.New("no unfinished sign-in has this token")

// ErrOtherStep is returned for a step that the unfinished sign-in isn't at: Step says
// which one it's at. Nothing is counted or audited then, except for a code whose sign-in
// moves on while it's being checked: that one is, like a wrong code.
var ErrOtherStep = errors.New("the unfinished sign-in is at another step")

// UnfinishedSignIn is what the right password gives while a step of signing in is
// still missing. It opens nothing but the steps.
type UnfinishedSignIn struct {
	// ID names it in the audit log. It is no secret, unlike the token.
	ID   string
	User User
	// step is the one it's at.
	step StepName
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

// SignInStep is the step that an unfinished sign-in is at.
type SignInStep struct {
	Name StepName
	User User
	// Remaining is how long there is still time for it.
	Remaining time.Duration
	// Wait is how long a code has to wait, and why. Its Remaining is 0 if one can be
	// entered now.
	Wait WaitError
}

// isStepMissing says whether the user's right password isn't enough for a session,
// which goes by the role that is stored. Ask it in the transaction that would begin the
// session, once that has written.
func isStepMissing(ctx context.Context, transaction *sql.Tx, userID string) (bool, error) {
	var role Role
	var isOn bool
	readError := transaction.QueryRowContext(ctx,
		"SELECT role, EXISTS (SELECT 1 FROM authenticators WHERE user_id = users.id) FROM users WHERE id = ?", userID).Scan(&role, &isOn)
	if readError != nil {
		return false, fmt.Errorf("looking for the missing steps: %w", readError)
	}
	return isOn || isSecondFactorRequired(role), nil
}

// openStep returns the step that an unfinished sign-in of the user is at.
func openStep(ctx context.Context, querier rowQuerier, userID string) (StepName, error) {
	isOn, readError := hasSecondFactor(ctx, querier, userID)
	if readError != nil {
		return "", readError
	}
	if isOn {
		return StepCode, nil
	}
	return StepSetup, nil
}

// beginUnfinishedSignIn stores an unfinished sign-in of the user, for whom a step is
// missing, in the transaction that has found their password right, and deletes every one
// that has run out. A setup of the second factor begins with it if that is the step. It
// audits nothing: that is for the caller.
func (store *Store) beginUnfinishedSignIn(ctx context.Context, transaction *sql.Tx, user User) (*StartedSignIn, error) {
	now := store.now()
	// Also one from the future: the clock was set back, and it could last for long.
	_, deleteError := transaction.ExecContext(ctx, `
		DELETE FROM unfinished_sign_ins WHERE created_at <= ? OR created_at > ?
			OR created_at <= ? AND user_id IN (SELECT user_id FROM authenticators)`,
		now.Add(-UnfinishedSignInMaximumAge).UnixMilli(), now.UnixMilli(), now.Add(-stepTimes[StepCode]).UnixMilli())
	if deleteError != nil {
		return nil, fmt.Errorf("deleting the sign-ins that have run out: %w", deleteError)
	}
	step, readError := openStep(ctx, transaction, user.ID)
	if readError != nil {
		return nil, readError
	}
	signIn := &StartedSignIn{
		UnfinishedSignIn: UnfinishedSignIn{ID: strings.ToLower(rand.Text()), User: user, step: step, startedAt: now}, Token: newToken(),
	}
	hash := hashToken(signIn.Token)
	_, insertError := transaction.ExecContext(ctx, "INSERT INTO unfinished_sign_ins (id, token_hash, user_id, created_at) VALUES (?, ?, ?, ?)",
		signIn.ID, hash[:], user.ID, now.UnixMilli())
	if insertError != nil {
		return nil, fmt.Errorf("storing an unfinished sign-in: %w", insertError)
	}
	if step == StepSetup {
		if setupError := store.storeSetup(ctx, transaction, setupOwner{signInID: signIn.ID}, user.ID, now); setupError != nil {
			return nil, setupError
		}
	}
	return signIn, nil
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
		WHERE unfinished_sign_ins.token_hash = ? AND unfinished_sign_ins.created_at <= ?`, hash[:], now.UnixMilli()).
		Scan(&signIn.ID, &createdAt, &signIn.User.ID, &signIn.User.Username, &signIn.User.Role)
	if errors.Is(readError, sql.ErrNoRows) {
		return UnfinishedSignIn{}, ErrNoUnfinishedSignIn
	}
	if readError != nil {
		return UnfinishedSignIn{}, fmt.Errorf("reading an unfinished sign-in: %w", readError)
	}
	step, stepError := openStep(ctx, store.mainDatabase, signIn.User.ID)
	if stepError != nil {
		return UnfinishedSignIn{}, stepError
	}
	signIn.step, signIn.startedAt = step, time.UnixMilli(createdAt)
	if signIn.remainingTime(now) <= 0 {
		return UnfinishedSignIn{}, ErrNoUnfinishedSignIn
	}
	return signIn, nil
}

// remainingTime returns how long after now there still is time for the step. It's 0 or
// less once the sign-in has run out.
func (signIn UnfinishedSignIn) remainingTime(now time.Time) time.Duration {
	return signIn.startedAt.Add(stepTimes[signIn.step]).Sub(now)
}

// claimSignIn finds the unfinished sign-in still there and at the step that it was at as
// the request began, in the transaction that completes the step. It begins that with a
// write, so of calls at the same time each finds what the one before has left. It
// returns ErrNoUnfinishedSignIn or ErrOtherStep.
func (store *Store) claimSignIn(ctx context.Context, transaction *sql.Tx, signIn UnfinishedSignIn) error {
	now := store.now()
	updateResult, updateError := transaction.ExecContext(ctx, "UPDATE unfinished_sign_ins SET id = id WHERE id = ? AND created_at > ? AND created_at <= ?",
		signIn.ID, now.Add(-stepTimes[signIn.step]).UnixMilli(), now.UnixMilli())
	if claimError := changedOne(updateResult, updateError, "looking for the unfinished sign-in", ErrNoUnfinishedSignIn); claimError != nil {
		return claimError
	}
	step, readError := openStep(ctx, transaction, signIn.User.ID)
	if readError != nil {
		return readError
	}
	if step != signIn.step {
		return ErrOtherStep
	}
	return nil
}

// Step returns the step that the unfinished sign-in is at, for a request from
// sourceIP, whose address may have to wait too. A wait that an allowance of the address
// skips isn't one.
func (store *Store) Step(ctx context.Context, signIn UnfinishedSignIn, sourceIP string) (SignInStep, error) {
	step := SignInStep{Name: signIn.step, User: signIn.User, Remaining: max(0, signIn.remainingTime(store.now()))}
	addressKeys := []limitedKey{store.limits.address(sourceIP)}
	// The first code of a new authenticator doesn't wait for the user's wrong ones.
	wait := WaitError{Remaining: store.limits.longestWait(addressKeys)}
	if signIn.step == StepCode {
		var waitReadError error
		if wait, waitReadError = store.codeWait(ctx, signIn.User.ID, addressKeys); waitReadError != nil {
			return SignInStep{}, waitReadError
		}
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
// ErrNoUnfinishedSignIn if the sign-in has ended in the meantime, and ErrOtherStep if its
// step isn't StepCode. A code whose sign-in moves on while it's being checked gets that
// too, but is counted and audited like a wrong one. Of calls at the same time only one
// succeeds.
func (store *Store) EnterCode(ctx context.Context, unfinished UnfinishedSignIn, code Code, replacedSessionID, sourceIP string) (CodeSignIn, error) {
	if unfinished.step != StepCode {
		return CodeSignIn{}, ErrOtherStep
	}
	user := unfinished.User
	signIn := CodeSignIn{UsedKind: code.kind}
	attemptError := store.runCodeAttempt(ctx, codeAttempt{
		user: user, code: code, sourceIP: sourceIP, isSignIn: true,
		failureEntry:   unfinished.auditEntry(signInFailedAction, audit.ResultFailure, sourceIP),
		failureMessage: "a sign-in failed at the code",
		claim:          func(transaction *sql.Tx) error { return store.claimSignIn(ctx, transaction, unfinished) },
		complete: func(transaction *sql.Tx, hasSkippedWait bool) error {
			if _, deleteError := transaction.ExecContext(ctx, "DELETE FROM unfinished_sign_ins WHERE id = ?", unfinished.ID); deleteError != nil {
				return fmt.Errorf("ending the unfinished sign-in: %w", deleteError)
			}
			var countError error
			if signIn.RecoveryCodesLeft, countError = countRecoveryCodes(ctx, transaction, user.ID); countError != nil {
				return countError
			}
			details := map[string]any{unfinishedSignInDetail: unfinished.ID, codeDetail: string(code.kind)}
			if hasSkippedWait {
				details[waitSkippedDetail] = true
			}
			var completedEntry audit.Entry
			var beginError error
			if signIn.SignIn, completedEntry, beginError = store.beginSession(ctx, transaction, user, replacedSessionID, sourceIP, details); beginError != nil {
				return beginError
			}
			return store.auditLog.Append(ctx, completedEntry)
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

// StartOver ends the unfinished sign-in: its token leads to nothing from then on, and the
// secret of an authenticator that it was setting up is deleted.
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
