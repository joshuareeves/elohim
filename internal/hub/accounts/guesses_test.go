package accounts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/audit"
)

// Tests for spec m2/second-factor; AC numbers refer to it.

// wrongCodeEntry is the audit entry for a wrong recovery code at a sign-in.
func wrongCodeEntry(user User, unfinishedID, sourceIP string) audit.Entry {
	return audit.Entry{
		ActorType: audit.ActorAnonymous, Action: "sign_in.failed", TargetType: "user", TargetID: user.ID, TargetName: user.Username,
		Result: audit.ResultFailure, SourceIP: sourceIP, Details: map[string]any{"code": "recoveryCode", "unfinishedSignIn": unfinishedID},
	}
}

// codeWaitEntry is the audit entry for a wait of the user's codes.
func codeWaitEntry(user User, sourceIP string, waitSeconds float64) audit.Entry {
	return audit.Entry{
		ActorType: audit.ActorSystem, Action: "code.wait_started", TargetType: "user", TargetID: user.ID, TargetName: user.Username,
		Result: audit.ResultSuccess, SourceIP: sourceIP, Details: map[string]any{"waitSeconds": waitSeconds},
	}
}

// AC-4: the fifth wrong code in a row starts a wait of a minute, which doubles with
// each one after it, up to an hour. Both kinds of code count, at sign-in and on the
// account page, from any address and in any unfinished sign-in. The right code
// doesn't help during a wait, and clears the count after it. The count outlives a
// restart, and doesn't fade.
func TestWrongCodesMakeTheUserWait(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	guesses := []struct {
		name  string
		guess func(code Code) error
	}{
		{"signing in", func(code Code) error {
			return store.enterCodeFrom(fmt.Sprintf("198.51.100.%d", store.current.Unix()%250), store.beginSignIn(test, user), code)
		}},
		{"replacing", func(code Code) error { return store.StartReplacing(testContext, user.session, code, testSourceIP) }},
		{"new recovery codes", func(code Code) error {
			_, renewError := store.RenewRecoveryCodes(testContext, user.session, code, testSourceIP)
			return renewError
		}},
	}
	guessWrongly := func(guessNumber int) {
		test.Helper()
		wrongCode := store.wrongCode(test, user)
		if guessNumber%2 == 0 {
			wrongCode = wrongRecoveryCode
		}
		way := guesses[guessNumber%len(guesses)]
		if guessError := way.guess(wrongCode); !errors.Is(guessError, ErrWrongCode) {
			test.Errorf("wrong code %d, for %s, gives %v, want %v", guessNumber, way.name, guessError, ErrWrongCode)
		}
	}
	for guessNumber := 1; guessNumber <= 4; guessNumber++ {
		guessWrongly(guessNumber)
		store.current = store.current.Add(300 * 24 * time.Hour)
		user.session = store.signInAgain(test, user.User).Session
		store.Store = NewStore(store.mainDatabase, store.keyVault, store.auditLog, store.now, store.logger, store.reportEnded)
	}
	for waitNumber, wantMinutes := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60, 60} {
		guessWrongly(5 + waitNumber)
		for _, way := range guesses {
			checkCodeWait(test, "a recovery code during the wait, for "+way.name, way.guess(recoveryCode(test, user.recoveryCodes[0])), wantMinutes*time.Minute)
		}
		store.current = store.current.Add(wantMinutes*time.Minute - time.Millisecond)
		checkCodeWait(test, "just before the end", guesses[0].guess(store.currentCode(test, user)), time.Millisecond)
		store.current = store.current.Add(time.Millisecond)
	}
	if signInError := guesses[0].guess(store.currentCode(test, user)); signInError != nil {
		test.Fatalf("the right code after the wait gives %v, want success", signInError)
	}
	store.failCodes(test, user, 5)
	checkCodeWait(test, "after a right code and five wrong ones", guesses[0].guess(store.currentCode(test, user)), time.Minute)
}

