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
	// StepNewPassword is choosing a password in place of a temporary one
	// (ChooseNewPassword).
	StepNewPassword StepName = "newPassword"
	// StepSetup is setting up the second factor, for a user who has none and whose role
	// needs one (SignInSetup, ConfirmSignInSetup).
	StepSetup StepName = "setup"
)

// stepTimes has how long after the password there is time for each step.
var stepTimes = map[StepName]time.Duration{
	StepCode: 5 * time.Minute, StepNewPassword: UnfinishedSignInMaximumAge, StepSetup: UnfinishedSignInMaximumAge,
}

// PasswordKind is what the password that a sign-in began with is worth by now.
type PasswordKind string

const (
	// PasswordTemporary is one that ResetPassword made and that is to be replaced.
	PasswordTemporary PasswordKind = "temporary"
	// PasswordNew is one that this sign-in has put in place of a temporary one.
	PasswordNew PasswordKind = "new"
)

// ErrNoUnfinishedSignIn is returned for a token that no unfinished sign-in has, or one
// whose sign-in has ended: it ran out, was completed or started over, or the user's
// password or second factor was changed or reset.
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
	// step is the one it's at. It's "" if none is missing, which only a change of the
	// user's role from outside leaves behind: the sign-in leads nowhere then.
	step StepName
	// givenCode is the kind of the code that was given, or "" while none was.
	givenCode CodeKind
	// passwordKind is "" for a password that is neither temporary nor new.
	passwordKind PasswordKind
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
	// PasswordKind says with which password to start again, once the time is over. It's
	// "" for the one that the user has had all along.
	PasswordKind PasswordKind
	// Wait is how long a code has to wait, and why. Its Remaining is 0 if one can be
	// entered now.
	Wait WaitError
}

// missingStep returns the next step between the user's right password and a session, or ""
// if there is none. It goes by what is stored of the user, and by the kind of the code
// that their sign-in was given, or "". To act on it, ask in the transaction that does,
// once that has written.
func missingStep(ctx context.Context, querier rowQuerier, userID string, givenCode CodeKind) (StepName, error) {
	var role Role
	var isOn, isPasswordTemporary bool
	readError := querier.QueryRowContext(ctx, `
		SELECT role, temporary_password_at IS NOT NULL, EXISTS (SELECT 1 FROM authenticators WHERE user_id = users.id)
		FROM users WHERE id = ?`, userID).Scan(&role, &isPasswordTemporary, &isOn)
	if readError != nil {
		return "", fmt.Errorf("looking for the missing step: %w", readError)
	}
	switch {
	case isOn && givenCode == "":
		// Before the new password: otherwise the temporary one alone could set it.
		return StepCode, nil
	case isPasswordTemporary:
		return StepNewPassword, nil
	case !isOn && isSecondFactorRequired(role):
		return StepSetup, nil
	default:
		return "", nil
	}
}

// beginUnfinishedSignIn stores an unfinished sign-in of the user, at step, which is the
// missing one, in the transaction that has found their password right, and deletes every
// one that has run out. A setup of the second factor begins with it if that is the step.
// It audits nothing: that is for the caller.
func (store *Store) beginUnfinishedSignIn(ctx context.Context, transaction *sql.Tx, user User, step StepName) (*StartedSignIn, error) {
	now := store.now()
	// Also one from the future: the clock was set back, and it could last for long.
	_, deleteError := transaction.ExecContext(ctx, `
		DELETE FROM unfinished_sign_ins WHERE created_at <= ? OR created_at > ?
			OR created_at <= ? AND code_kind = '' AND user_id IN (SELECT user_id FROM authenticators)`,
		now.Add(-UnfinishedSignInMaximumAge).UnixMilli(), now.UnixMilli(), now.Add(-stepTimes[StepCode]).UnixMilli())
	if deleteError != nil {
		return nil, fmt.Errorf("deleting the sign-ins that have run out: %w", deleteError)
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
	if setupError := store.beginStep(ctx, transaction, signIn.UnfinishedSignIn); setupError != nil {
		return nil, setupError
	}
	return signIn, nil
}

// beginStep stores what the step that the sign-in has just come to needs: for StepSetup
// an authenticator to set up, which runs out with the sign-in.
func (store *Store) beginStep(ctx context.Context, transaction *sql.Tx, signIn UnfinishedSignIn) error {
	if signIn.step != StepSetup {
		return nil
	}
	return store.storeSetup(ctx, transaction, setupOwner{signInID: signIn.ID}, signIn.User.ID, signIn.startedAt)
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
	var hasNewPassword, isPasswordTemporary bool
	// As for a session's token, the time to find a hash gives nothing away.
	readError := store.mainDatabase.QueryRowContext(ctx, `
		SELECT unfinished_sign_ins.id, unfinished_sign_ins.created_at, unfinished_sign_ins.code_kind, unfinished_sign_ins.has_new_password,
			users.id, users.username, users.role, users.temporary_password_at IS NOT NULL
		FROM unfinished_sign_ins JOIN users ON users.id = unfinished_sign_ins.user_id
		WHERE unfinished_sign_ins.token_hash = ? AND unfinished_sign_ins.created_at <= ?`, hash[:], now.UnixMilli()).
		Scan(&signIn.ID, &createdAt, &signIn.givenCode, &hasNewPassword, &signIn.User.ID, &signIn.User.Username, &signIn.User.Role, &isPasswordTemporary)
	if errors.Is(readError, sql.ErrNoRows) {
		return UnfinishedSignIn{}, ErrNoUnfinishedSignIn
	}
	if readError != nil {
		return UnfinishedSignIn{}, fmt.Errorf("reading an unfinished sign-in: %w", readError)
	}
	switch {
	case isPasswordTemporary:
		signIn.passwordKind = PasswordTemporary
	case hasNewPassword:
		signIn.passwordKind = PasswordNew
	}
	step, stepError := missingStep(ctx, store.mainDatabase, signIn.User.ID, signIn.givenCode)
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
	var givenCode CodeKind
	claimError := transaction.QueryRowContext(ctx,
		"UPDATE unfinished_sign_ins SET id = id WHERE id = ? AND created_at > ? AND created_at <= ? RETURNING code_kind",
		signIn.ID, now.Add(-stepTimes[signIn.step]).UnixMilli(), now.UnixMilli()).Scan(&givenCode)
	if errors.Is(claimError, sql.ErrNoRows) {
		return ErrNoUnfinishedSignIn
	}
	if claimError != nil {
		return fmt.Errorf("looking for the unfinished sign-in: %w", claimError)
	}
	step, readError := missingStep(ctx, transaction, signIn.User.ID, givenCode)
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
// skips isn't one. StepNewPassword has none.
func (store *Store) Step(ctx context.Context, signIn UnfinishedSignIn, sourceIP string) (SignInStep, error) {
	step := SignInStep{
		Name: signIn.step, User: signIn.User, Remaining: max(0, signIn.remainingTime(store.now())), PasswordKind: signIn.passwordKind,
	}
	if signIn.step == StepNewPassword {
		return step, nil // nothing is guessed there
	}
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
