package accounts

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/audit"
)

// Tests for spec m2/second-factor; AC numbers refer to it.

// resetPassword resets the user's password and returns the temporary one.
func (store *testStore) resetPassword(test *testing.T, user User) string {
	test.Helper()
	reset, resetError := store.ResetPassword(context.Background(), user.Username)
	if resetError != nil {
		test.Fatal(resetError)
	}
	return reset.TemporaryPassword
}

// beginWithPassword gives the password from testSourceIP, which a step must follow, and
// returns the unfinished sign-in.
func (store *testStore) beginWithPassword(test *testing.T, user User, password string) StartedSignIn {
	test.Helper()
	result, signInError := store.SignIn(context.Background(), Credentials{Username: user.Username, Password: password}, Replaced{}, testSourceIP)
	if signInError != nil || result.UnfinishedSignIn == nil || result.Token != "" || result.Session != (Session{}) {
		test.Fatalf("the password gives %+v (%v), want an unfinished sign-in and no session", result, signInError)
	}
	return *result.UnfinishedSignIn
}

// beginWithTemporaryPassword resets the user's password and signs them in with the
// temporary one.
func (store *testStore) beginWithTemporaryPassword(test *testing.T, user User) StartedSignIn {
	test.Helper()
	return store.beginWithPassword(test, user, store.resetPassword(test, user))
}

// chooseNewPassword sends a new password for the unfinished sign-in, as it was when it
// began, from testSourceIP.
func (store *testStore) chooseNewPassword(unfinished StartedSignIn, chosenPassword string) (StepResult, error) {
	return store.ChooseNewPassword(context.Background(), unfinished.UnfinishedSignIn, chosenPassword, "", testSourceIP)
}

// atStep returns the unfinished sign-in as the next request finds it, which must be at
// the step.
func (store *testStore) atStep(test *testing.T, unfinished StartedSignIn, want SignInStep) StartedSignIn {
	test.Helper()
	foundSignIn, lookupError := store.UnfinishedSignIn(context.Background(), unfinished.Token)
	if lookupError != nil {
		test.Fatal(lookupError)
	}
	if step, stepError := store.Step(context.Background(), foundSignIn, testSourceIP); stepError != nil || step != want {
		test.Errorf("the step is %+v (%v), want %+v", step, stepError, want)
	}
	return StartedSignIn{UnfinishedSignIn: foundSignIn, Token: unfinished.Token}
}

// passwordAcceptedEntry is the audit entry for a right temporary password.
func passwordAcceptedEntry(user User, unfinishedID string) audit.Entry {
	return anonymousEntry("sign_in.password_accepted", audit.ResultSuccess, user, map[string]any{"unfinishedSignIn": unfinishedID, "temporaryPassword": true})
}

// AC-13, AC-14: a Viewer's temporary password leads to choosing a new one, which begins
// the session and ends the one that the browser had. Only the new password works from
// then on. The last two entries have the user and the new session.
func TestATemporaryPasswordLeadsToANewOne(test *testing.T) {
	store := newTestStore(test)
	user, otherUser := store.addUser(test, "Vera", RoleViewer), store.addUser(test, "Olaf", RoleViewer)
	openSignIn := store.signInAgain(test, otherUser)
	temporaryPassword := store.resetPassword(test, user)
	reportedCount, skippedCount := len(store.reportedSessionIDs), len(store.auditEntries(test, 0))
	unfinished := store.beginWithPassword(test, user, temporaryPassword)
	store.checkSession(test, unfinished.Token, true, store.current, false)
	unfinished = store.atStep(test, unfinished, SignInStep{Name: StepNewPassword, User: user, Remaining: 30 * time.Minute, PasswordKind: PasswordTemporary})

	result, chooseError := store.ChooseNewPassword(context.Background(), unfinished.UnfinishedSignIn, newPassword, openSignIn.Session.ID, testSourceIP)
	if chooseError != nil || result.Next != nil || result.UsedKind != "" {
		test.Fatalf("the new password gives %+v (%v), want a session without a code", result, chooseError)
	}
	store.checkSession(test, result.Token, true, store.current, true)
	store.checkSession(test, openSignIn.Token, true, store.current, false)
	if reported := store.reportedSessionIDs[reportedCount:]; !slices.Equal(reported, []string{openSignIn.Session.ID}) {
		test.Errorf("reported as ended are %q, want only the session that the browser had", reported)
	}
	store.checkUnfinished(test, "once completed,", unfinished.Token, false)
	want := []audit.Entry{
		passwordAcceptedEntry(user, unfinished.ID),
		accountEntry(result.Session, "password.changed", audit.ResultSuccess, map[string]any{"unfinishedSignIn": unfinished.ID}),
		accountEntry(result.Session, "sign_in.completed", audit.ResultSuccess, map[string]any{"unfinishedSignIn": unfinished.ID, "replacedSession": openSignIn.Session.ID}),
	}
	if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
	for _, password := range []string{temporaryPassword, testPassword} {
		if signInError := store.signIn("Vera", password); !errors.Is(signInError, ErrWrongPassword) {
			test.Errorf("a password from before gives %v, want %v", signInError, ErrWrongPassword)
		}
	}
	store.current = store.current.Add(24 * time.Hour)
	if signIn, signInError := store.SignIn(context.Background(), Credentials{Username: "Vera", Password: newPassword}, Replaced{}, testSourceIP); signInError != nil || signIn.Token == "" {
		test.Errorf("the new password gives %+v (%v) a day later, want a session", signIn, signInError)
	}
}

