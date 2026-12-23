package accounts

import (
	"context"
	"encoding/base32"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/audit"
)

// Tests for spec m2/second-factor; AC numbers refer to it.

// beginSetup signs a user without a second factor, whose role needs one, in with their
// password, and returns the unfinished sign-in.
func (store *testStore) beginSetup(test *testing.T, user User) StartedSignIn {
	test.Helper()
	return store.beginSignIn(test, protectedUser{User: user})
}

// confirmSetupFrom sends a first code for the unfinished sign-in from sourceIP.
func (store *testStore) confirmSetupFrom(sourceIP string, unfinished StartedSignIn, code Code) error {
	_, confirmError := store.ConfirmSignInSetup(context.Background(), unfinished.UnfinishedSignIn, code, "", sourceIP)
	return confirmError
}

// firstCode returns the code that the authenticator which the sign-in is setting up shows
// now.
func (store *testStore) firstCode(test *testing.T, unfinished StartedSignIn) Code {
	test.Helper()
	return codeOfSecret(test, store.shownSignInSecret(test, unfinished), store.current)
}

// wrongFirstCode returns a code that isn't right for the authenticator which the sign-in
// is setting up.
func (store *testStore) wrongFirstCode(test *testing.T, unfinished StartedSignIn) Code {
	test.Helper()
	return store.wrongCode(test, protectedUser{secret: store.shownSignInSecret(test, unfinished)})
}

// checkRowCounts checks how many rows the tables have.
func (store *testStore) checkRowCounts(test *testing.T, situation string, wantCounts map[string]int) {
	test.Helper()
	for tableName, wantCount := range wantCounts {
		if rowCount := store.countRows(test, tableName); rowCount != wantCount {
			test.Errorf("%s: %s has %d rows, want %d", situation, tableName, rowCount, wantCount)
		}
	}
}

