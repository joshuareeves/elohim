package accounts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// codeAcceptedAction is the action of the audit entry for a right code that another step
// follows.
const codeAcceptedAction = "sign_in.code_accepted"

// sameAsTemporaryDetail is what is wrong with a new password that is the temporary one.
const sameAsTemporaryDetail = "Must be different from the temporary password."

// StepResult is what completing a step of signing in gives: either a session, or the
// same unfinished sign-in at its next step.
type StepResult struct {
	// SignIn is the zero one if another step follows.
	SignIn
	// Next is the sign-in at that step, or nil if none follows.
	Next *UnfinishedSignIn
	// UsedKind is the kind of the code that the sign-in was given, at whichever of its
	// steps, or "" if it needed none.
	UsedKind CodeKind
	// RecoveryCodesLeft is how many recovery codes the user still has.
	RecoveryCodesLeft int
}

// EnterCode completes the step StepCode of the unfinished sign-in with a code of its
// user. If no other step follows, that begins the session, and ends the one with
// replacedSessionID, the one that the request came with, unless that is "".
//
// It returns ErrWrongCode for a wrong or a used code, which is audited, and a
// *WaitError if the user's codes or the address have to wait, which isn't. An
// allowance for the address (AllowSignIns) skips both waits. It returns
// ErrNoUnfinishedSignIn if the sign-in has ended in the meantime, and ErrOtherStep if its
// step isn't StepCode. A code whose sign-in moves on while it's being checked gets that
// too, but is counted and audited like a wrong one. Of calls at the same time only one
// succeeds.
func (store *Store) EnterCode(ctx context.Context, unfinished UnfinishedSignIn, code Code, replacedSessionID, sourceIP string) (StepResult, error) {
	if unfinished.step != StepCode {
		return StepResult{}, ErrOtherStep
	}
	var result StepResult
	attemptError := store.runCodeAttempt(ctx, codeAttempt{
		user: unfinished.User, code: code, sourceIP: sourceIP, isSignIn: true,
		failureEntry:   unfinished.auditEntry(signInFailedAction, audit.ResultFailure, sourceIP),
		failureMessage: "a sign-in failed at the code",
		claim:          func(transaction *sql.Tx) error { return store.claimSignIn(ctx, transaction, unfinished) },
		complete: func(transaction *sql.Tx, hasSkippedWait bool) error {
			unfinished.givenCode = code.kind
			var completedEntry audit.Entry
			var followError error
			if result, completedEntry, followError = store.followStep(ctx, transaction, unfinished, replacedSessionID, sourceIP); followError != nil {
				return followError
			}
			if result.Next != nil {
				completedEntry = unfinished.auditEntry(codeAcceptedAction, audit.ResultSuccess, sourceIP)
				completedEntry.Details[codeDetail] = string(code.kind)
			}
			if hasSkippedWait {
				completedEntry.Details[waitSkippedDetail] = true
			}
			return store.auditLog.Append(ctx, completedEntry)
		},
	})
	if errors.Is(attemptError, ErrSecondFactorOff) {
		return StepResult{}, ErrNoUnfinishedSignIn // it ended when the second factor was turned off
	}
	if attemptError != nil {
		return StepResult{}, attemptError
	}
	store.reportBegun(result, replacedSessionID)
	return result, nil
}

// ChooseNewPassword completes the step StepNewPassword of the unfinished sign-in: it
// replaces the temporary password that the sign-in began with, and ends the user's other
// unfinished sign-ins. If no other step follows, that begins the session, and ends the
// one with replacedSessionID, the one that the request came with, unless that is "".
//
// It returns ErrOtherStep if the sign-in's step isn't StepNewPassword, before it looks at
// the password, and an *InvalidInputError for one that breaks the rules or is the
// temporary one again. Neither is counted or audited: nothing is guessed here. It returns
// ErrHashingBusy as SignIn does, and also while another new password of the user is being
// hashed, and ErrNoUnfinishedSignIn if the sign-in has ended in the meantime. Of calls at
// the same time, for whichever sign-ins of the user, only one succeeds.
func (store *Store) ChooseNewPassword(
	ctx context.Context, unfinished UnfinishedSignIn, newPassword, replacedSessionID, sourceIP string,
) (StepResult, error) {
	if unfinished.step != StepNewPassword {
		return StepResult{}, ErrOtherStep
	}
	if detail := checkPassword(newPassword); detail != "" {
		return StepResult{}, &InvalidInputError{PasswordDetail: detail}
	}
	user := unfinished.User
	newHash, isTemporaryAgain, hashError := store.hashChosenPassword(ctx, user, newPassword)
	if hashError != nil {
		return StepResult{}, hashError
	}
	var result StepResult
	chooseError := database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
		// Whatever replaces the password ends the sign-in or moves it on. So once this
		// succeeds, the password was compared with the temporary one, and that tells
		// nobody anything about another one.
		if claimError := store.claimSignIn(ctx, transaction, unfinished); claimError != nil {
			return claimError
		}
		if isTemporaryAgain {
			return &InvalidInputError{PasswordDetail: sameAsTemporaryDetail}
		}
		if storeError := storePassword(ctx, transaction, user.ID, newHash); storeError != nil {
			return storeError
		}
		// There are no sessions to end: a temporary password leads to none, and
		// ResetPassword ended the ones before it.
		if _, deleteError := transaction.ExecContext(ctx, "DELETE FROM unfinished_sign_ins WHERE user_id = ? AND id <> ?", user.ID, unfinished.ID); deleteError != nil {
			return fmt.Errorf("ending the user's other unfinished sign-ins: %w", deleteError)
		}
		unfinished.passwordKind = PasswordNew
		var completedEntry audit.Entry
		var followError error
		if result, completedEntry, followError = store.followStep(ctx, transaction, unfinished, replacedSessionID, sourceIP); followError != nil {
			return followError
		}
		if result.Next != nil {
			return store.auditLog.Append(ctx, unfinished.auditEntry(passwordChangedAction, audit.ResultSuccess, sourceIP))
		}
		changedEntry := userEntry(result.Session, passwordChangedAction, sourceIP)
		changedEntry.Details = map[string]any{unfinishedSignInDetail: unfinished.ID}
		return store.auditLog.AppendAll(ctx, []audit.Entry{changedEntry, completedEntry})
	})
	if chooseError != nil {
		return StepResult{}, fmt.Errorf("choosing a new password: %w", chooseError)
	}
	store.reportBegun(result, replacedSessionID)
	return result, nil
}

