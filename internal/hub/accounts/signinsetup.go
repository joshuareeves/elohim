package accounts

import (
	"context"
	"database/sql"
	"errors"

	"elohim/internal/hub/audit"
)

// SignInSetup returns the authenticator that the unfinished sign-in is setting up, as
// often as it's asked for, for a user who has to have a second factor and has none. It
// belongs to this sign-in only, and ends with it.
//
// It returns ErrOtherStep if the sign-in's step isn't StepSetup, and
// ErrNoUnfinishedSignIn if it has ended in the meantime.
func (store *Store) SignInSetup(ctx context.Context, unfinished UnfinishedSignIn) (AuthenticatorSetup, error) {
	if unfinished.step != StepSetup {
		return AuthenticatorSetup{}, ErrOtherStep
	}
	setup, readError := store.shownSetup(ctx, setupOwner{signInID: unfinished.ID}, unfinished.User)
	if errors.Is(readError, ErrNoAuthenticatorSetup) {
		return AuthenticatorSetup{}, ErrNoUnfinishedSignIn
	}
	return setup, readError
}

// SetupSignIn is a session that has just begun with setting up the second factor.
type SetupSignIn struct {
	SignIn
	// RecoveryCodes are the user's, to be shown to them: they can't be read again.
	RecoveryCodes []string
}

// ConfirmSignInSetup completes the unfinished sign-in with the first code of the
// authenticator that it is setting up (SignInSetup). That turns the user's second factor
// on, begins the session, and ends the one with replacedSessionID, the one that the
// request came with, unless that is "". The user's other unfinished sign-ins end, and
// with them the authenticators that those were setting up.
//
// It returns ErrWrongCode for a wrong code, which is audited and counts for the address
// and its allowance, but not towards the user's wrong codes: the secret is on the
// screen. It returns a *WaitError only for the address, which an allowance skips. It
// returns ErrOtherStep if the sign-in's step isn't StepSetup, and ErrNoUnfinishedSignIn
// if it has ended in the meantime. A code whose sign-in moves on while it's being checked
// gets ErrOtherStep too, but is counted and audited like a wrong one. Of calls at the same
// time, for whichever sign-ins of the user, only one succeeds.
func (store *Store) ConfirmSignInSetup(ctx context.Context, unfinished UnfinishedSignIn, code Code, replacedSessionID, sourceIP string) (SetupSignIn, error) {
	if unfinished.step != StepSetup {
		return SetupSignIn{}, ErrOtherStep
	}
	setup, readError := store.storedSetup(ctx, setupOwner{signInID: unfinished.ID})
	if errors.Is(readError, ErrNoAuthenticatorSetup) {
		return SetupSignIn{}, ErrNoUnfinishedSignIn
	}
	if readError != nil {
		return SetupSignIn{}, readError
	}
	user := unfinished.User
	var signIn SetupSignIn
	var endedSessionIDs []string
	attemptError := store.runCodeAttempt(ctx, codeAttempt{
		user: user, code: code, sourceIP: sourceIP, isSignIn: true, setup: &setup,
		failureEntry:   unfinished.auditEntry(firstCodeRefusedAction, audit.ResultFailure, sourceIP),
		failureMessage: "a sign-in failed at the first code of an authenticator",
		claim:          func(transaction *sql.Tx) error { return store.claimSignIn(ctx, transaction, unfinished) },
		complete: func(transaction *sql.Tx, hasSkippedWait bool) error {
			details := map[string]any{unfinishedSignInDetail: unfinished.ID, codeDetail: string(code.kind)}
			if hasSkippedWait {
				details[waitSkippedDetail] = true
			}
			var completedEntry audit.Entry
			var changeError error
			if signIn.SignIn, completedEntry, changeError = store.beginSession(ctx, transaction, user, replacedSessionID, sourceIP, details); changeError != nil {
				return changeError
			}
			if signIn.RecoveryCodes, changeError = replaceRecoveryCodes(ctx, transaction, user.ID); changeError != nil {
				return changeError
			}
			if endedSessionIDs, changeError = endOtherSignIns(ctx, transaction, signIn.Session); changeError != nil {
				return changeError
			}
			turnedOnEntry := userEntry(signIn.Session, secondFactorOnAction, sourceIP)
			turnedOnEntry.Details = map[string]any{unfinishedSignInDetail: unfinished.ID}
			return store.auditLog.AppendAll(ctx, []audit.Entry{turnedOnEntry, completedEntry})
		},
	})
	if attemptError != nil {
		return SetupSignIn{}, attemptError
	}
	store.reportReplaced(replacedSessionID)
	store.reportEnded(endedSessionIDs)
	return signIn, nil
}