// AC-6, AC-7, AC-14: the right password of an Admin or Operator without a second factor
// gives no session but an authenticator to set up, the same each time it's asked for.
// Nothing changes until its first code is right. That turns the second factor on, gives
// ten recovery codes and the session, and ends the one that the browser had. The entries
// before it have no actor, the last two the user and the new session.
func TestARequiredSecondFactorIsSetUpWhileSigningIn(test *testing.T) {
	for _, role := range []Role{RoleAdmin, RoleOperator} {
		test.Run(string(role), func(test *testing.T) {
			testContext := context.Background()
			store := newTestStore(test)
			user, otherUser := store.addUser(test, "Olga", role), store.addUser(test, "Vera", RoleViewer)
			openSignIn := store.signInAgain(test, otherUser)

			result, passwordError := store.SignIn(testContext, Credentials{Username: "olga", Password: testPassword}, Replaced{SessionID: openSignIn.Session.ID}, testSourceIP)
			if passwordError != nil || result.UnfinishedSignIn == nil || result.Token != "" || result.Session != (Session{}) {
				test.Fatalf("the right password gives %+v (%v), want only an unfinished sign-in", result, passwordError)
			}
			unfinished := *result.UnfinishedSignIn
			store.checkSession(test, unfinished.Token, true, store.current, false)
			wantStep := SignInStep{Name: StepSetup, User: user, Remaining: 30 * time.Minute}
			if step, stepError := store.Step(testContext, unfinished.UnfinishedSignIn, testSourceIP); stepError != nil || step != wantStep {
				test.Errorf("the step is %+v (%v), want %+v", step, stepError, wantStep)
			}
			firstSetup, firstError := store.SignInSetup(testContext, unfinished.UnfinishedSignIn)
			store.current = store.current.Add(time.Minute)
			reloadedSignIn, lookupError := store.UnfinishedSignIn(testContext, unfinished.Token)
			if lookupError != nil {
				test.Fatal(lookupError)
			}
			setup, setupError := store.SignInSetup(testContext, reloadedSignIn)
			if firstError != nil || setupError != nil || setup.Key != firstSetup.Key || !slices.Equal(setup.QRCode, firstSetup.QRCode) {
				test.Errorf("asking twice gives two setups (%v, %v), want the same", firstError, setupError)
			}
			if len(setup.QRCode) == 0 || setup.AccountName != "Olga" || setup.Remaining != 29*time.Minute {
				test.Errorf("the setup has a QR code of %d rows, the account %q and %v left, want one, Olga and 29 minutes", len(setup.QRCode), setup.AccountName, setup.Remaining)
			}
			wrongCode := store.wrongFirstCode(test, unfinished)
			if confirmError := store.confirmSetupFrom(testSourceIP, unfinished, wrongCode); !errors.Is(confirmError, ErrWrongCode) {
				test.Errorf("a wrong first code gives %v, want %v", confirmError, ErrWrongCode)
			}
			store.checkSecondFactor(test, "before the first code", user, SecondFactor{IsRequired: true})
			store.checkSession(test, openSignIn.Token, false, store.current, true)

			code := store.firstCode(test, unfinished)
			signIn, confirmError := store.ConfirmSignInSetup(testContext, unfinished.UnfinishedSignIn, code, openSignIn.Session.ID, testSourceIP)
			if confirmError != nil {
				test.Fatal(confirmError)
			}
			store.checkSession(test, signIn.Token, true, store.current, true)
			store.checkSession(test, openSignIn.Token, false, store.current, false)
			store.checkReported(test, openSignIn.Session.ID)
			store.checkUnfinished(test, "once completed,", unfinished.Token, false)
			store.checkSecondFactor(test, "after the first code", user, SecondFactor{IsOn: true, IsRequired: true, RecoveryCodesLeft: 10})
			store.checkRowCounts(test, "afterwards", map[string]int{"authenticator_setups": 0, "secrets": 1})
			if len(signIn.RecoveryCodes) != 10 {
				test.Fatalf("the first code gives %d recovery codes, want ten", len(signIn.RecoveryCodes))
			}

			wantRefused := anonymousEntry("second_factor.first_code_refused", audit.ResultFailure, user,
				map[string]any{"unfinishedSignIn": unfinished.ID, "code": "authenticator"})
			wantTurnedOn := accountEntry(signIn.Session, "second_factor.turned_on", audit.ResultSuccess, map[string]any{"unfinishedSignIn": unfinished.ID})
			wantCompleted := accountEntry(signIn.Session, "sign_in.completed", audit.ResultSuccess,
				map[string]any{"unfinishedSignIn": unfinished.ID, "replacedSession": openSignIn.Session.ID, "code": "authenticator"})
			want := []audit.Entry{
				anonymousEntry("sign_in.password_accepted", audit.ResultSuccess, user, map[string]any{"unfinishedSignIn": unfinished.ID}),
				wantRefused, wantTurnedOn, wantCompleted,
			}
			if entries := store.auditEntries(test, 0); !reflect.DeepEqual(entries, want) {
				test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
			}

			// From now on the code step follows the password.
			nextSignIn := store.beginSetup(test, user)
			if step, stepError := store.Step(testContext, nextSignIn.UnfinishedSignIn, testSourceIP); stepError != nil || step.Name != StepCode {
				test.Errorf("the next sign-in is at %+v (%v), want the code", step, stepError)
			}
			if codeError := store.enterCode(nextSignIn, code); !errors.Is(codeError, ErrWrongCode) {
				test.Errorf("the first code again gives %v, want %v", codeError, ErrWrongCode)
			}
			if codeError := store.enterCode(nextSignIn, recoveryCode(test, signIn.RecoveryCodes[0])); codeError != nil {
				test.Errorf("a recovery code gives %v, want success", codeError)
			}
		})
	}
}

// anonymousEntry is the audit entry for something that happened to user's account before
// there was a session.
func anonymousEntry(action string, result audit.Result, user User, details map[string]any) audit.Entry {
	return audit.Entry{
		ActorType: audit.ActorAnonymous, Action: action, TargetType: "user", TargetID: user.ID, TargetName: user.Username,
		Result: result, SourceIP: testSourceIP, Details: details,
	}
}

