package accounts

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/audit"
)

// checkFailedFrom signs in with a wrong password from the address this many times,
// each of which must get to the check of the password.
func (store *testStore) checkFailedFrom(test *testing.T, situation, sourceIP, username string, failureCount int) {
	test.Helper()
	for failureNumber := 1; failureNumber <= failureCount; failureNumber++ {
		if signInError := store.signInFrom(sourceIP, username, wrongPassword); !errors.Is(signInError, ErrWrongPassword) {
			test.Errorf("%s: failure %d of %d gives %v, want %v", situation, failureNumber, failureCount, signInError, ErrWrongPassword)
		}
	}
}

// countAllowances returns how many allowances are stored, and the failures of them all.
func (store *testStore) countAllowances(test *testing.T) (allowanceCount, failureCount int) {
	test.Helper()
	scanError := store.mainDatabase.QueryRowContext(context.Background(), "SELECT COUNT(*), COALESCE(SUM(failure_count), 0) FROM sign_in_allowances").
		Scan(&allowanceCount, &failureCount)
	if scanError != nil {
		test.Fatal(scanError)
	}
	return allowanceCount, failureCount
}

// skippedWaitEntry is the audit entry for a failed sign-in of the user that
// skipped a wait.
func skippedWaitEntry(user User, sourceIP string) audit.Entry {
	return audit.Entry{
		ActorType: audit.ActorAnonymous, Action: "sign_in.failed", TargetType: "user", TargetID: user.ID, TargetName: user.Username,
		Result: audit.ResultFailure, SourceIP: sourceIP, Details: map[string]any{"waitSkipped": true},
	}
}

// AC-9: a sign-in from the allowed address skips the wait of the username and that
// of the address or its IPv6 network. One from any other address doesn't, also from
// the same network, and gets the answer that it would get without the allowance.
// The first success ends it. The allowance and the sign-in are audited.
func TestAnAllowedAddressSkipsBothWaits(test *testing.T) {
	for _, testCase := range []struct{ name, allowedAddress, otherAddress string }{
		{"IPv4", "192.0.2.7", "192.0.2.8"},
		{"IPv6, the same network", "2001:db8::7", "2001:db8::8"},
		{"IPv6, another network", "2001:db8::7", "2001:db8:0:1::7"},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			store := newTestStore(test)
			user := store.addUser(test, "Olga", RoleViewer)
			store.failUntilWait(test, "Olga")
			for _, address := range []string{testCase.allowedAddress, testCase.otherAddress} {
				if store.limits.addresses.remainingWait(store.limits.address(address).key, store.current) == 0 {
					store.failFrom(test, address, 20)
				}
			}
			store.allow(test, testCase.allowedAddress)

			for _, username := range []string{"Olga", "someone"} {
				checkWait(test, "another address, for "+username, store.signInFrom(testCase.otherAddress, username, testPassword), 15*time.Minute)
			}
			signIn, signInError := store.SignIn(context.Background(), Credentials{Username: "Olga", Password: testPassword}, Replaced{SessionID: "replaced"}, testCase.allowedAddress)
			if signInError != nil {
				test.Fatalf("the allowed address gives %v, want success", signInError)
			}
			checkWait(test, "the allowed address after its success", store.signInFrom(testCase.allowedAddress, "Olga", testPassword), 15*time.Minute)

			want := []audit.Entry{
				{
					ActorType: audit.ActorSystem, Action: "address.allowed", TargetType: "address", TargetID: testCase.allowedAddress,
					Result: audit.ResultSuccess, Details: map[string]any{},
				},
				{
					ActorType: audit.ActorUser, ActorID: user.ID, ActorName: "Olga", Action: "sign_in.completed",
					TargetType: "user", TargetID: user.ID, TargetName: "Olga", Result: audit.ResultSuccess,
					SourceIP: testCase.allowedAddress, SessionID: signIn.Session.ID, Details: map[string]any{"replacedSession": "replaced", "waitSkipped": true},
				},
			}
			if entries := store.auditEntries(test, 0); !reflect.DeepEqual(entries, want) {
				test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
			}
		})
	}
}