// AC-13, AC-14, AC-11: with the second factor on, a code comes before the new password.
// It is remembered: the session's answer and its entry have its kind and how many
// recovery codes are left, though the code wasn't the last step. Its own entry has no
// actor.
func TestACodeComesBeforeTheNewPassword(test *testing.T) {
	for kind, wantCodesLeft := range map[CodeKind]int{CodeFromAuthenticator: 10, CodeFromRecovery: 9} {
		test.Run(string(kind), func(test *testing.T) {
			store := newTestStore(test)
			user := store.addProtectedUser(test, "Olga", RoleAdmin)
			temporaryPassword := store.resetPassword(test, user.User)
			skippedCount, startedAt := len(store.auditEntries(test, 0)), store.current
			unfinished := store.beginWithPassword(test, user.User, temporaryPassword)
			store.atStep(test, unfinished, SignInStep{Name: StepCode, User: user.User, Remaining: 5 * time.Minute, PasswordKind: PasswordTemporary})
			store.current = startedAt.Add(4 * time.Minute)
			code := store.currentCode(test, user)
			if kind == CodeFromRecovery {
				code = recoveryCode(test, user.recoveryCodes[0])
			}
			codeResult, codeError := store.EnterCode(context.Background(), unfinished.UnfinishedSignIn, code, "", testSourceIP)
			if codeError != nil || codeResult.Next == nil || codeResult.Token != "" || codeResult.Session != (Session{}) {
				test.Fatalf("the code gives %+v (%v), want the next step and no session", codeResult, codeError)
			}
			wantStep := SignInStep{Name: StepNewPassword, User: user.User, Remaining: 26 * time.Minute, PasswordKind: PasswordTemporary}
			if step, stepError := store.Step(context.Background(), *codeResult.Next, testSourceIP); stepError != nil || step != wantStep {
				test.Errorf("the code leads to %+v (%v), want %+v", step, stepError, wantStep)
			}
			unfinished = store.atStep(test, unfinished, wantStep)

			// The code's five minutes are over, and other sign-ins delete what has run out.
			store.current = startedAt.Add(30*time.Minute - time.Millisecond)
			store.signInAgain(test, store.addUser(test, "Vera", RoleViewer))
			store.beginWithPassword(test, store.addUser(test, "Omar", RoleOperator), testPassword)
			result, chooseError := store.chooseNewPassword(unfinished, newPassword)
			if chooseError != nil {
				test.Fatal(chooseError)
			}
			store.checkSession(test, result.Token, true, store.current, true)
			if result.UsedKind != kind || result.RecoveryCodesLeft != wantCodesLeft {
				test.Errorf("the session says %q and %d recovery codes, want %q and %d", result.UsedKind, result.RecoveryCodesLeft, kind, wantCodesLeft)
			}
			entries := slices.DeleteFunc(store.auditEntries(test, skippedCount), func(entry audit.Entry) bool { return entry.TargetID != user.ID })
			want := []audit.Entry{
				passwordAcceptedEntry(user.User, unfinished.ID),
				anonymousEntry("sign_in.code_accepted", audit.ResultSuccess, user.User, map[string]any{"unfinishedSignIn": unfinished.ID, "code": string(kind)}),
				accountEntry(result.Session, "password.changed", audit.ResultSuccess, map[string]any{"unfinishedSignIn": unfinished.ID}),
				accountEntry(result.Session, "sign_in.completed", audit.ResultSuccess, map[string]any{"unfinishedSignIn": unfinished.ID, "code": string(kind)}),
			}
			if !reflect.DeepEqual(entries, want) {
				test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
			}
		})
	}
}

