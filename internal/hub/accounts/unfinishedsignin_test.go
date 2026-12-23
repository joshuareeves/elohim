package accounts

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/audit"
)

// Tests for spec m2/second-factor; AC numbers refer to it.

// checkUnfinished checks whether the token still has an unfinished sign-in.
func (store *testStore) checkUnfinished(test *testing.T, situation, token string, wantFound bool) {
	test.Helper()
	_, lookupError := store.UnfinishedSignIn(context.Background(), token)
	if wantFound && lookupError != nil {
		test.Errorf("%s the unfinished sign-in gives %v, want it found", situation, lookupError)
	}
	if !wantFound && !errors.Is(lookupError, ErrNoUnfinishedSignIn) {
		test.Errorf("%s the unfinished sign-in gives %v, want %v", situation, lookupError, ErrNoUnfinishedSignIn)
	}
}

// AC-1, AC-14: the right password gives an unfinished sign-in, whose token is no
// session's, and a code of either kind turns that into a session. The session that
// the browser had ends only then. Both steps are audited: the first without a user
// as the actor, the second with the new session and the kind of code.
func TestACodeTurnsAnUnfinishedSignInIntoASession(test *testing.T) {
	for _, testCase := range []struct {
		kind              CodeKind
		wantCodesLeft     int
		wantDetailsOfKind string
	}{{CodeFromAuthenticator, 10, "authenticator"}, {CodeFromRecovery, 9, "recoveryCode"}} {
		test.Run(string(testCase.kind), func(test *testing.T) {
			store := newTestStore(test)
			user := store.addProtectedUser(test, "Olga", RoleAdmin)
			openSignIn := store.signInAgain(test, user.User)
			skippedCount := len(store.auditEntries(test, 0))
			code := store.currentCode(test, user)
			if testCase.kind == CodeFromRecovery {
				code = recoveryCode(test, user.recoveryCodes[3])
			}

			result, passwordError := store.SignIn(context.Background(), Credentials{Username: "olga", Password: testPassword}, Replaced{SessionID: openSignIn.Session.ID}, testSourceIP)
			if passwordError != nil || result.UnfinishedSignIn == nil || result.Token != "" || result.Session != (Session{}) {
				test.Fatalf("the right password gives %+v (%v), want only an unfinished sign-in", result, passwordError)
			}
			unfinished := *result.UnfinishedSignIn
			if !tokenForm.MatchString(unfinished.Token) || unfinished.User != user.User {
				test.Errorf("the unfinished sign-in is %+v, want a token of 32 bytes and the user", unfinished)
			}
			store.checkSession(test, unfinished.Token, true, store.current, false)
			store.checkSession(test, openSignIn.Token, false, store.current, true)
			if foundSignIn, lookupError := store.UnfinishedSignIn(context.Background(), unfinished.Token); lookupError != nil || foundSignIn.ID != unfinished.ID || foundSignIn.User != user.User {
				test.Errorf("the token leads to %+v (%v), want %+v", foundSignIn, lookupError, unfinished.UnfinishedSignIn)
			}
			reportedCount := len(store.reportedSessionIDs)

			signIn, codeError := store.EnterCode(context.Background(), unfinished.UnfinishedSignIn, code, openSignIn.Session.ID, testSourceIP)
			if codeError != nil {
				test.Fatal(codeError)
			}
			if signIn.UsedKind != testCase.kind || signIn.RecoveryCodesLeft != testCase.wantCodesLeft {
				test.Errorf("the sign-in says %s and %d recovery codes, want %s and %d", signIn.UsedKind, signIn.RecoveryCodesLeft, testCase.kind, testCase.wantCodesLeft)
			}
			store.checkSession(test, signIn.Token, true, store.current, true)
			store.checkSession(test, openSignIn.Token, false, store.current, false)
			if reported := store.reportedSessionIDs[reportedCount:]; !reflect.DeepEqual(reported, []string{openSignIn.Session.ID}) {
				test.Errorf("reported as ended are %q, want only the session that the browser had", reported)
			}
			store.checkUnfinished(test, "once completed,", unfinished.Token, false)

			want := []audit.Entry{
				{
					ActorType: audit.ActorAnonymous, Action: "sign_in.password_accepted", TargetType: "user", TargetID: user.ID, TargetName: "Olga",
					Result: audit.ResultSuccess, SourceIP: testSourceIP, Details: map[string]any{"unfinishedSignIn": unfinished.ID},
				},
				{
					ActorType: audit.ActorUser, ActorID: user.ID, ActorName: "Olga", Action: "sign_in.completed",
					TargetType: "user", TargetID: user.ID, TargetName: "Olga", Result: audit.ResultSuccess, SourceIP: testSourceIP, SessionID: signIn.Session.ID,
					Details: map[string]any{"unfinishedSignIn": unfinished.ID, "replacedSession": openSignIn.Session.ID, "code": testCase.wantDetailsOfKind},
				},
			}
			if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, want) {
				test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
			}
		})
	}
}