// AC-6: the first setup gives no session either, but leads on to the second factor. If
// that isn't finished, the password leads there again, to another authenticator.
func TestTheFirstSetupLeadsToTheSecondFactor(test *testing.T) {
	store := newTestStore(test)
	unfinished := store.completeSetup(test)
	store.checkSession(test, unfinished.Token, true, store.current, false)
	store.checkRowCounts(test, "after the setup", map[string]int{"sessions": 0, "unfinished_sign_ins": 1})
	secret := store.shownSignInSecret(test, unfinished)

	store.current = store.current.Add(30 * time.Minute)
	store.checkUnfinished(test, "after 30 minutes", unfinished.Token, false)
	nextSignIn := store.beginSetup(test, unfinished.User)
	if nextSecret := store.shownSignInSecret(test, nextSignIn); slices.Equal(nextSecret, secret) {
		test.Error("the next sign-in sets up the authenticator of the one that ran out")
	}
	signIn, _ := store.confirmSignInSetup(test, nextSignIn)
	store.checkSession(test, signIn.Token, true, store.current, true)
}

// AC-6, decisions: the transaction that would begin the session goes by the stored role,
// so a Viewer who becomes an Operator while their password is hashed gets none.
func TestASignInUnderWayGoesByTheNewRole(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	_, hash, readError := store.userWithHash(context.Background(), "Vera")
	if readError != nil {
		test.Fatal(readError)
	}
	store.runOnMainDatabase(test, "UPDATE users SET role = 'operator'")
	result, passwordError := store.followPassword(context.Background(), user, hash, Replaced{}, testSourceIP, false)
	if passwordError != nil || result.UnfinishedSignIn == nil || result.Token != "" {
		test.Errorf("the sign-in under way gives %+v (%v), want an unfinished one", result, passwordError)
	}
}

// AC-3, decisions: the secret of a setup belongs to one unfinished sign-in. Each has one
// of its own, a code of another's is wrong, and the secret is deleted with its sign-in:
// by starting over, when it's replaced, and once it has run out.
func TestASetupEndsWithItsSignIn(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleAdmin)
	first, second := store.beginSetup(test, user), store.beginSetup(test, user)
	if confirmError := store.confirmSetupFrom(testSourceIP, second, store.firstCode(test, first)); !errors.Is(confirmError, ErrWrongCode) {
		test.Errorf("the code of another sign-in's authenticator gives %v, want %v", confirmError, ErrWrongCode)
	}
	firstCode := store.firstCode(test, first)
	if endError := store.StartOver(testContext, first.UnfinishedSignIn); endError != nil {
		test.Fatal(endError)
	}
	_, setupError := store.SignInSetup(testContext, first.UnfinishedSignIn)
	confirmError := store.confirmSetupFrom(testSourceIP, first, firstCode)
	if !errors.Is(setupError, ErrNoUnfinishedSignIn) || !errors.Is(confirmError, ErrNoUnfinishedSignIn) {
		test.Errorf("after starting over the setup gives %v and %v, want %v", setupError, confirmError, ErrNoUnfinishedSignIn)
	}
	store.checkRowCounts(test, "after starting over", map[string]int{"unfinished_sign_ins": 1, "authenticator_setups": 1, "secrets": 1})

	result, passwordError := store.SignIn(testContext, Credentials{Username: "Olga", Password: testPassword}, Replaced{SignInToken: second.Token}, testSourceIP)
	if passwordError != nil {
		test.Fatal(passwordError)
	}
	store.checkRowCounts(test, "after replacing it", map[string]int{"unfinished_sign_ins": 1, "authenticator_setups": 1, "secrets": 1})

	third, startedAt := *result.UnfinishedSignIn, store.current
	secret := store.shownSignInSecret(test, third)
	for _, elapsed := range []time.Duration{30 * time.Minute, -time.Millisecond} {
		store.current = startedAt.Add(elapsed)
		store.checkUnfinished(test, elapsed.String()+" after the password", third.Token, false)
		if confirmError := store.confirmSetupFrom(testSourceIP, third, codeOfSecret(test, secret, store.current)); !errors.Is(confirmError, ErrNoUnfinishedSignIn) {
			test.Errorf("%v after the password the first code gives %v, want %v", elapsed, confirmError, ErrNoUnfinishedSignIn)
		}
	}
	store.current = startedAt.Add(30*time.Minute - time.Millisecond)
	store.checkUnfinished(test, "just before the end", third.Token, true)
	store.beginSetup(test, user)
	store.checkRowCounts(test, "beside one with time left", map[string]int{"unfinished_sign_ins": 2, "authenticator_setups": 2, "secrets": 2})
	store.current = startedAt.Add(30 * time.Minute)
	store.beginSetup(test, user)
	store.checkRowCounts(test, "after it has run out", map[string]int{"unfinished_sign_ins": 2, "authenticator_setups": 2, "secrets": 2})
}