// AC-3, AC-6, AC-14: an Admin or Operator without a second factor chooses the new
// password first and then sets the second factor up, all within 30 minutes of the
// password.
func TestTheSetupFollowsTheNewPassword(test *testing.T) {
	for _, role := range []Role{RoleAdmin, RoleOperator} {
		test.Run(string(role), func(test *testing.T) {
			store := newTestStore(test)
			user := store.addUser(test, "Olga", role)
			temporaryPassword := store.resetPassword(test, user)
			skippedCount, startedAt := len(store.auditEntries(test, 0)), store.current
			unfinished := store.beginWithPassword(test, user, temporaryPassword)
			store.checkRowCounts(test, "before the new password", map[string]int{"authenticator_setups": 0})
			store.current = startedAt.Add(29 * time.Minute)
			result, chooseError := store.chooseNewPassword(unfinished, newPassword)
			if chooseError != nil || result.Next == nil || result.Token != "" || result.Session != (Session{}) {
				test.Fatalf("the new password gives %+v (%v), want the next step and no session", result, chooseError)
			}
			atSetup := store.atStep(test, unfinished, SignInStep{Name: StepSetup, User: user, Remaining: time.Minute, PasswordKind: PasswordNew})
			setup, setupError := store.SignInSetup(context.Background(), atSetup.UnfinishedSignIn)
			if setupError != nil || setup.Remaining != time.Minute {
				test.Errorf("the setup has %v left (%v), want one minute", setup.Remaining, setupError)
			}
			signIn, _ := store.confirmSignInSetup(test, atSetup)
			store.checkSession(test, signIn.Token, true, store.current, true)
			setupDetails := map[string]any{"unfinishedSignIn": unfinished.ID}
			want := []audit.Entry{
				passwordAcceptedEntry(user, unfinished.ID),
				anonymousEntry("password.changed", audit.ResultSuccess, user, setupDetails),
				accountEntry(signIn.Session, "second_factor.turned_on", audit.ResultSuccess, setupDetails),
				accountEntry(signIn.Session, "sign_in.completed", audit.ResultSuccess, map[string]any{"unfinishedSignIn": unfinished.ID, "code": "authenticator"}),
			}
			if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, want) {
				test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
			}
		})
	}
}

// AC-13, AC-14: signing in accepts a temporary password for one hour, and none from the
// future. After that it is like any wrong one, but for its audit entry. A sign-in that
// has begun keeps its 30 minutes.
func TestATemporaryPasswordRunsOut(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	madeAt, temporaryPassword := store.current, store.resetPassword(test, user)
	store.current = madeAt.Add(time.Hour - time.Millisecond)
	unfinished := store.beginWithPassword(test, user, temporaryPassword)

	for _, elapsed := range []time.Duration{time.Hour, -time.Millisecond, 48 * time.Hour} {
		store.current = madeAt.Add(elapsed)
		skippedCount := len(store.auditEntries(test, 0))
		for password, wantDetails := range map[string]map[string]any{
			temporaryPassword: {"temporaryPasswordRanOut": true}, wrongPassword: {}, testPassword: {},
		} {
			result, signInError := store.SignIn(context.Background(), Credentials{Username: "Vera", Password: password}, Replaced{}, testSourceIP)
			if !errors.Is(signInError, ErrWrongPassword) || result.UnfinishedSignIn != nil || result.Token != "" {
				test.Errorf("%v after the reset a password gives %+v (%v), want %v", elapsed, result, signInError, ErrWrongPassword)
			}
			want := []audit.Entry{anonymousEntry("sign_in.failed", audit.ResultFailure, user, wantDetails)}
			if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, want) {
				test.Errorf("%v after the reset audited\n%+v\nwant\n%+v", elapsed, entries, want)
			}
			skippedCount++
		}
		store.limits = newLoginLimits(store.now)
	}
	for range 5 {
		if signInError := store.signIn("Vera", temporaryPassword); !errors.Is(signInError, ErrWrongPassword) {
			test.Fatal(signInError)
		}
	}
	checkWait(test, "after five that have run out", store.signIn("Vera", temporaryPassword), time.Minute)

	store.current = madeAt.Add(90*time.Minute - 2*time.Millisecond)
	if _, chooseError := store.chooseNewPassword(unfinished, newPassword); chooseError != nil {
		test.Errorf("the sign-in from the last minute gives %v, want its 30 minutes", chooseError)
	}
}