// AC-4: failed passwords neither change the count nor make a code wait, and wrong
// codes don't make the password wait, so that nobody learns of them without it.
func TestPasswordsAndCodesCountApart(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	unfinished := store.beginSignIn(test, user)
	store.failCodes(test, user, 4)
	for failureNumber := range 5 {
		if signInError := store.signInFrom(fmt.Sprintf("203.0.113.%d", failureNumber), "Olga", wrongPassword); !errors.Is(signInError, ErrWrongPassword) {
			test.Fatalf("a wrong password after wrong codes gives %v, want %v", signInError, ErrWrongPassword)
		}
	}
	checkWait(test, "the username", store.signIn("Olga", testPassword), time.Minute)
	if codeError := store.enterCode(unfinished, wrongRecoveryCode); !errors.Is(codeError, ErrWrongCode) {
		test.Errorf("the fifth wrong code gives %v, want %v", codeError, ErrWrongCode)
	}
	checkCodeWait(test, "after the fifth wrong code", store.enterCode(unfinished, store.currentCode(test, user)), time.Minute)
	store.current = store.current.Add(time.Minute)
	if codeError := store.enterCode(unfinished, wrongRecoveryCode); !errors.Is(codeError, ErrWrongCode) {
		test.Fatal(codeError)
	}
	if signInError := store.signIn("Olga", testPassword); signInError != nil {
		test.Errorf("the right password while the codes wait gives %v, want an unfinished sign-in", signInError)
	}
}

// AC-4: of many guesses at once, from several addresses and unfinished sign-ins and on
// the account page, five are checked, and after the wait one.
func TestSimultaneousWrongCodesAreLimited(test *testing.T) {
	const guessCount = 40
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	store.openConnections(test, 16)
	signIns := make([]StartedSignIn, 0, 8)
	for range cap(signIns) {
		signIns = append(signIns, store.beginSignIn(test, user))
	}
	wrongCode := store.wrongCode(test, user)
	for _, wantChecked := range []int{5, 1} {
		guessErrors := runAtOnce(guessCount, func(guessIndex int) error {
			if guessIndex%5 == 0 {
				return store.StartReplacing(context.Background(), user.session, wrongRecoveryCode, testSourceIP)
			}
			return store.enterCodeFrom(fmt.Sprintf("198.51.100.%d", guessIndex%10), signIns[guessIndex%len(signIns)], wrongCode)
		})
		checkedCount := 0
		for _, guessError := range guessErrors {
			if errors.Is(guessError, ErrWrongCode) {
				checkedCount++
			} else if wait, isWait := errors.AsType[*WaitError](guessError); !isWait || !wait.IsForCodes || wait.Remaining <= 0 {
				test.Errorf("a guess gives %v, want a wrong code or a wait", guessError)
			}
		}
		if checkedCount != wantChecked {
			test.Errorf("%d of %d guesses at once were checked, want %d", checkedCount, guessCount, wantChecked)
		}
		store.current = store.current.Add(time.Minute)
	}
}

// Decisions: a wait never lasts longer than its own length from now, also if the
// hub's clock is set back, and then it doesn't end at once either.
func TestSettingTheClockBackDoesNotLengthenAWait(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	store.failCodes(test, user, 5)
	store.current = store.current.Add(-24 * time.Hour)
	unfinished := store.beginSignIn(test, user)
	code := recoveryCode(test, user.recoveryCodes[0])
	checkCodeWait(test, "with the clock set back", store.enterCode(unfinished, code), time.Minute)
	store.current = store.current.Add(time.Minute)
	if codeError := store.enterCode(unfinished, code); codeError != nil {
		test.Errorf("a recovery code a minute later gives %v, want success", codeError)
	}
}