// AC-3, decisions: a setup takes only a code of its own new authenticator. A recovery
// code that the user still has is wrong there, and stays.
func TestARecoveryCodeDoesNotCompleteASetup(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	store.runOnMainDatabase(test, "DELETE FROM authenticators")
	unfinished := store.beginSetup(test, user.User)

	confirmError := store.confirmSetupFrom(testSourceIP, unfinished, recoveryCode(test, user.recoveryCodes[0]))
	if !errors.Is(confirmError, ErrWrongCode) {
		test.Errorf("a recovery code at the setup gives %v, want %v", confirmError, ErrWrongCode)
	}
	// The one session is from before the authenticator was removed.
	store.checkRowCounts(test, "afterwards", map[string]int{"sessions": 1, "authenticators": 0, "recovery_codes": 10})
}

// Decisions: an operation for another step than the open one is refused, and changes,
// counts and audits nothing.
func TestAnOperationForAnotherStepDoesNothing(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	protected, user := store.addProtectedUser(test, "Olga", RoleAdmin), store.addUser(test, "Omar", RoleOperator)
	atCode, atSetup := store.beginSignIn(test, protected), store.beginSetup(test, user)
	// Both of them could choose a new password in a later step.
	atNewPassword := store.beginWithTemporaryPassword(test, store.addUser(test, "Vera", RoleOperator))
	atCodeBefore := store.beginWithTemporaryPassword(test, store.addProtectedUser(test, "Oleg", RoleAdmin).User)
	choose := func(unfinished StartedSignIn, chosenPassword string) error {
		_, chooseError := store.chooseNewPassword(unfinished, chosenPassword)
		return chooseError
	}
	showSetup := func(unfinished StartedSignIn) error {
		_, setupError := store.SignInSetup(testContext, unfinished.UnfinishedSignIn)
		return setupError
	}
	store.failFrom(test, testSourceIP, 18)
	store.allow(test, testSourceIP)
	skippedCount := len(store.auditEntries(test, 0))
	operations := map[string]func() error{
		"a code while setting up":                         func() error { return store.enterCode(atSetup, wrongRecoveryCode) },
		"the setup at the code":                           func() error { return showSetup(atCode) },
		"a first code at the code":                        func() error { return store.confirmSetupFrom(testSourceIP, atCode, store.currentCode(test, protected)) },
		"a new password at the code":                      func() error { return choose(atCode, newPassword) },
		"a new password at the code before that step":     func() error { return choose(atCodeBefore, newPassword) },
		"a new password that breaks the rules":            func() error { return choose(atCodeBefore, "too short") },
		"a new password while setting up":                 func() error { return choose(atSetup, newPassword) },
		"a code at the new password":                      func() error { return store.enterCode(atNewPassword, wrongRecoveryCode) },
		"the setup at the new password, which comes next": func() error { return showSetup(atNewPassword) },
		"a first code at the new password":                func() error { return store.confirmSetupFrom(testSourceIP, atNewPassword, wrongRecoveryCode) },
	}
	valuesBefore := store.allValues(test)
	for name, act := range operations {
		if stepError := act(); !errors.Is(stepError, ErrOtherStep) {
			test.Errorf("%s gives %v, want %v", name, stepError, ErrOtherStep)
		}
	}
	if store.allValues(test) != valuesBefore {
		test.Error("the operations changed what is stored, want nothing changed")
	}
	if entries := store.auditEntries(test, skippedCount); len(entries) != 0 {
		test.Errorf("audited %+v, want nothing", entries)
	}
	if allowanceCount, failureCount := store.countAllowances(test); allowanceCount != 1 || failureCount != 0 {
		test.Errorf("%d allowances with %d failures are stored, want the one with none", allowanceCount, failureCount)
	}
	// The 19th and 20th failure of the address, and only then does it wait.
	store.runOnMainDatabase(test, "DELETE FROM sign_in_allowances")
	store.failFrom(test, testSourceIP, 2)
	checkWait(test, "after 20 failures", store.signIn("someone", testPassword), 15*time.Minute)
}