// AC-9: the allowance ends after two minutes, and lasts no longer if the clock is
// set back. The next one deletes it.
func TestAnAllowanceEndsAfterTwoMinutes(test *testing.T) {
	store := newTestStore(test)
	allowedAt := store.current
	store.failFrom(test, testSourceIP, 20)
	store.allow(test, testSourceIP)
	store.current = allowedAt.Add(2*time.Minute - time.Millisecond)
	store.checkFailedFrom(test, "just before the end", testSourceIP, "someone", 1)
	store.current = allowedAt.Add(2 * time.Minute)
	checkWait(test, "after two minutes", store.signIn("someone", testPassword), 13*time.Minute)

	store.current = allowedAt.Add(-time.Millisecond)
	checkWait(test, "with the clock set back", store.signIn("someone", testPassword), 15*time.Minute+time.Millisecond)
	store.allow(test, "192.0.2.8")
	if allowanceCount, _ := store.countAllowances(test); allowanceCount != 1 {
		test.Errorf("%d allowances are stored after another one, want only that", allowanceCount)
	}
	store.current = store.current.Add(2 * time.Minute)
	store.allow(test, "192.0.2.9")
	if allowanceCount, _ := store.countAllowances(test); allowanceCount != 1 {
		test.Errorf("%d allowances are stored two minutes later, want only the new one", allowanceCount)
	}
}

// AC-9: the allowance ends after five failures, also ones that needed no allowance,
// and each that did says so in the audit log. They count towards both limits. An
// allowance from another run of the command starts afresh.
func TestAnAllowanceEndsAfterFiveFailures(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleAdmin)
	store.failFrom(test, testSourceIP, 10)
	store.allow(test, testSourceIP)
	store.checkFailedFrom(test, "without a wait", testSourceIP, "nobody", 1)
	store.failUntilWait(test, "Olga")
	skippedCount := len(store.auditEntries(test, 0))
	store.checkFailedFrom(test, "during the wait", testSourceIP, "Olga", 4)
	want := slices.Repeat([]audit.Entry{skippedWaitEntry(user, testSourceIP)}, 4)
	if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
	if firstFailure := store.auditEntries(test, 1)[0]; firstFailure.Action != "sign_in.failed" || len(firstFailure.Details) != 0 {
		test.Errorf("a failure that needed no allowance is audited as %+v, want no word of one", firstFailure)
	}
	// Olga has nine failures by now.
	checkWait(test, "after five failures", store.signIn("Olga", testPassword), 15*time.Minute)
	checkWait(test, "another address", store.signInFrom("192.0.2.8", "Olga", testPassword), 15*time.Minute)

	store.allow(test, testSourceIP)
	store.checkFailedFrom(test, "allowed again", testSourceIP, "Olga", 3)
	store.allow(test, testSourceIP)
	store.checkFailedFrom(test, "allowed again after three failures", testSourceIP, "Olga", 5)
	checkWait(test, "after five failures again", store.signIn("someone", testPassword), 15*time.Minute)
	store.checkFailedFrom(test, "another address, for another username", "192.0.2.8", "someone", 1)
}

// AC-9: a success ends the allowance also if there was no wait to skip, and then
// says nothing of one.
func TestASuccessWithoutAWaitEndsTheAllowance(test *testing.T) {
	store := newTestStore(test)
	store.addUser(test, "Olga", RoleViewer)
	store.allow(test, testSourceIP)
	store.allow(test, "192.0.2.8")
	if signInError := store.signIn("Olga", testPassword); signInError != nil {
		test.Fatal(signInError)
	}
	store.failUntilWait(test, "Olga")
	checkWait(test, "after a success", store.signIn("Olga", testPassword), time.Minute)
	if entry := store.auditEntries(test, 2)[0]; entry.Action != "sign_in.completed" || len(entry.Details) != 0 {
		test.Errorf("audited %+v, want a sign-in without details", entry)
	}
	if signInError := store.signInFrom("192.0.2.8", "Olga", testPassword); signInError != nil {
		test.Errorf("another allowed address then gives %v, want success", signInError)
	}
}