// AC-3: an unfinished sign-in ends five minutes after the password, not later if the
// clock is set back, and a code does nothing then. The next one deletes it.
func TestAnUnfinishedSignInRunsOut(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	startedAt := store.current
	unfinished := store.beginSignIn(test, user)
	for _, testCase := range []struct {
		name      string
		elapsed   time.Duration
		wantFound bool
	}{
		{"just before the end", 5*time.Minute - time.Millisecond, true},
		{"after five minutes", 5 * time.Minute, false},
		{"with the clock set back", -time.Millisecond, false},
	} {
		store.current = startedAt.Add(testCase.elapsed)
		store.checkUnfinished(test, testCase.name, unfinished.Token, testCase.wantFound)
		if !testCase.wantFound {
			if codeError := store.enterCode(unfinished, recoveryCode(test, user.recoveryCodes[0])); !errors.Is(codeError, ErrNoUnfinishedSignIn) {
				test.Errorf("%s a code gives %v, want %v", testCase.name, codeError, ErrNoUnfinishedSignIn)
			}
		}
	}
	if codesLeft := store.countRows(test, "recovery_codes"); codesLeft != 10 {
		test.Errorf("%d recovery codes are left, want all: none signed anyone in", codesLeft)
	}
	for _, elapsed := range []time.Duration{-time.Millisecond, time.Hour} {
		store.current = startedAt.Add(elapsed)
		store.beginSignIn(test, user)
		if rowCount := store.countRows(test, "unfinished_sign_ins"); rowCount != 1 {
			test.Errorf("%d unfinished sign-ins are stored %v later, want only the new one", rowCount, elapsed)
		}
	}
}

// Decisions: a new unfinished sign-in ends the one that its request came with, and so
// does starting over. Others of the user stay.
func TestAnUnfinishedSignInIsReplacedInItsBrowser(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user, viewer := store.addProtectedUser(test, "Olga", RoleAdmin), store.addUser(test, "Vera", RoleViewer)
	otherBrowsersSignIn, first := store.beginSignIn(test, user), store.beginSignIn(test, user)
	result, signInError := store.SignIn(testContext, Credentials{Username: "Olga", Password: testPassword}, Replaced{SignInToken: first.Token}, testSourceIP)
	if signInError != nil {
		test.Fatal(signInError)
	}
	second := result.UnfinishedSignIn
	if second == nil {
		test.Fatalf("the right password gives %+v, want an unfinished sign-in", result)
	}
	store.checkUnfinished(test, "once replaced,", first.Token, false)
	store.checkUnfinished(test, "as the new one,", second.Token, true)

	if _, wrongError := store.SignIn(testContext, Credentials{Username: "Olga", Password: wrongPassword}, Replaced{SignInToken: second.Token}, testSourceIP); !errors.Is(wrongError, ErrWrongPassword) {
		test.Fatal(wrongError)
	}
	store.checkUnfinished(test, "after a wrong password,", second.Token, true)
	if _, viewerError := store.SignIn(testContext, Credentials{Username: viewer.Username, Password: testPassword}, Replaced{SignInToken: second.Token}, testSourceIP); viewerError != nil {
		test.Fatal(viewerError)
	}
	store.checkUnfinished(test, "after another user has signed in,", second.Token, false)

	third := store.beginSignIn(test, user)
	for range 2 {
		if endError := store.StartOver(testContext, third.UnfinishedSignIn); endError != nil {
			test.Errorf("starting over gives %v", endError)
		}
	}
	store.checkUnfinished(test, "after starting over,", third.Token, false)
	store.checkUnfinished(test, "in another browser,", otherBrowsersSignIn.Token, true)
}