// AC-14, decisions: a right first code whose sign-in moves on while it's being checked is
// refused as for another step, but counts for the address and its allowance, and its audit
// entry says why it failed.
func TestAFirstCodeWhoseSignInMovesOnIsCountedAndAudited(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Omar", RoleOperator)
	unfinished := store.beginSetup(test, user)
	code := store.firstCode(test, unfinished)
	store.failFrom(test, testSourceIP, 18)
	store.allow(test, testSourceIP)
	skippedCount := len(store.auditEntries(test, 0))
	// As if the second factor had been turned on since the request began.
	store.runOnMainDatabase(test, `INSERT INTO authenticators (user_id, secret_name, last_used_step)
		SELECT user_id, secret_name, 0 FROM authenticator_setups`)

	signIn, confirmError := store.ConfirmSignInSetup(context.Background(), unfinished.UnfinishedSignIn, code, "", testSourceIP)
	if !errors.Is(confirmError, ErrOtherStep) || signIn.Token != "" {
		test.Errorf("the first code gives %+v (%v), want no session and %v", signIn, confirmError, ErrOtherStep)
	}
	store.checkRowCounts(test, "afterwards", map[string]int{
		"unfinished_sign_ins": 1, "authenticator_setups": 1, "code_guesses": 0, "sessions": 0, "recovery_codes": 0, "authenticators": 1,
	})
	want := []audit.Entry{anonymousEntry(firstCodeRefusedAction, audit.ResultFailure, user,
		map[string]any{"unfinishedSignIn": unfinished.ID, "code": "authenticator", "signInMovedOn": true})}
	if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
	if allowanceCount, failureCount := store.countAllowances(test); allowanceCount != 1 || failureCount != 1 {
		test.Errorf("%d allowances with %d failures are stored, want the one with one", allowanceCount, failureCount)
	}
	// It was the 19th failure of the address, so the 20th makes it wait.
	store.runOnMainDatabase(test, "DELETE FROM sign_in_allowances")
	store.failFrom(test, testSourceIP, 1)
	checkWait(test, "after 20 failures", store.signIn("someone", testPassword), 15*time.Minute)
}

// Decisions, AC-14: a wrong first code neither touches the user's count nor waits for it.
// It counts for the address, waits at its limit and is audited. The right one clears the
// user's count.
func TestWrongFirstCodesWhileSigningIn(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleAdmin)
	unfinished := store.beginSetup(test, user)
	for range 5 { // from before the second factor was removed
		if _, _, countError := store.addGuess(testContext, user.ID, false); countError != nil {
			test.Fatal(countError)
		}
	}
	skippedCount := len(store.auditEntries(test, 0))
	wrongCode := store.wrongFirstCode(test, unfinished)
	want := make([]audit.Entry, 0, 21)
	for range 20 {
		if confirmError := store.confirmSetupFrom(testSourceIP, unfinished, wrongCode); !errors.Is(confirmError, ErrWrongCode) {
			test.Fatalf("a wrong first code gives %v, want %v", confirmError, ErrWrongCode)
		}
		want = append(want, anonymousEntry("second_factor.first_code_refused", audit.ResultFailure, user,
			map[string]any{"unfinishedSignIn": unfinished.ID, "code": "authenticator"}))
	}
	want = append(want, audit.Entry{
		ActorType: audit.ActorSystem, Action: "address.wait_started", TargetType: "address", TargetID: testSourceIP,
		Result: audit.ResultSuccess, SourceIP: testSourceIP, Details: map[string]any{"waitSeconds": float64(15 * 60)},
	})
	checkWait(test, "the right one from the address", store.confirmSetupFrom(testSourceIP, unfinished, store.firstCode(test, unfinished)), 15*time.Minute)
	if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
	for sourceIP, wantWait := range map[string]WaitError{testSourceIP: {Remaining: 15 * time.Minute}, "192.0.2.8": {}} {
		if step, stepError := store.Step(testContext, unfinished.UnfinishedSignIn, sourceIP); stepError != nil || step.Wait != wantWait {
			test.Errorf("from %s the step is %+v (%v), want the wait %+v", sourceIP, step, stepError, wantWait)
		}
	}
	store.checkRowCounts(test, "after the wrong ones", map[string]int{"code_guesses": 1})
	if confirmError := store.confirmSetupFrom("192.0.2.8", unfinished, store.firstCode(test, unfinished)); confirmError != nil {
		test.Errorf("the right one from another address gives %v, want success", confirmError)
	}
	store.checkRowCounts(test, "after the right one", map[string]int{"code_guesses": 0})
}