// Decisions: while a sign-in from the allowed address is under way, others see the
// same wait as before, and also once it has succeeded: a wait that changed for a
// moment would show that there is an allowance, and that the username exists. Only a
// failure makes the wait longer, whether or not the username exists.
func TestOthersSeeNothingOfAnAllowedSignIn(test *testing.T) {
	for _, testCase := range []struct {
		name, username, password string
		wantError                error
		wantWait                 time.Duration
	}{
		{"the right password", "Olga", testPassword, nil, time.Minute},
		{"a wrong password", "Olga", wrongPassword, ErrWrongPassword, 2 * time.Minute},
		{"an unknown username", "nobody", testPassword, ErrWrongPassword, 2 * time.Minute},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			store := newTestStore(test)
			store.addUser(test, "Olga", RoleAdmin)
			store.failUntilWait(test, testCase.username)
			store.allow(test, testSourceIP)
			freeTurns := store.fillHashingTurns()
			signInErrors := make(chan error, 1)
			go func() { signInErrors <- store.signIn(testCase.username, testCase.password) }()
			waitForPlaces(test, store.hashing, 3)
			// Only so that an attempt that is let through fails instead of waiting too.
			impatientContext, stopWaiting := context.WithTimeout(context.Background(), time.Second)
			_, otherError := store.SignIn(impatientContext, Credentials{Username: testCase.username, Password: testPassword}, Replaced{}, "192.0.2.8")
			stopWaiting()
			checkWait(test, "another address meanwhile", otherError, time.Minute)
			freeTurns()
			if signInError := nextResult(test, signInErrors); !errors.Is(signInError, testCase.wantError) {
				test.Errorf("the allowed address gets %v, want %v", signInError, testCase.wantError)
			}
			checkWait(test, "another address afterwards", store.signInFrom("192.0.2.8", testCase.username, testPassword), testCase.wantWait)
		})
	}
}

// AC-9: of many guesses at once from the allowed address, five are checked.
func TestSimultaneousGuessesShareAnAllowance(test *testing.T) {
	store := newTestStore(test)
	store.addUser(test, "Olga", RoleAdmin)
	store.openConnections(test, 16)
	store.failUntilWait(test, "Olga")
	store.allow(test, testSourceIP)
	const guessCount = 40
	signInErrors := make([]error, guessCount)
	startSignal := make(chan struct{})
	var guesses sync.WaitGroup
	for guessIndex := range guessCount {
		guesses.Go(func() {
			<-startSignal
			signInErrors[guessIndex] = store.signIn("Olga", wrongPassword)
		})
	}
	close(startSignal)
	guesses.Wait()
	wrongCount := 0
	for _, signInError := range signInErrors {
		if errors.Is(signInError, ErrWrongPassword) {
			wrongCount++
		} else if _, isWait := errors.AsType[*WaitError](signInError); !isWait {
			test.Errorf("a guess gives %v, want a wrong password or a wait", signInError)
		}
	}
	if wrongCount != 5 {
		test.Errorf("%d of %d guesses at once were checked, want 5", wrongCount, guessCount)
	}
}

// giveUpSignIn begins a sign-in from testSourceIP while the hashing turns are taken
// (fillHashingTurns), whose client gives up before its turn.
func (store *testStore) giveUpSignIn(test *testing.T, username string) {
	test.Helper()
	clientContext, leave := context.WithCancel(context.Background())
	defer leave()
	signInErrors := make(chan error, 1)
	go func() {
		_, signInError := store.SignIn(clientContext, Credentials{Username: username, Password: testPassword}, Replaced{}, testSourceIP)
		signInErrors <- signInError
	}()
	waitForPlaces(test, store.hashing, 3)
	leave()
	if signInError := nextResult(test, signInErrors); !errors.Is(signInError, context.Canceled) {
		test.Errorf("a client that gives up gets %v, want %v", signInError, context.Canceled)
	}
}

// Decisions: an attempt that is given up without a wait to skip is audited, too, if
// it counts for an allowance, but not as one that skipped a wait.
func TestAGivenUpAttemptWithoutAWaitIsAudited(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleAdmin)
	store.allow(test, testSourceIP)
	freeTurns := store.fillHashingTurns()
	store.giveUpSignIn(test, "Olga")
	freeTurns()
	if _, failureCount := store.countAllowances(test); failureCount != 1 {
		test.Errorf("%d failures count for the allowance, want 1", failureCount)
	}
	wantEntry := skippedWaitEntry(user, testSourceIP)
	wantEntry.Details = map[string]any{"clientGone": true}
	if entries, want := store.auditEntries(test, 1), []audit.Entry{wantEntry}; !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
}