// AC-3: every change of the password or of the second factor ends the user's
// unfinished sign-ins, and nobody else's.
func TestAChangeEndsTheUnfinishedSignIns(test *testing.T) {
	for name, change := range map[string]func(test *testing.T, store *testStore, user protectedUser) error{
		"changing the password": func(_ *testing.T, store *testStore, user protectedUser) error {
			return store.ChangePassword(context.Background(), user.session, PasswordChange{CurrentPassword: testPassword, NewPassword: newPassword}, testSourceIP)
		},
		"replacing the authenticator": func(test *testing.T, store *testStore, user protectedUser) error {
			if startError := store.StartReplacing(context.Background(), user.session, store.currentCode(test, user), testSourceIP); startError != nil {
				return startError
			}
			_, confirmError := store.ConfirmAuthenticator(context.Background(), user.session, codeOfSecret(test, store.shownSecret(test, user.session), store.current), testSourceIP)
			return confirmError
		},
		"new recovery codes": func(test *testing.T, store *testStore, user protectedUser) error {
			_, renewError := store.RenewRecoveryCodes(context.Background(), user.session, store.currentCode(test, user), testSourceIP)
			return renewError
		},
		"turning it off": func(test *testing.T, store *testStore, user protectedUser) error {
			return store.TurnOffSecondFactor(context.Background(), user.session, store.currentCode(test, user), testSourceIP)
		},
	} {
		test.Run(name, func(test *testing.T) {
			store := newTestStore(test)
			user, otherUser := store.addProtectedUser(test, "Vera", RoleViewer), store.addProtectedUser(test, "Olga", RoleAdmin)
			first, second, otherUsersSignIn := store.beginSignIn(test, user), store.beginSignIn(test, user), store.beginSignIn(test, otherUser)
			if changeError := change(test, store, user); changeError != nil {
				test.Fatal(changeError)
			}
			for _, unfinished := range []StartedSignIn{first, second} {
				store.checkUnfinished(test, "afterwards", unfinished.Token, false)
				if codeError := store.enterCode(unfinished, recoveryCode(test, user.recoveryCodes[0])); !errors.Is(codeError, ErrNoUnfinishedSignIn) {
					test.Errorf("a code for it gives %v, want %v", codeError, ErrNoUnfinishedSignIn)
				}
			}
			store.checkUnfinished(test, "another user's", otherUsersSignIn.Token, true)
		})
	}
}

// Decisions: the transaction that begins a session also decides whether a step is
// missing. A sign-in whose password was checked before its user turned the second
// factor on gets no session.
func TestASignInUnderWayNeedsTheNewSecondFactor(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	session := store.signInAgain(test, user).Session
	_, hash, readError := store.userWithHash(context.Background(), "Vera")
	if startError := store.StartTurningOn(context.Background(), session, testPassword, testSourceIP); readError != nil || startError != nil {
		test.Fatal(errors.Join(readError, startError))
	}
	if _, confirmError := store.ConfirmAuthenticator(context.Background(), session, codeOfSecret(test, store.shownSecret(test, session), store.current), testSourceIP); confirmError != nil {
		test.Fatal(confirmError)
	}
	result, passwordError := store.followPassword(context.Background(), user, hash, Replaced{}, testSourceIP, false)
	if passwordError != nil || result.UnfinishedSignIn == nil || result.Token != "" {
		test.Errorf("the sign-in under way gives %+v (%v), want an unfinished one", result, passwordError)
	}
}