// AC-3: the step for a new password ends 30 minutes after the password, and not later if
// the clock is set back. Nothing changes then.
func TestTheTimeForANewPasswordRunsOut(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	unfinished, startedAt := store.beginWithTemporaryPassword(test, user), store.current
	valuesBefore := store.allValues(test)
	for _, elapsed := range []time.Duration{30 * time.Minute, -time.Millisecond} {
		store.current = startedAt.Add(elapsed)
		store.checkUnfinished(test, elapsed.String()+" after the password", unfinished.Token, false)
		if _, chooseError := store.chooseNewPassword(unfinished, newPassword); !errors.Is(chooseError, ErrNoUnfinishedSignIn) {
			test.Errorf("%v after the password a new one gives %v, want %v", elapsed, chooseError, ErrNoUnfinishedSignIn)
		}
	}
	if store.allValues(test) != valuesBefore {
		test.Error("a new password after the time changed what is stored")
	}
	store.current = startedAt.Add(30*time.Minute - time.Millisecond)
	if _, chooseError := store.chooseNewPassword(unfinished, newPassword); chooseError != nil {
		test.Errorf("just before the end a new password gives %v, want success", chooseError)
	}
}

// AC-13, decisions: a password that breaks the rules is refused before anything is
// hashed, and so is the temporary one again, once it's hashed. Neither is counted or
// audited, and both leave the sign-in at its step.
func TestTheNewPasswordHasToBeAnother(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	temporaryPassword := store.resetPassword(test, user)
	unfinished := store.beginWithPassword(test, user, temporaryPassword)
	valuesBefore := store.allValues(test)
	checkRefused := func(chosenPassword, wantDetail string) {
		test.Helper()
		_, chooseError := store.chooseNewPassword(unfinished, chosenPassword)
		if invalid, isInvalid := errors.AsType[*InvalidInputError](chooseError); !isInvalid || *invalid != (InvalidInputError{PasswordDetail: wantDetail}) {
			test.Errorf("the new password gives %+v, want %q", chooseError, wantDetail)
		}
	}
	emptyQueue := store.fillHashingQueue()
	for range 25 {
		checkRefused("too short", "Must be at least 15 characters.")
	}
	checkRefused(strings.Repeat("long", 33), "Must be at most 128 characters.")
	emptyQueue()
	for range 25 {
		checkRefused(temporaryPassword, "Must be different from the temporary password.")
	}
	if store.allValues(test) != valuesBefore {
		test.Error("a refused password changed what is stored or was audited")
	}
	if signInError := store.signIn("Olaf", wrongPassword); !errors.Is(signInError, ErrWrongPassword) {
		test.Errorf("a sign-in from the address gives %v, want no wait", signInError)
	}
	if _, chooseError := store.chooseNewPassword(unfinished, newPassword); chooseError != nil {
		test.Errorf("another password then gives %v, want success", chooseError)
	}
}

// fillHashingQueue takes all places of the queue, so that whatever is to be hashed gets
// ErrHashingBusy, until empty is called.
func (store *testStore) fillHashingQueue() (empty func()) {
	for range cap(store.hashing.places) {
		store.hashing.places <- struct{}{}
	}
	return func() {
		for range cap(store.hashing.places) {
			<-store.hashing.places
		}
	}
}

