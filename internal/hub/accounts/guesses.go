package accounts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

const (
	// guessesUntilWait is how many wrong codes in a row make a user's codes wait.
	guessesUntilWait = 5
	// firstCodeWait is how long that wait is. Each wrong code after it doubles the
	// next one, up to longestCodeWait.
	firstCodeWait   = time.Minute
	longestCodeWait = time.Hour
)

// codeWaitStartedAction is the action of the audit entry for a wait that wrong codes
// cause.
const codeWaitStartedAction = "code.wait_started"

// The details of the audit entries for codes.
const (
	// codeDetail is which kind of code it was, never the code.
	codeDetail = "code"
	// unfinishedSignInDetail is the ID of the unfinished sign-in that an entry
	// belongs to.
	unfinishedSignInDetail = "unfinishedSignIn"
	// signInEndedDetail, sessionEndedDetail and signInMovedOnDetail are on the entry for
	// a right code that failed only because its unfinished sign-in or its session had just
	// ended, or the sign-in had just moved on to another step, so that nobody takes it for
	// a wrong one.
	signInEndedDetail   = "signInEnded"
	sessionEndedDetail  = "sessionEnded"
	signInMovedOnDetail = "signInMovedOn"
)

// ErrWrongCode is returned for a code that isn't one of the user's, was used already,
// or is older than the last one used. Which of them isn't said.
var ErrWrongCode = errors.New("the code is wrong or was used already")

// codeAttempt is an attempt to do something that takes a code of a user's second
// factor.
type codeAttempt struct {
	user     User
	code     Code
	sourceIP string
	// isSignIn says that the attempt is to sign in: then the address's limit applies
	// too, and an allowance skips the waits.
	isSignIn bool
	// setup is the user's new authenticator, if the code is to be the first one from it,
	// and otherwise nil. Its secret is on the user's screen, so wrong codes count only for
	// the address, and the user's count doesn't make it wait.
	setup *storedSetup
	// failureEntry is the audit entry for a wrong code, and failureMessage what the
	// log says then.
	failureEntry   audit.Entry
	failureMessage string
	// claim takes what the attempt needs before the code is used up, in the transaction
	// of complete, which it begins with a write. If that has ended, it returns
	// ErrNoUnfinishedSignIn or ErrNoSession.
	claim func(transaction *sql.Tx) error
	// complete does what the code was needed for, once it's right and can't be used
	// again. It audits that itself.
	complete func(transaction *sql.Tx, hasSkippedWait bool) error
}

// countedGuess is a codeAttempt that counts as a wrong code already.
type countedGuess struct {
	// addressAttempt is its count for the address.
	addressAttempt *countedAttempt
	// allowanceID is the allowance that it counts for too, or "".
	allowanceID string
	// skippedKeys has the address if that would have had to wait without the
	// allowance. As at the password, it counts there only once it's wrong.
	skippedKeys []limitedKey
	// hasSkippedWait says that it had to wait without the allowance, for the address
	// or for the user's codes.
	hasSkippedWait bool
	// startedWait is the wait for the user's codes that begins with it, or 0.
	startedWait time.Duration
}

// runCodeAttempt checks the code and completes the attempt, or records its failure
// and returns ErrWrongCode. It returns a *WaitError, and neither counts the attempt
// nor reads the authenticator's secret, if the user's codes have to wait, or at a
// sign-in the address. The secret of a setup is the exception: the caller has read it
// already. A right code clears the user's count, and doesn't count for the address or an
// allowance.
//
// Whatever else keeps the attempt from completing is recorded as a failure too,
// also with a right code: it stays counted, and each guess has an entry. If that
// can't be written, the error is only that of the audit log.
func (store *Store) runCodeAttempt(ctx context.Context, attempt codeAttempt) error {
	var current authenticator
	if attempt.setup == nil {
		var readError error
		if current, readError = store.authenticator(ctx, attempt.user.ID); readError != nil {
			return readError
		}
	}
	guess, countError := store.countGuess(ctx, attempt)
	if countError != nil {
		return countError
	}
	isRight, completeError := store.completeCodeAttempt(ctx, attempt, current, guess.hasSkippedWait)
	if completeError == nil {
		guess.addressAttempt.takeBack()
		// The allowance has ended if a session began. If another step follows, it goes on.
		store.takeBackAllowance(ctx, guess.allowanceID, attempt.sourceIP)
		return nil
	}
	if auditError := store.recordWrongCode(ctx, attempt, guess, isRight, completeError); auditError != nil {
		return unauditedError(completeError, auditError)
	}
	return completeError
}