// Decisions: a step says how long there is time for it, and which wait a code from
// the caller's address would run into: the longer one of the user's codes and of the
// address. An allowance of the address hides it.
func TestAStepShowsItsWait(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	unfinished := store.beginSignIn(test, user)
	store.current = store.current.Add(time.Minute)
	checkStep := func(situation, sourceIP string, wantWait WaitError) {
		test.Helper()
		step, stepError := store.Step(context.Background(), unfinished.UnfinishedSignIn, sourceIP)
		if want := (SignInStep{Name: StepCode, User: user.User, Remaining: 4 * time.Minute, Wait: wantWait}); stepError != nil || step != want {
			test.Errorf("%s: the step is %+v (%v), want %+v", situation, step, stepError, want)
		}
	}
	checkStep("without failures", testSourceIP, WaitError{})
	store.failCodes(test, user, 5)
	checkStep("after five wrong codes", testSourceIP, WaitError{Remaining: time.Minute, IsForCodes: true})
	store.failFrom(test, testSourceIP, 20)
	checkStep("from a waiting address", testSourceIP, WaitError{Remaining: 15 * time.Minute, IsForCodes: true})
	store.runOnMainDatabase(test, "DELETE FROM code_guesses")
	checkStep("with only the address waiting", testSourceIP, WaitError{Remaining: 15 * time.Minute})
	checkStep("from another address", "192.0.2.8", WaitError{})
	store.allow(test, testSourceIP)
	checkStep("from an allowed address", testSourceIP, WaitError{})
	if _, failureCount := store.countAllowances(test); failureCount != 0 {
		test.Errorf("%d failures count for the allowance, want 0: looking is no attempt", failureCount)
	}
}

// AC-2: of many requests at once with the same code, each with an unfinished sign-in
// of its own, exactly one signs in, for a code of the app and a recovery code.
func TestACodeSignsInOnlyOnce(test *testing.T) {
	const requestCount = 4 // one less than what makes the user's codes wait
	for _, kind := range []CodeKind{CodeFromAuthenticator, CodeFromRecovery} {
		test.Run(string(kind), func(test *testing.T) {
			store := newTestStore(test)
			user := store.addProtectedUser(test, "Olga", RoleAdmin)
			store.openConnections(test, 16)
			code := store.currentCode(test, user)
			if kind == CodeFromRecovery {
				code = recoveryCode(test, user.recoveryCodes[0])
			}
			signIns := make([]StartedSignIn, 0, requestCount)
			for range requestCount {
				signIns = append(signIns, store.beginSignIn(test, user))
			}
			codeErrors := runAtOnce(requestCount, func(requestIndex int) error { return store.enterCode(signIns[requestIndex], code) })
			checkOneSuccess(test, codeErrors, ErrWrongCode)
			// None of the others can use it afterwards either, and it did nothing for them.
			if codeError := store.enterCode(store.beginSignIn(test, user), code); !errors.Is(codeError, ErrWrongCode) {
				test.Errorf("the used code gives %v, want %v", codeError, ErrWrongCode)
			}
			if sessionCount := store.countRows(test, "sessions"); sessionCount != 2 {
				test.Errorf("%d sessions are stored, want the one from before and one new one", sessionCount)
			}
		})
	}
}