// Decisions: the step's hashing goes through the queue, and does nothing when that is
// full.
func TestANewPasswordFindsTheQueueFull(test *testing.T) {
	store := newTestStore(test)
	unfinished := store.beginWithTemporaryPassword(test, store.addUser(test, "Vera", RoleViewer))
	emptyQueue := store.fillHashingQueue()
	if _, chooseError := store.chooseNewPassword(unfinished, newPassword); !errors.Is(chooseError, ErrHashingBusy) {
		test.Errorf("with a full queue a new password gives %v, want %v", chooseError, ErrHashingBusy)
	}
	emptyQueue()
	if _, chooseError := store.chooseNewPassword(unfinished, newPassword); chooseError != nil {
		test.Errorf("afterwards it gives %v, want success", chooseError)
	}
}

// Decisions: the step has no count and no wait, so of one user it hashes a single new
// password at a time, for whichever of their sign-ins. That leaves the queue's other
// places to everybody else.
func TestOneNewPasswordOfAUserIsHashedAtATime(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	temporaryPassword := store.resetPassword(test, user)
	unfinished, secondUnfinished := store.beginWithPassword(test, user, temporaryPassword), store.beginWithPassword(test, user, temporaryPassword)
	otherUsersSignIn := store.beginWithTemporaryPassword(test, store.addUser(test, "Olga", RoleViewer))
	freeTurns := store.fillHashingTurns()
	takenPlaceCount := len(store.hashing.places)
	chooseErrors := make(chan error, 2)
	for placeCount, signIn := range []StartedSignIn{unfinished, otherUsersSignIn} {
		go func() {
			_, chooseError := store.chooseNewPassword(signIn, newPassword)
			chooseErrors <- chooseError
		}()
		for len(store.hashing.places) <= takenPlaceCount+placeCount {
			time.Sleep(time.Millisecond)
		}
	}
	timeoutContext, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, signIn := range []StartedSignIn{unfinished, secondUnfinished} {
		_, chooseError := store.ChooseNewPassword(timeoutContext, signIn.UnfinishedSignIn, temporaryPassword, "", testSourceIP)
		if !errors.Is(chooseError, ErrHashingBusy) {
			test.Errorf("beside another new password of the user one more gives %v, want %v", chooseError, ErrHashingBusy)
		}
	}
	freeTurns()
	for range cap(chooseErrors) {
		if chooseError := <-chooseErrors; chooseError != nil {
			test.Errorf("the first new password of a user gives %v, want success", chooseError)
		}
	}
	if _, chooseError := store.chooseNewPassword(secondUnfinished, newPassword); !errors.Is(chooseError, ErrNoUnfinishedSignIn) {
		test.Errorf("afterwards one more gives %v, want %v", chooseError, ErrNoUnfinishedSignIn)
	}
}

// chooseOnceFree is chooseNewPassword, sent again for as long as another new password of
// the user is being hashed.
func (store *testStore) chooseOnceFree(unfinished StartedSignIn, chosenPassword string) error {
	for {
		_, chooseError := store.chooseNewPassword(unfinished, chosenPassword)
		if !errors.Is(chooseError, ErrHashingBusy) {
			return chooseError
		}
		time.Sleep(time.Millisecond)
	}
}

// AC-13, decisions: of several sign-ins at this step the first one to store a password
// wins and ends the others, also when they send theirs at once.
func TestTheFirstNewPasswordEndsOtherSignIns(test *testing.T) {
	const signInCount = 4
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	temporaryPassword := store.resetPassword(test, user)
	store.openConnections(test, 16)
	signIns := make([]StartedSignIn, 0, signInCount)
	for range signInCount {
		signIns = append(signIns, store.beginWithPassword(test, user, temporaryPassword))
	}
	otherUsersSignIn := store.beginWithTemporaryPassword(test, store.addUser(test, "Olga", RoleAdmin))
	chosenPasswords := []string{"the first new password", "the second new password", "the third new password", "the fourth new password"}
	chooseErrors := runAtOnce(signInCount, func(signInIndex int) error {
		return store.chooseOnceFree(signIns[signInIndex], chosenPasswords[signInIndex])
	})
	checkOneSuccess(test, chooseErrors, ErrNoUnfinishedSignIn)
	store.checkRowCounts(test, "afterwards", map[string]int{"sessions": 1, "unfinished_sign_ins": 1})
	store.checkUnfinished(test, "another user's", otherUsersSignIn.Token, true)
	winner := slices.Index(chooseErrors, nil)
	for signInIndex, chosenPassword := range chosenPasswords {
		if signInError := store.signIn("Vera", chosenPassword); (signInError == nil) != (signInIndex == winner) {
			test.Errorf("password %d gives %v, want only the first stored one to work", signInIndex+1, signInError)
		}
	}
}