// AC-2, decisions: if the hub's clock is set back, codes of the app are refused until
// it catches up, or used ones would work again. Recovery codes work.
func TestSettingTheClockBackBringsNoCodeBack(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	usedCode := store.currentCode(test, user)
	if codeError := store.enterCode(store.beginSignIn(test, user), usedCode); codeError != nil {
		test.Fatal(codeError)
	}
	for setBackIndex, setBack := range []time.Duration{0, 30 * time.Second, time.Hour} {
		store.current = store.current.Add(-setBack)
		for _, code := range []Code{usedCode, store.currentCode(test, user)} {
			if codeError := store.enterCode(store.beginSignIn(test, user), code); !errors.Is(codeError, ErrWrongCode) {
				test.Errorf("with the clock %v back a code of the app gives %v, want %v", setBack, codeError, ErrWrongCode)
			}
		}
		if codeError := store.enterCode(store.beginSignIn(test, user), recoveryCode(test, user.recoveryCodes[setBackIndex])); codeError != nil {
			test.Errorf("with the clock %v back a recovery code gives %v, want success", setBack, codeError)
		}
	}
}

// AC-2: an earlier code than the last one used isn't accepted, though its time isn't
// over, and the next one is. The code that set the second factor up is a used one.
func TestAnEarlierCodeThanTheLastIsRefused(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleAdmin)
	session := store.signInAgain(test, user).Session
	if startError := store.StartTurningOn(context.Background(), session, testPassword, testSourceIP); startError != nil {
		test.Fatal(startError)
	}
	secret := store.shownSecret(test, session)
	setupCode := codeOfSecret(test, secret, store.current)
	if _, confirmError := store.ConfirmAuthenticator(context.Background(), session, setupCode, testSourceIP); confirmError != nil {
		test.Fatal(confirmError)
	}
	owner := protectedUser{User: user, session: session, secret: secret}
	for _, testCase := range []struct {
		name      string
		shownAt   time.Duration
		wantError error
	}{
		{"the code that set it up", 0, ErrWrongCode},
		{"the one before that", -30 * time.Second, ErrWrongCode},
		{"the next one", 30 * time.Second, nil},
		{"the next one again", 30 * time.Second, ErrWrongCode},
		{"one that is too far away", time.Minute, ErrWrongCode},
	} {
		codeError := store.enterCode(store.beginSignIn(test, owner), codeOfSecret(test, secret, store.current.Add(testCase.shownAt)))
		if !errors.Is(codeError, testCase.wantError) {
			test.Errorf("%s gives %v, want %v", testCase.name, codeError, testCase.wantError)
		}
	}
}

// AC-14, AC-15: each wrong code and the start of each wait are audited and logged,
// with the unfinished sign-in, and attempts during a wait aren't. Nothing of what was
// typed is there.
func TestWrongCodesAreAudited(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	unfinished := store.beginSignIn(test, user)
	skippedCount := len(store.auditEntries(test, 0))
	store.logs.Reset()
	wrongCode := store.wrongCode(test, user)
	wantEntries := make([]audit.Entry, 0, 6)
	for guessNumber := range 5 {
		wantEntry := wrongCodeEntry(user.User, unfinished.ID, testSourceIP)
		typedCode := wrongRecoveryCode
		if guessNumber%2 == 0 {
			typedCode, wantEntry.Details["code"] = wrongCode, "authenticator"
		}
		if codeError := store.enterCode(unfinished, typedCode); !errors.Is(codeError, ErrWrongCode) {
			test.Fatalf("a wrong code gives %v, want %v", codeError, ErrWrongCode)
		}
		wantEntries = append(wantEntries, wantEntry)
	}
	wantEntries = append(wantEntries, codeWaitEntry(user.User, testSourceIP, 60))
	for range 10 {
		checkCodeWait(test, "a code during the wait", store.enterCode(unfinished, wrongRecoveryCode), time.Minute)
	}
	entries := store.auditEntries(test, skippedCount)
	if !reflect.DeepEqual(entries, wantEntries) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, wantEntries)
	}
	logs := store.logs.String()
	if lineCount := strings.Count(logs, "\n"); lineCount != 6 || strings.Count(logs, `"level":"WARN"`) != lineCount {
		test.Errorf("logged %d lines, want a warning for each of the six audit entries:\n%s", lineCount, logs)
	}
	for _, typedText := range []string{wrongCode.text, wrongRecoveryCode.text} {
		if strings.Contains(logs, fmt.Sprintf("%q", typedText)) || strings.Contains(fmt.Sprintf("%+v", entries), typedText) {
			test.Errorf("a typed code is in the log or in an audit entry")
		}
	}
}