// AC-9: an attempt under an allowance counts, too, for the allowance and for the
// limits, if its client gives up, while it waits for its turn or while its password
// is hashed. It's audited as one that skipped a wait, or nothing would say what used
// up the allowance.
func TestAGivenUpAttemptCountsForTheAllowance(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleAdmin)
	store.failUntilWait(test, "Olga")
	store.allow(test, testSourceIP)
	freeTurns := store.fillHashingTurns()
	for range 3 {
		store.giveUpSignIn(test, "Olga")
	}
	freeTurns()
	for range 2 {
		clientContext, leave := context.WithCancel(context.Background())
		allowanceID, useError := store.useAllowance(clientContext, testSourceIP)
		if useError != nil {
			leave()
			test.Fatal(useError)
		}
		attemptError := store.runAttempt(clientContext, passwordAttempt{
			countedAttempt: store.beginAttempt(test), username: "Olga", sourceIP: testSourceIP, allowanceID: allowanceID,
			skippedKeys:  []limitedKey{store.limits.username("Olga")},
			failureEntry: audit.Entry{ActorType: audit.ActorAnonymous, Action: signInFailedAction, Result: audit.ResultFailure, SourceIP: testSourceIP},
			isPasswordRight: func(hash passwordHash) bool {
				leave()
				return hash.isOf(testPassword)
			},
			complete: func(user User, hash passwordHash) error {
				_, startError := store.followPassword(clientContext, user, hash, Replaced{}, testSourceIP, true)
				return startError
			},
		})
		leave()
		if !errors.Is(attemptError, context.Canceled) {
			test.Errorf("a client that leaves while its password is hashed gets %v, want %v", attemptError, context.Canceled)
		}
	}
	// Without them Olga would have five failures, and a wait of a minute.
	for _, sourceIP := range []string{testSourceIP, "192.0.2.8"} {
		checkWait(test, "after five clients gave up, from "+sourceIP, store.signInFrom(sourceIP, "Olga", testPassword), 15*time.Minute)
	}

	wantEntry := skippedWaitEntry(user, testSourceIP)
	wantEntry.Details = map[string]any{"waitSkipped": true, "clientGone": true}
	if entries, want := store.auditEntries(test, 1), slices.Repeat([]audit.Entry{wantEntry}, 5); !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
}

// checkIsWaiting checks that signInError is a *WaitError, however long.
func checkIsWaiting(test *testing.T, situation string, signInError error) {
	test.Helper()
	if _, isWait := errors.AsType[*WaitError](signInError); !isWait {
		test.Errorf("%s: %v, want a wait", situation, signInError)
	}
}

// Decisions: a full hashing queue and a sign-in that can't be audited are no
// failures for the allowance either, and don't end it.
func TestWhatIsNoFailureDoesNotUseUpTheAllowance(test *testing.T) {
	store := newTestStore(test)
	store.addUser(test, "Olga", RoleAdmin)
	store.failUntilWait(test, "Olga")
	store.allow(test, testSourceIP)
	for range cap(store.hashing.places) {
		store.hashing.places <- struct{}{}
	}
	for range 6 {
		if signInError := store.signIn("Olga", testPassword); !errors.Is(signInError, ErrHashingBusy) {
			test.Errorf("a full queue gives %v, want %v", signInError, ErrHashingBusy)
		}
	}
	for range cap(store.hashing.places) {
		<-store.hashing.places
	}
	runOnAuditLog := func(statement string) {
		if _, statementError := store.auditDatabase.ExecContext(context.Background(), statement); statementError != nil {
			test.Fatal(statementError)
		}
	}
	runOnAuditLog("ALTER TABLE audit_entries RENAME TO moved_entries")
	for range 6 {
		signInError := store.signIn("Olga", testPassword)
		if _, isWait := errors.AsType[*WaitError](signInError); signInError == nil || isWait {
			test.Errorf("a sign-in without its audit entry gives %v, want the error of the audit log", signInError)
		}
	}
	runOnAuditLog("ALTER TABLE moved_entries RENAME TO audit_entries")
	if signInError := store.signIn("Olga", testPassword); signInError != nil {
		test.Errorf("the right password then gives %v, want success", signInError)
	}
}

// Decisions: running the command again starts afresh. An attempt from before that
// is no failure of the new allowance, and none is taken back from it.
func TestAnEarlierAttemptLeavesANewAllowanceAsItIs(test *testing.T) {
	store := newTestStore(test)
	store.allow(test, testSourceIP)
	allowanceID, useError := store.useAllowance(context.Background(), testSourceIP)
	if useError != nil {
		test.Fatal(useError)
	}
	store.allow(test, testSourceIP)
	store.takeBackAttempt(context.Background(), passwordAttempt{countedAttempt: store.beginAttempt(test), allowanceID: allowanceID})
	if allowanceCount, failureCount := store.countAllowances(test); allowanceCount != 1 || failureCount != 0 {
		test.Errorf("%d allowances with %d failures are stored, want the new one with none", allowanceCount, failureCount)
	}
}