// Decisions: of new passwords that are sent at once for one sign-in, one is stored. The
// others find the sign-in at its next step.
func TestANewPasswordIsStoredOnce(test *testing.T) {
	const requestCount = 4
	store := newTestStore(test)
	unfinished := store.beginWithTemporaryPassword(test, store.addUser(test, "Olga", RoleAdmin))
	skippedCount := len(store.auditEntries(test, 0))
	store.openConnections(test, 16)
	chooseErrors := runAtOnce(requestCount, func(int) error {
		return store.chooseOnceFree(unfinished, newPassword)
	})
	checkOneSuccess(test, chooseErrors, ErrOtherStep)
	store.checkRowCounts(test, "afterwards", map[string]int{"sessions": 0, "unfinished_sign_ins": 1, "authenticator_setups": 1, "secrets": 1})
	if entries := store.auditEntries(test, skippedCount); len(entries) != 1 {
		test.Errorf("audited %+v, want one change", entries)
	}
}

// Decisions, AC-14: of two right codes at once for one sign-in that another step follows,
// one from the app and one recovery code, one leads on. The other gets the answer for
// another step, stays counted for the address and isn't used up. Its entry says that the
// sign-in had moved on.
func TestACodeWhoseSignInMovesOnIsCountedAndAudited(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	unfinished := store.beginWithTemporaryPassword(test, user.User)
	skippedCount := len(store.auditEntries(test, 0))
	// Both codes count until one is known to be right, which mustn't begin a wait.
	store.failFrom(test, testSourceIP, 17)
	store.openConnections(test, 16)
	codes := []Code{store.currentCode(test, user), recoveryCode(test, user.recoveryCodes[0])}
	codeErrors := runAtOnce(len(codes), func(codeIndex int) error { return store.enterCode(unfinished, codes[codeIndex]) })
	checkOneSuccess(test, codeErrors, ErrOtherStep)
	winner := slices.Index(codeErrors, nil)
	if winner < 0 {
		return
	}
	acceptedKind, refusedKind := codes[winner].kind, codes[1-winner].kind
	want := []audit.Entry{
		anonymousEntry("sign_in.code_accepted", audit.ResultSuccess, user.User, map[string]any{"unfinishedSignIn": unfinished.ID, "code": string(acceptedKind)}),
		anonymousEntry("sign_in.failed", audit.ResultFailure, user.User,
			map[string]any{"unfinishedSignIn": unfinished.ID, "code": string(refusedKind), "signInMovedOn": true}),
	}
	if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
	wantCodesLeft := 10
	if acceptedKind == CodeFromRecovery {
		wantCodesLeft = 9
	}
	store.checkRowCounts(test, "afterwards", map[string]int{"unfinished_sign_ins": 1, "recovery_codes": wantCodesLeft})
	// It was the 18th failure of the address, so two more make it wait.
	store.failFrom(test, testSourceIP, 2)
	checkWait(test, "after 20 failures", store.signIn("someone", testPassword), 15*time.Minute)

	// The refused code still works at the next sign-in.
	store.current = store.current.Add(time.Hour)
	if refusedKind == CodeFromRecovery {
		if codeError := store.enterCode(store.beginWithTemporaryPassword(test, user.User), codes[1]); codeError != nil {
			test.Errorf("the refused recovery code gives %v at the next sign-in, want success", codeError)
		}
	}
}