// Decisions: "login allow" gets past the address's wait at this step too. Five failures
// end it, and so does the session.
func TestAnAllowanceCoversTheSetupStep(test *testing.T) {
	store := newTestStore(test)
	unfinished := store.beginSetup(test, store.addUser(test, "Olga", RoleAdmin))
	wrongCode := store.wrongFirstCode(test, unfinished)
	store.failFrom(test, testSourceIP, 20)
	store.allow(test, testSourceIP)
	for range 5 {
		if confirmError := store.confirmSetupFrom(testSourceIP, unfinished, wrongCode); !errors.Is(confirmError, ErrWrongCode) {
			test.Errorf("a wrong first code from the allowed address gives %v, want %v", confirmError, ErrWrongCode)
		}
	}
	checkIsWaiting(test, "the right one after five failures", store.confirmSetupFrom(testSourceIP, unfinished, store.firstCode(test, unfinished)))
	store.allow(test, testSourceIP)
	if confirmError := store.confirmSetupFrom(testSourceIP, unfinished, store.firstCode(test, unfinished)); confirmError != nil {
		test.Errorf("the right one from the allowed address gives %v, want success", confirmError)
	}
	if allowanceCount, _ := store.countAllowances(test); allowanceCount != 0 {
		test.Errorf("%d allowances are stored after the sign-in, want none", allowanceCount)
	}
	entries := store.auditEntries(test, 0)
	if lastEntry := entries[len(entries)-1]; lastEntry.Action != "sign_in.completed" || lastEntry.Details["waitSkipped"] != true {
		test.Errorf("audited %+v, want the sign-in with the skipped wait", lastEntry)
	}
}

// AC-6, decisions: of right first codes at once, each for a sign-in of its own, one wins.
// It ends the others with their setups, whose entries say that their sign-ins had ended.
// Its recovery codes are the ones that work.
func TestTheFirstRightCodeEndsOtherSignIns(test *testing.T) {
	const signInCount = 8
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleAdmin)
	store.openConnections(test, 16)
	unfinished, codes := make([]StartedSignIn, 0, signInCount), make([]Code, 0, signInCount)
	for range signInCount {
		started := store.beginSetup(test, user)
		unfinished, codes = append(unfinished, started), append(codes, store.firstCode(test, started))
	}
	signIns := make([]SetupSignIn, signInCount)
	confirmErrors := runAtOnce(signInCount, func(signInIndex int) error {
		var confirmError error
		signIns[signInIndex], confirmError = store.ConfirmSignInSetup(context.Background(), unfinished[signInIndex].UnfinishedSignIn, codes[signInIndex], "", testSourceIP)
		return confirmError
	})
	checkOneSuccess(test, confirmErrors, ErrNoUnfinishedSignIn)
	store.checkRowCounts(test, "afterwards", map[string]int{
		"sessions": 1, "authenticators": 1, "secrets": 1, "recovery_codes": 10, "unfinished_sign_ins": 0, "authenticator_setups": 0,
	})
	winner := slices.Index(confirmErrors, nil)
	if winner < 0 {
		return
	}
	if codeError := store.enterCode(store.beginSetup(test, user), recoveryCode(test, signIns[winner].RecoveryCodes[0])); codeError != nil {
		test.Errorf("a recovery code of the first one gives %v, want success", codeError)
	}
	for _, entry := range store.auditEntries(test, signInCount) {
		// A request that looks for its setup only after that has ended isn't an attempt.
		if entry.Action == "second_factor.first_code_refused" && entry.Details["signInEnded"] != true {
			test.Errorf("audited %+v, want it to say that the sign-in had ended", entry)
		}
	}
}