// AC-1, AC-2, decisions: of many requests at once for the same unfinished sign-in, each
// with a recovery code of its own, exactly one signs in, and only its code is used up.
// The entries of the others say that the sign-in had ended, and not that their codes
// were wrong.
func TestAnUnfinishedSignInIsCompletedOnlyOnce(test *testing.T) {
	const requestCount = 4
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	store.openConnections(test, 16)
	unfinished := store.beginSignIn(test, user)
	codeErrors := runAtOnce(requestCount, func(requestIndex int) error {
		return store.enterCode(unfinished, recoveryCode(test, user.recoveryCodes[requestIndex]))
	})
	checkOneSuccess(test, codeErrors, ErrNoUnfinishedSignIn)
	if codesLeft := store.countRows(test, "recovery_codes"); codesLeft != 9 {
		test.Errorf("%d recovery codes are left, want 9", codesLeft)
	}
	wantEntry := wrongCodeEntry(user.User, unfinished.ID, testSourceIP)
	wantEntry.Details["signInEnded"] = true
	if failures := store.failedSignIns(test); !reflect.DeepEqual(failures, slices.Repeat([]audit.Entry{wantEntry}, requestCount-1)) {
		test.Errorf("audited as failed\n%+v\nwant %d times\n%+v", failures, requestCount-1, wantEntry)
	}
}

// failedSignIns returns the audit entries of the sign-ins that failed.
func (store *testStore) failedSignIns(test *testing.T) []audit.Entry {
	test.Helper()
	return slices.DeleteFunc(store.auditEntries(test, 0), func(entry audit.Entry) bool { return entry.Action != "sign_in.failed" })
}

// Decisions: when the same code is sent several times at once for one unfinished
// sign-in, one signs in. The entry of another says that the sign-in had ended if that
// is what it was refused for, and otherwise that the code was used already.
func TestACodeThatIsSentTwiceSignsInOnce(test *testing.T) {
	const requestCount = 4
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	store.openConnections(test, 16)
	unfinished, code := store.beginSignIn(test, user), store.currentCode(test, user)
	successCount, refusedAsEndedCount := 0, 0
	for _, codeError := range runAtOnce(requestCount, func(int) error { return store.enterCode(unfinished, code) }) {
		switch {
		case codeError == nil:
			successCount++
		case errors.Is(codeError, ErrNoUnfinishedSignIn):
			refusedAsEndedCount++
		case !errors.Is(codeError, ErrWrongCode):
			test.Errorf("a request gives %v, want %v or %v", codeError, ErrNoUnfinishedSignIn, ErrWrongCode)
		}
	}
	failures := store.failedSignIns(test)
	auditedAsEndedCount := 0
	for _, entry := range failures {
		if entry.Details["signInEnded"] == true {
			auditedAsEndedCount++
		}
	}
	if successCount != 1 || len(failures) != requestCount-1 || auditedAsEndedCount != refusedAsEndedCount {
		test.Errorf("%d requests succeeded and %d were audited as failed, %d of them for a sign-in that had ended; want 1, %d and %d",
			successCount, len(failures), auditedAsEndedCount, requestCount-1, refusedAsEndedCount)
	}
}

// Decisions: a right code for an unfinished sign-in that another request has just ended
// counts as a guess, and its entry says why it failed. A wrong one's doesn't.
func TestACodeForAnEndedSignInIsAudited(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	unfinished := store.beginSignIn(test, user)
	if endError := store.StartOver(context.Background(), unfinished.UnfinishedSignIn); endError != nil {
		test.Fatal(endError)
	}
	wantEntries := make([]audit.Entry, 0, 3)
	for _, testCase := range []struct {
		code    Code
		isRight bool
	}{{store.currentCode(test, user), true}, {recoveryCode(test, user.recoveryCodes[0]), true}, {wrongRecoveryCode, false}} {
		if codeError := store.enterCode(unfinished, testCase.code); !errors.Is(codeError, ErrNoUnfinishedSignIn) {
			test.Errorf("a code for a sign-in that has ended gives %v, want %v", codeError, ErrNoUnfinishedSignIn)
		}
		wantEntry := wrongCodeEntry(user.User, unfinished.ID, testSourceIP)
		wantEntry.Details["code"] = string(testCase.code.kind)
		if testCase.isRight {
			wantEntry.Details["signInEnded"] = true
		}
		wantEntries = append(wantEntries, wantEntry)
	}
	if failures := store.failedSignIns(test); !reflect.DeepEqual(failures, wantEntries) {
		test.Errorf("audited as failed\n%+v\nwant\n%+v", failures, wantEntries)
	}
	store.failCodes(test, user, 2)
	checkCodeWait(test, "after three for the ended sign-in and two wrong ones", store.enterCode(store.beginSignIn(test, user), store.currentCode(test, user)), time.Minute)
}