// Decisions: a code whose client gives up before it is stored stays usable, but counts
// as a guess and is audited. Otherwise a client could guess without a trace.
func TestACodeOfAClientThatGivesUpCounts(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	unfinished := store.beginSignIn(test, user)
	skippedCount := len(store.auditEntries(test, 0))
	code := store.currentCode(test, user)
	wantEntries := make([]audit.Entry, 0, 6)
	for range 5 {
		clientContext, leave := context.WithCancel(context.Background())
		attemptError := store.runCodeAttempt(clientContext, codeAttempt{
			user: user.User, code: code, sourceIP: testSourceIP, isSignIn: true,
			failureEntry: unfinished.auditEntry(signInFailedAction, audit.ResultFailure, testSourceIP),
			claim:        func(*sql.Tx) error { return nil },
			complete: func(*sql.Tx, bool) error {
				leave()
				return nil
			},
		})
		leave()
		// Committing says ErrTxDone if database/sql has already rolled back by then.
		if !errors.Is(attemptError, context.Canceled) && !errors.Is(attemptError, sql.ErrTxDone) {
			test.Fatalf("a client that gives up gets %v, want %v or %v", attemptError, context.Canceled, sql.ErrTxDone)
		}
		wantEntry := wrongCodeEntry(user.User, unfinished.ID, testSourceIP)
		wantEntry.Details["code"], wantEntry.Details["clientGone"] = "authenticator", true
		wantEntries = append(wantEntries, wantEntry)
	}
	wantEntries = append(wantEntries, codeWaitEntry(user.User, testSourceIP, 60))
	if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, wantEntries) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, wantEntries)
	}
	checkCodeWait(test, "the code after five clients gave up", store.enterCode(unfinished, code), time.Minute)
	store.current = store.current.Add(time.Minute)
	if codeError := store.enterCode(unfinished, store.currentCode(test, user)); codeError != nil {
		test.Errorf("the code after the wait gives %v, want success", codeError)
	}
}

// AC-4, decisions: at the code step the limit per address applies too, over the codes
// of several users and failed passwords, and then says that it isn't for the codes. On
// the account page wrong codes count for the address, which never waits there.
func TestWrongCodesCountForTheAddress(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	olga, oleg := store.addProtectedUser(test, "Olga", RoleAdmin), store.addProtectedUser(test, "Oleg", RoleAdmin)
	olgasSignIn, olegsSignIn := store.beginSignIn(test, olga), store.beginSignIn(test, oleg)
	// From another address, so that Olga's codes never have to wait.
	clearingSignIns := []StartedSignIn{store.beginSignIn(test, olga), store.beginSignIn(test, olga), store.beginSignIn(test, olga)}
	store.failFrom(test, testSourceIP, 14)
	for clearIndex, clearingSignIn := range clearingSignIns {
		codeError := store.enterCode(olgasSignIn, wrongRecoveryCode)
		pageError := store.StartReplacing(testContext, olga.session, wrongRecoveryCode, testSourceIP)
		if clearError := store.enterCodeFrom("192.0.2.9", clearingSignIn, recoveryCode(test, olga.recoveryCodes[clearIndex])); clearError != nil {
			test.Fatal(clearError)
		}
		if !errors.Is(codeError, ErrWrongCode) || !errors.Is(pageError, ErrWrongCode) {
			test.Fatalf("wrong codes give %v and %v, want %v", codeError, pageError, ErrWrongCode)
		}
	}
	skippedCount := len(store.auditEntries(test, 0))
	code := recoveryCode(test, oleg.recoveryCodes[0])
	waitError := store.enterCode(olegsSignIn, code)
	checkWait(test, "another user's code from the address", waitError, 15*time.Minute)
	if wait, isWait := errors.AsType[*WaitError](waitError); isWait && wait.IsForCodes {
		test.Error("the wait says that it's for the codes of a user who had no wrong one")
	}
	if entries := store.auditEntries(test, skippedCount); len(entries) != 0 {
		test.Errorf("audited %+v during the wait, want nothing", entries)
	}
	if startError := store.StartReplacing(testContext, oleg.session, code, testSourceIP); startError != nil {
		test.Errorf("a code on the account page from the waiting address gives %v, want success", startError)
	}
	if codeError := store.enterCodeFrom("192.0.2.8", olegsSignIn, recoveryCode(test, oleg.recoveryCodes[1])); codeError != nil {
		test.Errorf("another address gives %v, want success", codeError)
	}
}