// AC-9: an allowance outlives a restart of the hub with its time and its failures.
func TestARestartKeepsTheAllowanceAsItWas(test *testing.T) {
	store := newTestStore(test)
	store.failFrom(test, testSourceIP, 20)
	store.allow(test, testSourceIP)
	store.checkFailedFrom(test, "before the restart", testSourceIP, "someone", 3)
	store.current = store.current.Add(time.Minute)

	store.Store = NewStore(store.mainDatabase, store.keyVault, store.auditLog, store.now, store.logger, store.reportEnded)

	store.failFrom(test, testSourceIP, 20)
	store.checkFailedFrom(test, "after the restart", testSourceIP, "someone", 2)
	checkWait(test, "after five failures in all", store.signIn("someone", testPassword), 15*time.Minute)
}

// Decisions: the allowance is for sign-ins. A setup and a change of the password
// from the address wait as before, and use nothing of it up.
func TestAnAllowanceCoversOnlySignIns(test *testing.T) {
	store := newTestStore(test)
	setupToken := store.issueSetupToken(test)
	store.failFrom(test, testSourceIP, 20)
	store.allow(test, testSourceIP)
	_, setupError := store.CompleteSetup(context.Background(), Setup{Token: setupToken, Username: "Admin", Password: testPassword}, testSourceIP)
	checkWait(test, "a setup from the allowed address", setupError, 15*time.Minute)

	session := Session{ID: "changing", User: store.addUser(test, "Olga", RoleAdmin)}
	change := PasswordChange{CurrentPassword: wrongPassword, NewPassword: testPassword}
	for range 5 {
		if changeError := store.ChangePassword(context.Background(), session, change, testSourceIP); !errors.Is(changeError, ErrWrongPassword) {
			test.Fatalf("a wrong current password gives %v, want %v", changeError, ErrWrongPassword)
		}
	}
	checkWait(test, "a change of the password from the allowed address",
		store.ChangePassword(context.Background(), session, change, testSourceIP), time.Minute)
	if allowanceCount, failureCount := store.countAllowances(test); allowanceCount != 1 || failureCount != 0 {
		test.Errorf("%d allowances with %d failures are stored, want the one with none", allowanceCount, failureCount)
	}
	for _, entry := range store.auditEntries(test, 1) {
		if _, isSkipped := entry.Details["waitSkipped"]; isSkipped {
			test.Errorf("audited %+v, which skipped no wait", entry)
		}
	}
}

// AC-9: an allowance that can't be audited isn't given.
func TestAnUnauditedAllowanceIsNotGiven(test *testing.T) {
	store := newTestStore(test)
	store.breakAuditLog(test)
	allowError := store.AllowSignIns(context.Background(), testSourceIP)
	if allowanceCount, _ := store.countAllowances(test); allowError == nil || allowanceCount != 0 {
		test.Errorf("without an audit entry the command gives %v and stores %d allowances, want an error and none", allowError, allowanceCount)
	}
}

// Decisions: attempts during a wait have no limit, so they only read. Otherwise
// they could keep the hub from writing. This goes for an address without an
// allowance, and for one whose allowance is used up.
func TestAWaitingSignInWritesNothing(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	store.openConnections(test, 2)
	store.failUntilWait(test, "someone")
	store.allow(test, testSourceIP)
	store.checkFailedFrom(test, "with the allowance", testSourceIP, "someone", 5)
	connection, connectError := store.mainDatabase.Conn(testContext)
	if connectError != nil {
		test.Fatal(connectError)
	}
	// Another connection that wants to write now fails.
	_, lockError := connection.ExecContext(testContext, "BEGIN IMMEDIATE")
	for hostNumber := range 3 {
		checkIsWaiting(test, "while another connection writes", store.signInFrom(fmt.Sprintf("192.0.2.%d", 7+hostNumber), "someone", testPassword))
	}
	_, unlockError := connection.ExecContext(testContext, "ROLLBACK")
	if closeError := connection.Close(); lockError != nil || unlockError != nil || closeError != nil {
		test.Error(errors.Join(lockError, unlockError, closeError))
	}
}