// completeCodeAttempt completes the attempt if its code is right, and otherwise
// returns ErrWrongCode. isRight says whether the code was right when it was looked at,
// also if something else then kept the attempt from completing.
func (store *Store) completeCodeAttempt(
	ctx context.Context, attempt codeAttempt, current authenticator, hasSkippedWait bool,
) (isRight bool, completeError error) {
	use, isRight, checkError := store.checkCode(ctx, attempt, current)
	if checkError != nil {
		return false, checkError
	}
	return isRight, database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
		if claimError := attempt.claim(transaction); claimError != nil {
			return claimError
		}
		if useError := use(transaction); useError != nil {
			return useError
		}
		if clearError := clearGuesses(ctx, transaction, attempt.user.ID); clearError != nil {
			return clearError
		}
		return attempt.complete(transaction, hasSkippedWait)
	})
}

// checkCode returns what uses the attempt's code up, and whether the code is right by
// now. use gives ErrWrongCode if another attempt has used it up, and for a recovery
// code also if it's wrong; checkCode itself does for a wrong code of the authenticator.
// For the first code of a new one, use makes that the user's, and checkCode gives
// ErrWrongCode for any other code, also for a recovery code of the user.
func (store *Store) checkCode(
	ctx context.Context, attempt codeAttempt, current authenticator,
) (use func(transaction *sql.Tx) error, isRight bool, checkError error) {
	if setup := attempt.setup; setup != nil {
		step, isRight, matchError := matchingStep(setup.secret, attempt.code, 0, store.now())
		if matchError != nil {
			return nil, false, matchError
		}
		if !isRight {
			return nil, false, ErrWrongCode
		}
		return func(transaction *sql.Tx) error {
			_, storeError := storeAuthenticator(ctx, transaction, attempt.user.ID, setup.secretName, step)
			return storeError
		}, true, nil
	}
	if attempt.code.kind == CodeFromRecovery {
		// Only for the audit entry: use decides.
		readError := store.mainDatabase.QueryRowContext(ctx,
			"SELECT EXISTS (SELECT 1 FROM recovery_codes WHERE user_id = ? AND code_hash = ?)", attempt.user.ID, attempt.code.hash()).Scan(&isRight)
		if readError != nil {
			return nil, false, fmt.Errorf("looking for a recovery code: %w", readError)
		}
		return func(transaction *sql.Tx) error {
			// As for a session's token, the time to find a hash gives nothing away.
			deleteResult, deleteError := transaction.ExecContext(ctx,
				"DELETE FROM recovery_codes WHERE user_id = ? AND code_hash = ?", attempt.user.ID, attempt.code.hash())
			return changedOne(deleteResult, deleteError, "using a recovery code", ErrWrongCode)
		}, isRight, nil
	}
	secret, readError := store.keyVault.Get(ctx, current.secretName)
	if errors.Is(readError, vault.ErrNotFound) {
		return nil, false, ErrWrongCode // the authenticator was replaced since it was read
	}
	if readError != nil {
		return nil, false, fmt.Errorf("reading the authenticator's secret: %w", readError)
	}
	step, isRight, matchError := matchingStep(secret, attempt.code, current.lastUsedStep, store.now())
	if matchError != nil {
		return nil, false, matchError
	}
	if !isRight {
		return nil, false, ErrWrongCode
	}
	return func(transaction *sql.Tx) error { return current.useStep(ctx, transaction, attempt.user.ID, step) }, true, nil
}