// Decisions: the authenticator's secret isn't read during a wait, and nothing is
// written: such attempts have no limit.
func TestACodeDuringAWaitReadsNoSecretAndWritesNothing(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	store.failCodes(test, user, 5)
	unfinished := store.beginSignIn(test, user)
	store.openConnections(test, 2)
	store.runOnMainDatabase(test, "ALTER TABLE secrets RENAME TO moved_secrets")
	connection, connectError := store.mainDatabase.Conn(testContext)
	if connectError != nil {
		test.Fatal(connectError)
	}
	defer func() {
		if closeError := connection.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	// Another connection that wants to write now fails.
	if _, lockError := connection.ExecContext(testContext, "BEGIN IMMEDIATE"); lockError != nil {
		test.Fatal(lockError)
	}
	defer func() {
		if _, unlockError := connection.ExecContext(testContext, "ROLLBACK"); unlockError != nil {
			test.Error(unlockError)
		}
	}()
	code := store.currentCode(test, user)
	checkCodeWait(test, "signing in", store.enterCode(unfinished, code), time.Minute)
	checkCodeWait(test, "replacing", store.StartReplacing(testContext, user.session, code, testSourceIP), time.Minute)
	if step, stepError := store.Step(testContext, unfinished.UnfinishedSignIn, testSourceIP); stepError != nil || step.Wait.Remaining != time.Minute {
		test.Errorf("the step is %+v (%v), want a wait of a minute", step, stepError)
	}
}

// AC-5, AC-14: "login allow" gets past the waits of both steps in one go. A right
// password that a step follows gives its try back and leaves the allowance, which ends
// with the session. Both entries say that a wait was skipped.
func TestAnAllowanceSkipsTheWaitsOfBothSteps(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	store.failCodes(test, user, 5)
	store.failUntilWait(test, "Olga")
	store.failFrom(test, testSourceIP, 20)
	store.allow(test, testSourceIP)
	skippedCount := len(store.auditEntries(test, 0))
	for range 6 {
		store.beginSignIn(test, user)
	}
	unfinished := store.beginSignIn(test, user)
	if allowanceCount, failureCount := store.countAllowances(test); allowanceCount != 1 || failureCount != 0 {
		test.Errorf("%d allowances with %d failures are stored after the password, want the one with none", allowanceCount, failureCount)
	}
	checkCodeWait(test, "another address", store.enterCodeFrom("192.0.2.8", unfinished, store.currentCode(test, user)), time.Minute)
	if codeError := store.enterCode(unfinished, wrongRecoveryCode); !errors.Is(codeError, ErrWrongCode) {
		test.Errorf("a wrong code from the allowed address gives %v, want %v", codeError, ErrWrongCode)
	}
	if codeError := store.enterCode(unfinished, store.currentCode(test, user)); codeError != nil {
		test.Errorf("the code from the allowed address gives %v, want success", codeError)
	}
	if allowanceCount, _ := store.countAllowances(test); allowanceCount != 0 {
		test.Errorf("%d allowances are stored after the sign-in, want none", allowanceCount)
	}
	checkWait(test, "a password after the sign-in", store.signIn("Olga", testPassword), 15*time.Minute)

	entries := store.auditEntries(test, skippedCount)
	actions := make([]string, 0, len(entries))
	for _, entry := range entries {
		actions = append(actions, entry.Action)
		if _, isSkipped := entry.Details["waitSkipped"]; isSkipped != (entry.Action != "code.wait_started") {
			test.Errorf("audited %+v, want it to say that a wait was skipped", entry)
		}
	}
	want := append(slices.Repeat([]string{"sign_in.password_accepted"}, 7), "sign_in.failed", "code.wait_started", "sign_in.completed")
	if !slices.Equal(actions, want) {
		test.Errorf("audited %q, want %q", actions, want)
	}
}

// AC-5: the allowance ends after five failures of either kind, also for guesses sent
// at once, and doesn't cover the account page.
func TestFailuresOfBothStepsEndAnAllowance(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	store.openConnections(test, 16)
	store.failCodes(test, user, 5)
	store.failUntilWait(test, "Olga")
	store.allow(test, testSourceIP)
	checkCodeWait(test, "the account page", store.StartReplacing(context.Background(), user.session, store.currentCode(test, user), testSourceIP), time.Minute)
	unfinished := store.beginSignIn(test, user)
	store.checkFailedFrom(test, "a wrong password", testSourceIP, "Olga", 2)
	codeErrors := runAtOnce(20, func(int) error { return store.enterCode(unfinished, wrongRecoveryCode) })
	checkedCount := 0
	for _, codeError := range codeErrors {
		if errors.Is(codeError, ErrWrongCode) {
			checkedCount++
		} else {
			checkIsWaiting(test, "a code at once with others", codeError)
		}
	}
	if checkedCount != 3 {
		test.Errorf("%d wrong codes were checked after two wrong passwords, want 3", checkedCount)
	}
	checkIsWaiting(test, "the right code after five failures", store.enterCode(unfinished, store.currentCode(test, user)))
	checkIsWaiting(test, "the right password after five failures", store.signIn("Olga", testPassword))
}

// AC-14: a code that isn't accepted, and can't be audited, gives the error of the audit
// log and none that has an answer of its own, whatever was wrong. It still counts.
func TestAnUnauditedWrongCodeFails(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	unfinished, endedSignIn := store.beginSignIn(test, user), store.beginSignIn(test, user)
	endedSession := store.signInAgain(test, user.User).Session
	if endError := errors.Join(
		store.StartOver(context.Background(), endedSignIn.UnfinishedSignIn), store.SignOut(context.Background(), endedSession, testSourceIP),
	); endError != nil {
		test.Fatal(endError)
	}
	code := recoveryCode(test, user.recoveryCodes[0])
	store.breakAuditLog(test)
	for name, codeError := range map[string]error{
		"a wrong recovery code":             store.enterCode(unfinished, wrongRecoveryCode),
		"a wrong code of the app":           store.enterCode(unfinished, store.wrongCode(test, user)),
		"a wrong code on the account page":  store.StartReplacing(context.Background(), user.session, wrongRecoveryCode, testSourceIP),
		"a code for a sign-in that is over": store.enterCode(endedSignIn, code),
		"a code for a session that is over": store.StartReplacing(context.Background(), endedSession, code, testSourceIP),
	} {
		_, isWait := errors.AsType[*WaitError](codeError)
		if codeError == nil || isWait || errors.Is(codeError, ErrWrongCode) || errors.Is(codeError, ErrNoUnfinishedSignIn) || errors.Is(codeError, ErrNoSession) {
			test.Errorf("%s without its audit entry gives %v, want the error of the audit log", name, codeError)
		}
	}
	checkCodeWait(test, "after five", store.enterCode(unfinished, wrongRecoveryCode), time.Minute)
}