// runAtOnce calls act this many times at once, and returns what the calls gave.
func runAtOnce(callCount int, act func(callIndex int) error) []error {
	actErrors := make([]error, callCount)
	startSignal := make(chan struct{})
	var calls sync.WaitGroup
	for callIndex := range callCount {
		calls.Go(func() {
			<-startSignal
			actErrors[callIndex] = act(callIndex)
		})
	}
	close(startSignal)
	calls.Wait()
	return actErrors
}

// checkOneSuccess checks that one of the calls succeeded and the others gave
// wantError.
func checkOneSuccess(test *testing.T, actErrors []error, wantError error) {
	test.Helper()
	successCount := 0
	for _, actError := range actErrors {
		if actError == nil {
			successCount++
		} else if !errors.Is(actError, wantError) {
			test.Errorf("a call gives %v, want %v", actError, wantError)
		}
	}
	if successCount != 1 {
		test.Errorf("%d of %d calls at once succeeded, want 1", successCount, len(actErrors))
	}
}

// AC-14: a step that can't be audited changes nothing: the password gives no
// unfinished sign-in, and a code no session, and it can be used afterwards.
func TestAnUnauditedStepFails(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	unfinished := store.beginSignIn(test, user)
	code := store.currentCode(test, user)
	store.breakAuditLog(test)
	if passwordError := store.signIn("Olga", testPassword); passwordError == nil || errors.Is(passwordError, ErrWrongPassword) {
		test.Errorf("a password without its audit entry gives %v, want the error of the audit log", passwordError)
	}
	if codeError := store.enterCode(unfinished, code); codeError == nil || errors.Is(codeError, ErrWrongCode) {
		test.Errorf("a code without its audit entry gives %v, want the error of the audit log", codeError)
	}
	if rowCount, sessionCount := store.countRows(test, "unfinished_sign_ins"), store.countRows(test, "sessions"); rowCount != 1 || sessionCount != 1 {
		test.Errorf("%d unfinished sign-ins and %d sessions are stored, want the ones from before", rowCount, sessionCount)
	}
	if _, repairError := store.auditDatabase.ExecContext(context.Background(), "ALTER TABLE moved_entries RENAME TO audit_entries"); repairError != nil {
		test.Fatal(repairError)
	}
	if codeError := store.enterCode(unfinished, code); codeError != nil {
		test.Errorf("the code then gives %v, want success", codeError)
	}
}

// Decisions: deleting a user or a session takes the secrets of their authenticators
// with it, whoever deletes them.
func TestSecretsGoWithTheirUserAndSession(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	if startError := store.StartReplacing(context.Background(), user.session, store.currentCode(test, user), testSourceIP); startError != nil {
		test.Fatal(startError)
	}
	if secretCount := store.countRows(test, "secrets"); secretCount != 2 {
		test.Fatalf("%d secrets are stored, want the authenticator's and the setup's", secretCount)
	}
	if signOutError := store.SignOut(context.Background(), user.session, testSourceIP); signOutError != nil {
		test.Fatal(signOutError)
	}
	if secretCount := store.countRows(test, "secrets"); secretCount != 1 {
		test.Errorf("%d secrets are stored after signing out, want only the authenticator's", secretCount)
	}
	store.beginSignIn(test, user)
	store.failCodes(test, user, 1)
	store.runOnMainDatabase(test, "DELETE FROM users")
	for _, tableName := range []string{"secrets", "authenticators", "authenticator_setups", "recovery_codes", "code_guesses", "unfinished_sign_ins"} {
		if rowCount := store.countRows(test, tableName); rowCount != 0 {
			test.Errorf("%s has %d rows without a user, want none", tableName, rowCount)
		}
	}
}