// hashChosenPassword returns the hash to store for the new password of a user, or
// isCurrentAgain if it's the one that they have. Of each user it hashes one at a time, and
// returns ErrHashingBusy for any other: with no count and no wait at this step, somebody
// with a temporary password could otherwise keep the queue full, and everybody from
// signing in.
func (store *Store) hashChosenPassword(ctx context.Context, user User, newPassword string) (hash passwordHash, isCurrentAgain bool, hashError error) {
	store.choosingMutex.Lock()
	_, isChoosing := store.choosingUserIDs[user.ID]
	store.choosingUserIDs[user.ID] = struct{}{}
	store.choosingMutex.Unlock()
	if isChoosing {
		return passwordHash{}, false, ErrHashingBusy
	}
	defer func() {
		store.choosingMutex.Lock()
		defer store.choosingMutex.Unlock()
		delete(store.choosingUserIDs, user.ID)
	}()
	_, currentHash, readError := store.userWithHash(ctx, user.Username)
	if readError != nil {
		return passwordHash{}, false, readError
	}
	queueError := store.hashing.run(ctx, func() {
		if isCurrentAgain = currentHash.isOf(newPassword); !isCurrentAgain {
			hash = newPasswordHash(newPassword)
		}
	})
	return hash, isCurrentAgain, queueError
}

// followStep takes a sign-in on from the step that was just finished: to its next step, or
// to a session of its user if no step is missing any more. Call it in the transaction that
// has claimed the sign-in and done that step. unfinished carries the step's outcome
// (givenCode, passwordKind), which followStep stores when another step follows. For a
// session it returns the audit entry too, which the caller has to append, before it calls
// reportBegun. For a next step completedEntry is the zero one: the caller audits the step
// that was done.
func (store *Store) followStep(
	ctx context.Context, transaction *sql.Tx, unfinished UnfinishedSignIn, replacedSessionID, sourceIP string,
) (result StepResult, completedEntry audit.Entry, followError error) {
	result.UsedKind = unfinished.givenCode
	if result.RecoveryCodesLeft, followError = countRecoveryCodes(ctx, transaction, unfinished.User.ID); followError != nil {
		return StepResult{}, audit.Entry{}, followError
	}
	nextStep, readError := missingStep(ctx, transaction, unfinished.User.ID, unfinished.givenCode)
	if readError != nil {
		return StepResult{}, audit.Entry{}, readError
	}
	if nextStep != "" {
		unfinished.step = nextStep
		_, updateError := transaction.ExecContext(ctx, "UPDATE unfinished_sign_ins SET code_kind = ?, has_new_password = ? WHERE id = ?",
			string(unfinished.givenCode), unfinished.passwordKind == PasswordNew, unfinished.ID)
		if updateError != nil {
			return StepResult{}, audit.Entry{}, fmt.Errorf("storing the next step of a sign-in: %w", updateError)
		}
		if beginError := store.beginStep(ctx, transaction, unfinished); beginError != nil {
			return StepResult{}, audit.Entry{}, beginError
		}
		result.Next = &unfinished
		return result, audit.Entry{}, nil
	}
	if _, deleteError := transaction.ExecContext(ctx, "DELETE FROM unfinished_sign_ins WHERE id = ?", unfinished.ID); deleteError != nil {
		return StepResult{}, audit.Entry{}, fmt.Errorf("ending the unfinished sign-in: %w", deleteError)
	}
	details := map[string]any{unfinishedSignInDetail: unfinished.ID}
	if unfinished.givenCode != "" {
		details[codeDetail] = string(unfinished.givenCode)
	}
	result.SignIn, completedEntry, followError = store.beginSession(ctx, transaction, unfinished.User, replacedSessionID, sourceIP, details)
	return result, completedEntry, followError
}

// reportBegun reports that the session with replacedSessionID has ended, if the result
// is a session, which has replaced it.
func (store *Store) reportBegun(result StepResult, replacedSessionID string) {
	if result.Next == nil {
		store.reportReplaced(replacedSessionID)
	}
}