// countGuess counts the attempt as a wrong code of the user, and for its address,
// before anyone knows whether it's right, so that guesses sent at once can't get past
// a limit together. It returns a *WaitError, and counts nothing, if there's a wait
// that no allowance skips.
func (store *Store) countGuess(ctx context.Context, attempt codeAttempt) (countedGuess, error) {
	addressKeys := []limitedKey{store.limits.address(attempt.sourceIP)}
	// On the account page the address only counts the guess and never makes it wait.
	limitingKeys, otherKeys, allowanceID := []limitedKey(nil), addressKeys, ""
	if attempt.isSignIn {
		var allowanceError error
		if allowanceID, allowanceError = store.useAllowance(ctx, attempt.sourceIP); allowanceError != nil {
			return countedGuess{}, allowanceError
		}
		limitingKeys, otherKeys = addressKeys, nil
	}
	if allowanceID == "" && attempt.setup == nil {
		// Normally only a look, so that nobody who asks during a wait keeps others from
		// writing. After the clock was set back the first one writes (remainingCodeWait).
		wait, readError := store.codeWait(ctx, attempt.user.ID, limitingKeys)
		if readError != nil {
			return countedGuess{}, readError
		}
		if wait.Remaining > 0 {
			return countedGuess{}, &wait
		}
	}
	guess := countedGuess{allowanceID: allowanceID}
	addressAttempt, addressWaitError := store.limits.begin(limitingKeys, otherKeys...)
	if addressWaitError != nil {
		if allowanceID == "" {
			return countedGuess{}, addressWaitError
		}
		addressAttempt = &countedAttempt{limits: store.limits}
		guess.skippedKeys, guess.hasSkippedWait = addressKeys, true
	}
	guess.addressAttempt = addressAttempt
	if attempt.setup != nil {
		return guess, nil
	}
	// Also for a client that has gone, or it could make a wait begin without a trace.
	countingContext := context.WithoutCancel(ctx)
	startedWait, isWaiting, countError := store.addGuess(countingContext, attempt.user.ID, false)
	if countError == nil && isWaiting && allowanceID != "" {
		guess.hasSkippedWait = true
		startedWait, isWaiting, countError = store.addGuess(countingContext, attempt.user.ID, true)
	}
	if countError != nil {
		addressAttempt.takeBack()
		store.takeBackAllowance(ctx, allowanceID, attempt.sourceIP)
		return countedGuess{}, countError
	}
	if isWaiting {
		// Others have guessed since the look above.
		addressAttempt.takeBack()
		remaining, readError := store.remainingCodeWait(ctx, attempt.user.ID)
		if readError != nil {
			return countedGuess{}, readError
		}
		// It's over if a right code has just ended it. Trying again then succeeds.
		return countedGuess{}, &WaitError{Remaining: max(remaining, time.Second), IsForCodes: true}
	}
	guess.startedWait = startedWait
	return guess, nil
}

// addGuess counts a guess at the user's codes and returns the wait that begins with
// it, or 0. It counts nothing if there's a wait already, unless isSkippingWait. The
// check and the count are one statement, so of guesses sent at once only as many get
// through as may.
func (store *Store) addGuess(ctx context.Context, userID string, isSkippingWait bool) (startedWait time.Duration, isWaiting bool, countError error) {
	var waitMilliseconds int64
	countError = store.mainDatabase.QueryRowContext(ctx, `
		INSERT INTO code_guesses (user_id, guess_count, last_guess_at, wait_milliseconds) VALUES (?, 1, ?, 0)
		ON CONFLICT (user_id) DO UPDATE SET guess_count = guess_count + 1, last_guess_at = excluded.last_guess_at,
			wait_milliseconds = CASE WHEN guess_count + 1 < ? THEN 0 ELSE min(max(2 * wait_milliseconds, ?), ?) END
		WHERE ? OR wait_milliseconds = 0 OR last_guess_at + wait_milliseconds <= excluded.last_guess_at
		RETURNING wait_milliseconds`,
		userID, store.now().UnixMilli(), guessesUntilWait, firstCodeWait.Milliseconds(), longestCodeWait.Milliseconds(), isSkippingWait).
		Scan(&waitMilliseconds)
	if errors.Is(countError, sql.ErrNoRows) {
		return 0, true, nil
	}
	if countError != nil {
		return 0, false, fmt.Errorf("counting a guess at a code: %w", countError)
	}
	return time.Duration(waitMilliseconds) * time.Millisecond, false, nil
}

// clearGuesses forgets the wrong codes of the user, who has just given a right one.
func clearGuesses(ctx context.Context, transaction *sql.Tx, userID string) error {
	if _, deleteError := transaction.ExecContext(ctx, "DELETE FROM code_guesses WHERE user_id = ?", userID); deleteError != nil {
		return fmt.Errorf("clearing the count of wrong codes: %w", deleteError)
	}
	return nil
}