// AC-6, decisions: the first code that is sent several times at once for one sign-in
// begins one session.
func TestAFirstCodeThatIsSentTwiceSignsInOnce(test *testing.T) {
	store := newTestStore(test)
	store.openConnections(test, 16)
	unfinished := store.completeSetup(test)
	code := store.firstCode(test, unfinished)
	confirmErrors := runAtOnce(8, func(int) error { return store.confirmSetupFrom(testSourceIP, unfinished, code) })
	checkOneSuccess(test, confirmErrors, ErrNoUnfinishedSignIn)
	store.checkRowCounts(test, "afterwards", map[string]int{"sessions": 1, "authenticators": 1, "recovery_codes": 10})
}

// AC-14: without its audit entry the password starts no setup, and the first code neither
// turns the second factor on nor gives a session. It can be used afterwards. A wrong one
// gives the error of the audit log.
func TestAnUnauditedSetupStepFails(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	unfinished := store.beginSetup(test, store.addUser(test, "Olga", RoleAdmin))
	code, wrongCode := store.firstCode(test, unfinished), store.wrongFirstCode(test, unfinished)
	store.breakAuditLog(test)
	for name, stepError := range map[string]error{
		"the password":       store.signIn("Olga", testPassword),
		"a wrong first code": store.confirmSetupFrom(testSourceIP, unfinished, wrongCode),
		"the first code":     store.confirmSetupFrom(testSourceIP, unfinished, code),
	} {
		if stepError == nil || errors.Is(stepError, ErrWrongCode) || errors.Is(stepError, ErrWrongPassword) {
			test.Errorf("%s without its audit entry gives %v, want the error of the audit log", name, stepError)
		}
	}
	store.checkRowCounts(test, "without audit entries", map[string]int{
		"unfinished_sign_ins": 1, "authenticator_setups": 1, "secrets": 1, "sessions": 0, "authenticators": 0, "recovery_codes": 0,
	})
	if _, repairError := store.auditDatabase.ExecContext(testContext, "ALTER TABLE moved_entries RENAME TO audit_entries"); repairError != nil {
		test.Fatal(repairError)
	}
	if confirmError := store.confirmSetupFrom(testSourceIP, unfinished, code); confirmError != nil {
		test.Errorf("the first code then gives %v, want success", confirmError)
	}
}

// AC-15: what a sign-in is setting up is in elohim.db only encrypted, and neither its
// secret, its codes, the recovery codes nor a token is in the logs.
func TestTheSetupStepLeavesNoSecrets(test *testing.T) {
	store := newTestStore(test)
	unfinished := store.completeSetup(test)
	wrongCode := store.wrongFirstCode(test, unfinished)
	if confirmError := store.confirmSetupFrom(testSourceIP, unfinished, wrongCode); !errors.Is(confirmError, ErrWrongCode) {
		test.Fatal(confirmError)
	}
	valuesBefore := store.allValues(test)
	signIn, secret := store.confirmSignInSetup(test, unfinished)
	storedText := valuesBefore + store.allValues(test) + store.logs.String()
	for name, secretText := range map[string]string{
		"the authenticator's secret": string(secret), "its key": base32.StdEncoding.EncodeToString(secret), "the unfinished sign-in's token": unfinished.Token,
		"the session's token": signIn.Token, "a recovery code": signIn.RecoveryCodes[0], "a recovery code without dashes": strings.ReplaceAll(signIn.RecoveryCodes[0], "-", ""),
	} {
		if strings.Contains(storedText, secretText) {
			test.Errorf("%s is stored or logged", name)
		}
	}
	if !strings.Contains(storedText, unfinished.ID) {
		test.Error("the search doesn't find the ID of the unfinished sign-in, which is there")
	}
}