// Decisions, AC-5, AC-14: a right code that another step follows gives the allowance its
// try back and doesn't end it. The session does.
func TestAnAllowanceOutlastsACodeThatAStepFollows(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	temporaryPassword := store.resetPassword(test, user.User)
	store.failFrom(test, testSourceIP, 20)
	store.allow(test, testSourceIP)
	skippedCount := len(store.auditEntries(test, 0))
	unfinished := store.beginWithPassword(test, user.User, temporaryPassword)
	if codeError := store.enterCode(unfinished, store.currentCode(test, user)); codeError != nil {
		test.Fatal(codeError)
	}
	if allowanceCount, failureCount := store.countAllowances(test); allowanceCount != 1 || failureCount != 0 {
		test.Errorf("%d allowances with %d failures are stored after the code, want the one with none", allowanceCount, failureCount)
	}
	unfinished = store.atStep(test, unfinished, SignInStep{Name: StepNewPassword, User: user.User, Remaining: 30 * time.Minute, PasswordKind: PasswordTemporary})
	if _, chooseError := store.chooseNewPassword(unfinished, newPassword); chooseError != nil {
		test.Fatal(chooseError)
	}
	if allowanceCount, _ := store.countAllowances(test); allowanceCount != 0 {
		test.Errorf("%d allowances are stored after the sign-in, want none", allowanceCount)
	}
	for entryIndex, wantSkipped := range []bool{true, true, false, false} {
		entry := store.auditEntries(test, skippedCount)[entryIndex]
		if _, isSkipped := entry.Details["waitSkipped"]; isSkipped != wantSkipped {
			test.Errorf("audited %+v, want waitSkipped only on the password and the code", entry)
		}
	}
}

// Decisions: the step for a new password doesn't wait, whatever the address did.
func TestTheStepForANewPasswordHasNoWait(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	unfinished := store.beginWithTemporaryPassword(test, user)
	store.failFrom(test, testSourceIP, 20)
	store.atStep(test, unfinished, SignInStep{Name: StepNewPassword, User: user, Remaining: 30 * time.Minute, PasswordKind: PasswordTemporary})
	if _, chooseError := store.chooseNewPassword(unfinished, newPassword); chooseError != nil {
		test.Errorf("from a waiting address the new password gives %v, want success", chooseError)
	}
}

// AC-14: a new password or a code that can't be audited changes nothing, and works
// afterwards.
func TestAnUnauditedNewPasswordIsNotStored(test *testing.T) {
	store := newTestStore(test)
	user, viewer := store.addProtectedUser(test, "Olga", RoleAdmin), store.addUser(test, "Vera", RoleViewer)
	atCode, atNewPassword := store.beginWithTemporaryPassword(test, user.User), store.beginWithTemporaryPassword(test, viewer)
	code := store.currentCode(test, user)
	store.breakAuditLog(test)
	_, chooseError := store.chooseNewPassword(atNewPassword, newPassword)
	for name, stepError := range map[string]error{"a code": store.enterCode(atCode, code), "a new password": chooseError} {
		if stepError == nil || errors.Is(stepError, ErrWrongCode) || errors.Is(stepError, ErrNoUnfinishedSignIn) {
			test.Errorf("%s without its audit entry gives %v, want the error of the audit log", name, stepError)
		}
	}
	if _, repairError := store.auditDatabase.ExecContext(context.Background(), "ALTER TABLE moved_entries RENAME TO audit_entries"); repairError != nil {
		test.Fatal(repairError)
	}
	store.atStep(test, atCode, SignInStep{Name: StepCode, User: user.User, Remaining: 5 * time.Minute, PasswordKind: PasswordTemporary})
	if codeError := store.enterCode(atCode, code); codeError != nil {
		test.Errorf("the code then gives %v, want success", codeError)
	}
	if _, chooseError := store.chooseNewPassword(atNewPassword, newPassword); chooseError != nil {
		test.Errorf("the new password then gives %v, want success", chooseError)
	}
}

// Decisions: a temporary password is 16 random letters and digits in groups of four, and
// keeps the rules for passwords.
func TestTheFormOfATemporaryPassword(test *testing.T) {
	form := regexp.MustCompile(`^[a-z2-7]{4}(-[a-z2-7]{4}){3}$`)
	seenPasswords := map[string]struct{}{}
	for range 100 {
		password := newTemporaryPassword()
		if !form.MatchString(password) || checkPassword(password) != "" {
			test.Fatal("a temporary password hasn't the form that is typed, or breaks the rules")
		}
		seenPasswords[password] = struct{}{}
	}
	if len(seenPasswords) != 100 {
		test.Errorf("of 100 temporary passwords %d are different, want all", len(seenPasswords))
	}
}