// codeWait returns the longer one of the waits for the user's codes and for
// limitingKeys. Its Remaining is 0 if there is none. It counts nothing, and writes
// only what remainingCodeWait corrects.
func (store *Store) codeWait(ctx context.Context, userID string, limitingKeys []limitedKey) (WaitError, error) {
	remaining, readError := store.remainingCodeWait(ctx, userID)
	if readError != nil {
		return WaitError{}, readError
	}
	return WaitError{Remaining: max(remaining, store.limits.longestWait(limitingKeys)), IsForCodes: remaining > 0}, nil
}

// remainingCodeWait returns how long the user's codes still have to wait after wrong
// ones, or 0. It only reads, but for the first time after the hub's clock was set back:
// then it stores that the wait begins again now.
func (store *Store) remainingCodeWait(ctx context.Context, userID string) (time.Duration, error) {
	var lastGuessAt, waitMilliseconds int64
	readError := store.mainDatabase.QueryRowContext(ctx, "SELECT last_guess_at, wait_milliseconds FROM code_guesses WHERE user_id = ?", userID).
		Scan(&lastGuessAt, &waitMilliseconds)
	if errors.Is(readError, sql.ErrNoRows) {
		return 0, nil
	}
	if readError != nil {
		return 0, fmt.Errorf("reading the wait after wrong codes: %w", readError)
	}
	now := store.now().UnixMilli()
	if lastGuessAt > now {
		// The clock was set back. The wait begins again now, or it would last until the
		// clock has caught up.
		if _, updateError := store.mainDatabase.ExecContext(ctx, "UPDATE code_guesses SET last_guess_at = ? WHERE user_id = ? AND last_guess_at > ?", now, userID, now); updateError != nil {
			return 0, fmt.Errorf("correcting the wait after wrong codes: %w", updateError)
		}
		lastGuessAt = now
	}
	return time.Duration(max(0, lastGuessAt+waitMilliseconds-now)) * time.Millisecond, nil
}

// recordWrongCode audits and logs the attempt, which attemptError kept from
// completing, with the waits that begin with it. isRight says that its code was right:
// the entry then says if its sign-in or session had ended, or the sign-in had moved on.
func (store *Store) recordWrongCode(ctx context.Context, attempt codeAttempt, guess countedGuess, isRight bool, attemptError error) error {
	if len(guess.skippedKeys) > 0 {
		// There's no error: only keys that limit the attempt give one.
		guess.addressAttempt, _ = store.limits.begin(nil, guess.skippedKeys...)
	}
	failureEntry := attempt.failureEntry
	failureEntry.Details[codeDetail] = string(attempt.code.kind)
	if guess.hasSkippedWait {
		failureEntry.Details[waitSkippedDetail] = true
	}
	if ctx.Err() != nil && !errors.Is(attemptError, ErrWrongCode) {
		failureEntry.Details[clientGoneDetail] = true
	}
	switch {
	case isRight && errors.Is(attemptError, ErrNoUnfinishedSignIn):
		failureEntry.Details[signInEndedDetail] = true
	case isRight && errors.Is(attemptError, ErrNoSession):
		failureEntry.Details[sessionEndedDetail] = true
	case isRight && errors.Is(attemptError, ErrOtherStep):
		failureEntry.Details[signInMovedOnDetail] = true
	}
	store.logger.Warn(attempt.failureMessage, "source_ip", attempt.sourceIP, "user_id", attempt.user.ID)
	entries := []audit.Entry{failureEntry}
	if guess.startedWait > 0 {
		entries = append(entries, audit.Entry{
			ActorType: audit.ActorSystem, Action: codeWaitStartedAction,
			TargetType: "user", TargetID: attempt.user.ID, TargetName: attempt.user.Username,
			Result: audit.ResultSuccess, SourceIP: attempt.sourceIP, Details: map[string]any{waitSecondsDetail: wholeSeconds(guess.startedWait)},
		})
		store.logger.Warn("a user's codes have to wait after too many wrong ones",
			"user_id", attempt.user.ID, "source_ip", attempt.sourceIP, "wait", guess.startedWait.String())
	}
	return store.recordStartedWaits(ctx, guess.addressAttempt, User{}, attempt.sourceIP, entries...)
}
