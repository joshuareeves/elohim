package accounts

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/audit"
)

const wrongPassword = "staple battery horse"

// AC-4, AC-15: the right username, in any case, and password begin a session of
// that user with a token of its own, and end the one that the request came with.
// It's audited with both sessions' IDs.
func TestSignInBeginsASession(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleViewer)
	firstSignIn, firstError := store.SignIn(testContext, Credentials{Username: "Olga", Password: testPassword}, Replaced{}, testSourceIP)
	secondSignIn, secondError := store.SignIn(testContext, Credentials{Username: "oLGA", Password: testPassword}, Replaced{SessionID: firstSignIn.Session.ID}, testSourceIP)
	if firstError != nil || secondError != nil {
		test.Fatalf("signing in twice gives %v and %v", firstError, secondError)
	}

	if firstSignIn.Token == secondSignIn.Token || !tokenForm.MatchString(secondSignIn.Token) || secondSignIn.Session.User != user {
		test.Errorf("two sign-ins give the tokens %q and %q and the user %+v, want two tokens of 32 bytes and %+v",
			firstSignIn.Token, secondSignIn.Token, secondSignIn.Session.User, user)
	}
	store.checkSession(test, firstSignIn.Token, false, store.current, false)
	store.checkSession(test, secondSignIn.Token, false, store.current, true)
	store.checkReported(test, firstSignIn.Session.ID)
	wantFirstEntry := audit.Entry{
		ActorType: audit.ActorUser, ActorID: user.ID, ActorName: "Olga", Action: "sign_in.completed",
		TargetType: "user", TargetID: user.ID, TargetName: "Olga",
		Result: audit.ResultSuccess, SourceIP: testSourceIP, SessionID: firstSignIn.Session.ID, Details: map[string]any{},
	}
	wantSecondEntry := wantFirstEntry
	wantSecondEntry.SessionID = secondSignIn.Session.ID
	wantSecondEntry.Details = map[string]any{"replacedSession": firstSignIn.Session.ID}
	if entries, want := store.auditEntries(test, 0), []audit.Entry{wantFirstEntry, wantSecondEntry}; !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
}

// AC-5: a wrong password and an unknown username give the same error, whatever
// was typed: also names that no user can have, and a password that is too long.
func TestWrongCredentialsAllGiveTheSameError(test *testing.T) {
	store := newTestStore(test)
	store.addUser(test, "kim", RoleAdmin)
	for name, credentials := range map[string]Credentials{
		"wrong password":            {Username: "kim", Password: wrongPassword},
		"empty password":            {Username: "kim", Password: ""},
		"password with a space":     {Username: "kim", Password: testPassword + " "},
		"password that is too long": {Username: "kim", Password: strings.Repeat("a", 100_000)},
		"unknown username":          {Username: "tim", Password: testPassword},
		"empty username":            {Username: "", Password: testPassword},
		"username with a space":     {Username: "kim ", Password: testPassword},
		"username with a zero":      {Username: "kim\x00", Password: testPassword},
		"username with a Kelvin sign, which is a k in lower case": {Username: "\u212aim", Password: testPassword},
		"username that is a password":                             {Username: testPassword, Password: testPassword},
	} {
		store.current = store.current.Add(time.Hour)
		signInError := store.signIn(credentials.Username, credentials.Password)
		if !errors.Is(signInError, ErrWrongPassword) || signInError.Error() != ErrWrongPassword.Error() {
			test.Errorf("%s gives %v, want just %v", name, signInError, ErrWrongPassword)
		}
	}
	if _, sessionCount := store.count(test); sessionCount != 0 {
		test.Errorf("%d sessions are stored, want none", sessionCount)
	}
}

// AC-5: the same is hashed for a username that no user has: it takes a turn in the
// queue, with the cost and the lengths of a new user's hash, and the password is
// checked against that. Even one that matched it wouldn't sign anyone in.
func TestAnUnknownUsernameTakesTheSameWork(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	store.signInFirstAdmin(test)
	_, storedHash, readError := store.userWithHash(testContext, "admin")
	unknownUser, unknownHash, unknownError := store.userWithHash(testContext, "nobody")
	if readError != nil || unknownError != nil || unknownUser != (User{}) {
		test.Fatalf("reading a user and an unknown one gives %v, %v and %+v", readError, unknownError, unknownUser)
	}
	if unknownHash.cost != storedHash.cost || len(unknownHash.salt) != len(storedHash.salt) || len(unknownHash.key) != len(storedHash.key) {
		test.Errorf("an unknown username is hashed with %+v, want the same cost and lengths as %+v", unknownHash, storedHash)
	}

	freeTurns := store.fillHashingTurns()
	signInErrors := make(chan error, 1)
	go func() { signInErrors <- store.signIn("nobody", testPassword) }()
	waitForPlaces(test, store.hashing, 3)
	freeTurns()
	if signInError := nextResult(test, signInErrors); !errors.Is(signInError, ErrWrongPassword) {
		test.Errorf("an unknown username gives %v after its turn, want %v", signInError, ErrWrongPassword)
	}

	checkCount := 0
	attemptError := store.runAttempt(testContext, passwordAttempt{
		countedAttempt: store.beginAttempt(test, store.limits.username("nobody")), username: "nobody", sourceIP: testSourceIP,
		failureEntry: audit.Entry{ActorType: audit.ActorAnonymous, Action: signInFailedAction, Result: audit.ResultFailure},
		isPasswordRight: func(hash passwordHash) bool {
			checkCount++
			if !reflect.DeepEqual(hash, unknownHash) {
				test.Errorf("an unknown username's password is checked against %+v, want %+v", hash, unknownHash)
			}
			return true
		},
		complete: func(user User, _ passwordHash) error {
			test.Errorf("an unknown username's attempt is completed for the user %+v", user)
			return nil
		},
	})
	if checkCount != 1 || !errors.Is(attemptError, ErrWrongPassword) {
		test.Errorf("an unknown username's password is checked %d times, with the error %v, want once with %v", checkCount, attemptError, ErrWrongPassword)
	}
}

// AC-7: failures for a username that exists and one that doesn't make both wait
// alike, from any address and in any case. The right password doesn't help then,
// and nothing is hashed.
func TestUsernamesWaitWhetherOrNotTheyExist(test *testing.T) {
	store := newTestStore(test)
	store.addUser(test, "Olga", RoleAdmin)
	for _, username := range []string{"olga", "nobody"} {
		for failureNumber := range 5 {
			sourceIP := fmt.Sprintf("198.51.100.%d", failureNumber)
			_, signInError := store.SignIn(context.Background(), Credentials{Username: username, Password: wrongPassword}, Replaced{}, sourceIP)
			if !errors.Is(signInError, ErrWrongPassword) {
				test.Errorf("failure %d for %s gives %v, want %v", failureNumber+1, username, signInError, ErrWrongPassword)
			}
		}
		freeTurns := store.fillHashingTurns()
		impatientContext, stopWaiting := context.WithTimeout(context.Background(), time.Second)
		_, signInError := store.SignIn(impatientContext, Credentials{Username: strings.ToUpper(username), Password: testPassword}, Replaced{}, testSourceIP)
		stopWaiting()
		checkWait(test, "the right password for "+username, signInError, time.Minute)
		freeTurns()
	}
}

// AC-7: twenty failures from one address, over any usernames, make it wait, also
// for a username without failures. Another address doesn't have to.
func TestAnAddressWaitsAfterTwentyFailures(test *testing.T) {
	store := newTestStore(test)
	store.addUser(test, "Olga", RoleAdmin)
	for usernameNumber := range 20 {
		if signInError := store.signIn(fmt.Sprintf("name%d", usernameNumber), testPassword); !errors.Is(signInError, ErrWrongPassword) {
			test.Fatalf("failure %d gives %v, want %v", usernameNumber+1, signInError, ErrWrongPassword)
		}
	}
	checkWait(test, "a username without failures", store.signIn("Olga", testPassword), 15*time.Minute)
	_, signInError := store.SignIn(context.Background(), Credentials{Username: "Olga", Password: testPassword}, Replaced{}, "192.0.2.8")
	if signInError != nil {
		test.Errorf("another address gives %v, want success", signInError)
	}
}

// Decisions: a success counts as no failure, but clears none.
func TestASuccessLeavesTheCountsAsTheyWere(test *testing.T) {
	store := newTestStore(test)
	store.addUser(test, "Olga", RoleAdmin)
	for round := range 4 {
		if signInError := store.signIn("Olga", wrongPassword); !errors.Is(signInError, ErrWrongPassword) {
			test.Fatalf("failure %d gives %v, want %v", round+1, signInError, ErrWrongPassword)
		}
		for range 3 {
			if signInError := store.signIn("Olga", testPassword); signInError != nil {
				test.Fatalf("the right password after %d failures gives %v, want success", round+1, signInError)
			}
		}
	}
	if signInError := store.signIn("Olga", wrongPassword); !errors.Is(signInError, ErrWrongPassword) {
		test.Errorf("the fifth failure gives %v, want %v", signInError, ErrWrongPassword)
	}
	checkWait(test, "after the fifth failure", store.signIn("Olga", testPassword), time.Minute)
}

// Decisions: guesses sent at once can't get past the limit: five are hashed.
func TestSimultaneousGuessesAreLimited(test *testing.T) {
	store := newTestStore(test)
	store.addUser(test, "Olga", RoleAdmin)
	const guessCount = 40
	signInErrors := make([]error, guessCount)
	var guesses sync.WaitGroup
	for guessIndex := range guessCount {
		guesses.Go(func() { signInErrors[guessIndex] = store.signIn("Olga", wrongPassword) })
	}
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

// AC-7, decisions: a full hashing queue is no failure, and isn't audited. Nothing
// about the username is looked up then: it would show in the time of the answer,
// and such attempts have no limit.
func TestAFullQueueCountsAsNoFailure(test *testing.T) {
	store := newTestStore(test)
	store.addUser(test, "Olga", RoleAdmin)
	runStatement := func(statement string) {
		if _, statementError := store.mainDatabase.ExecContext(context.Background(), statement); statementError != nil {
			test.Fatal(statementError)
		}
	}
	runStatement("ALTER TABLE users RENAME TO moved_users")
	for range cap(store.hashing.places) {
		store.hashing.places <- struct{}{}
	}
	for _, username := range []string{"Olga", "nobody"} {
		for range 25 {
			if signInError := store.signIn(username, wrongPassword); !errors.Is(signInError, ErrHashingBusy) {
				test.Fatalf("a full queue gives %v, want %v", signInError, ErrHashingBusy)
			}
		}
	}
	for range cap(store.hashing.places) {
		<-store.hashing.places
	}
	runStatement("ALTER TABLE moved_users RENAME TO users")
	if signInError := store.signIn("Olga", testPassword); signInError != nil {
		test.Errorf("the right password then gives %v, want success", signInError)
	}
	if entries := store.auditEntries(test, 0); len(entries) != 1 {
		test.Errorf("audited %+v, want only the success", entries)
	}
}

// Decisions: an attempt counts, too, if its client gives up while it waits for its
// turn. The wait that begins with it is audited, though nothing was checked.
func TestAnAttemptOfAClientThatGivesUpCounts(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleAdmin)
	freeTurns := store.fillHashingTurns()
	goneContext, leave := context.WithCancel(context.Background())
	leave()
	for range 5 {
		_, signInError := store.SignIn(goneContext, Credentials{Username: "Olga", Password: testPassword}, Replaced{}, testSourceIP)
		if !errors.Is(signInError, context.Canceled) {
			test.Fatalf("a client that has gone gets %v, want %v", signInError, context.Canceled)
		}
	}
	freeTurns()
	checkWait(test, "after five clients gave up", store.signIn("Olga", testPassword), time.Minute)
	if entries, want := store.auditEntries(test, 0), []audit.Entry{usernameWaitEntry(user, testSourceIP, 60)}; !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
}

// Decisions: also with the right password an attempt counts if its client gives up
// while it's hashed. Otherwise the count would tell a client that keeps giving up
// which password is right, without a sign-in in the audit log.
func TestGivingUpHidesThatThePasswordWasRight(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleAdmin)
	for range 5 {
		goneContext, leave := context.WithCancel(context.Background())
		attemptError := store.runAttempt(goneContext, passwordAttempt{
			countedAttempt: store.beginAttempt(test, store.limits.username("Olga")), username: "Olga", sourceIP: testSourceIP,
			isPasswordRight: func(hash passwordHash) bool {
				leave()
				return hash.isOf(testPassword)
			},
			complete: func(user User, hash passwordHash) error {
				_, startError := store.followPassword(goneContext, user, hash, Replaced{}, testSourceIP, false)
				return startError
			},
		})
		if !errors.Is(attemptError, context.Canceled) {
			test.Fatalf("a client that left while its password was hashed gets %v, want %v", attemptError, context.Canceled)
		}
	}
	checkWait(test, "after five right passwords of clients that gave up", store.signIn("Olga", testPassword), time.Minute)
	if _, sessionCount := store.count(test); sessionCount != 0 {
		test.Errorf("%d sessions are stored, want none", sessionCount)
	}
	if entries, want := store.auditEntries(test, 0), []audit.Entry{usernameWaitEntry(user, testSourceIP, 60)}; !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
}

// AC-15, AC-16: every failure that was checked is audited, with the user as the
// target only if the username exists, and so is each wait's beginning, for a
// username that exists and for the address. Attempts during a wait aren't. The log
// has the same, and neither holds what was typed.
func TestFailedSignInsAreAudited(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleAdmin)
	const typedUsername = "a-password-typed-here"
	var wantEntries []audit.Entry
	failAndExpect := func(username string, wantEntry audit.Entry, failureCount int) {
		test.Helper()
		for range failureCount {
			if signInError := store.signIn(username, wrongPassword); !errors.Is(signInError, ErrWrongPassword) {
				test.Fatalf("a wrong password gives %v, want %v", signInError, ErrWrongPassword)
			}
			wantEntries = append(wantEntries, wantEntry)
		}
	}
	unknownNameEntry := audit.Entry{
		ActorType: audit.ActorAnonymous, Action: "sign_in.failed", Result: audit.ResultFailure, SourceIP: testSourceIP, Details: map[string]any{},
	}
	knownNameEntry := unknownNameEntry
	knownNameEntry.TargetType, knownNameEntry.TargetID, knownNameEntry.TargetName = "user", user.ID, "Olga"
	failAndExpect(typedUsername, unknownNameEntry, 5)
	failAndExpect("olga", knownNameEntry, 5)
	wantEntries = append(wantEntries, usernameWaitEntry(user, testSourceIP, 60))
	for range 10 {
		checkWait(test, "an attempt during the wait", store.signIn("olga", wrongPassword), time.Minute)
	}
	store.current = store.current.Add(time.Minute)
	failAndExpect("olga", knownNameEntry, 1)
	wantEntries = append(wantEntries, usernameWaitEntry(user, testSourceIP, 120))
	for otherNumber := range 9 {
		failAndExpect(fmt.Sprintf("%s%d", typedUsername, otherNumber), unknownNameEntry, 1)
	}
	wantEntries = append(wantEntries, audit.Entry{
		ActorType: audit.ActorSystem, Action: "address.wait_started", TargetType: "address", TargetID: testSourceIP,
		Result: audit.ResultSuccess, SourceIP: testSourceIP, Details: map[string]any{"waitSeconds": float64(14 * 60)},
	})
	for range 10 {
		checkWait(test, "an attempt from the waiting address", store.signIn("someone", wrongPassword), 14*time.Minute)
	}

	entries := store.auditEntries(test, 0)
	if !reflect.DeepEqual(entries, wantEntries) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, wantEntries)
	}
	logs := store.logs.String()
	if lineCount := strings.Count(logs, "\n"); lineCount != len(wantEntries) || strings.Count(logs, `"level":"WARN"`) != lineCount {
		test.Errorf("logged %d lines, want a warning for each of the %d audit entries:\n%s", lineCount, len(wantEntries), logs)
	}
	for _, typedText := range []string{typedUsername, wrongPassword} {
		if strings.Contains(logs, typedText) || strings.Contains(fmt.Sprintf("%+v", entries), typedText) {
			test.Errorf("%q is in the log or in an audit entry", typedText)
		}
	}
}

// Decisions: a wait of a /64 network is audited as such, beside the caller's own
// address.
func TestTheWaitOfANetworkIsAudited(test *testing.T) {
	store := newTestStore(test)
	for hostNumber := range 19 {
		store.beginAttempt(test, store.limits.address(fmt.Sprintf("2001:db8::1:%x", hostNumber)))
	}
	_, signInError := store.SignIn(context.Background(), Credentials{Username: "nobody", Password: wrongPassword}, Replaced{}, "2001:db8::2")
	entries := store.auditEntries(test, 0)
	if !errors.Is(signInError, ErrWrongPassword) || len(entries) != 2 || entries[1].TargetID != "2001:db8::/64" || entries[1].SourceIP != "2001:db8::2" {
		test.Errorf("the 20th failure gives %v and is audited as %+v, want a wait of 2001:db8::/64 from 2001:db8::2", signInError, entries)
	}
}

// AC-15: a sign-in that can't be audited begins no session and counts as no
// failure, and a wrong password isn't answered as one.
func TestAnUnauditedSignInFails(test *testing.T) {
	store := newTestStore(test)
	store.addUser(test, "Olga", RoleAdmin)
	store.breakAuditLog(test)
	for range 6 {
		signInError := store.signIn("Olga", testPassword)
		if _, isWait := errors.AsType[*WaitError](signInError); signInError == nil || isWait {
			test.Errorf("a sign-in without its audit entry gives %v, want the error of the audit log", signInError)
		}
	}
	if _, sessionCount := store.count(test); sessionCount != 0 {
		test.Errorf("%d sessions are stored, want none", sessionCount)
	}
	if signInError := store.signIn("Olga", wrongPassword); signInError == nil || errors.Is(signInError, ErrWrongPassword) {
		test.Errorf("a wrong password without its audit entry gives %v, want the error of the audit log", signInError)
	}
}

// Decisions: a sign-in with the old password, checked before it was changed, begins
// no session after the change, and counts as a failure.
func TestASignInWithTheOldPasswordCannotOutliveTheChange(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	changingSession := store.signInAgain(test, store.addUser(test, "Olga", RoleAdmin)).Session
	for range 5 {
		attemptError := store.runAttempt(testContext, passwordAttempt{
			countedAttempt: store.beginAttempt(test, store.limits.username("Olga")), username: "Olga", sourceIP: testSourceIP,
			failureEntry:    audit.Entry{ActorType: audit.ActorAnonymous, Action: signInFailedAction, Result: audit.ResultFailure},
			isPasswordRight: func(hash passwordHash) bool { return hash.isOf(testPassword) },
			complete: func(user User, oldHash passwordHash) error {
				change := PasswordChange{CurrentPassword: testPassword, NewPassword: testPassword}
				if changeError := store.ChangePassword(testContext, changingSession, change, testSourceIP); changeError != nil {
					return changeError
				}
				_, startError := store.followPassword(testContext, user, oldHash, Replaced{}, testSourceIP, false)
				return startError
			},
		})
		if !errors.Is(attemptError, ErrWrongPassword) {
			test.Errorf("a sign-in checked against the old hash gives %v, want %v", attemptError, ErrWrongPassword)
		}
	}
	if _, sessionCount := store.count(test); sessionCount != 1 {
		test.Errorf("%d sessions are stored, want only the one that changed the password", sessionCount)
	}
	checkWait(test, "after five such sign-ins", store.signIn("Olga", testPassword), time.Minute)
}

// AC-6, AC-15: signing out ends the session at once, and no other, and is audited
// once.
func TestSignOutEndsTheSession(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleAdmin)
	signIn, otherSignIn := store.signInAgain(test, user), store.signInAgain(test, user)
	for range 2 {
		if signOutError := store.SignOut(testContext, signIn.Session, testSourceIP); signOutError != nil {
			test.Errorf("signing out gives %v", signOutError)
		}
	}
	reportedIDs := []string{signIn.Session.ID, signIn.Session.ID}
	store.checkReported(test, reportedIDs...)
	store.checkSession(test, signIn.Token, true, store.current, false)
	store.checkSession(test, otherSignIn.Token, true, store.current, true)
	want := []audit.Entry{{
		ActorType: audit.ActorUser, ActorID: user.ID, ActorName: "Olga", Action: "sign_out.completed",
		TargetType: "user", TargetID: user.ID, TargetName: "Olga",
		Result: audit.ResultSuccess, SourceIP: testSourceIP, SessionID: signIn.Session.ID, Details: map[string]any{},
	}}
	if entries := store.auditEntries(test, 0); !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}

	store.breakAuditLog(test)
	if signOutError := store.SignOut(testContext, otherSignIn.Session, testSourceIP); signOutError == nil {
		test.Error("signing out succeeded without its audit entry")
	}
	store.checkSession(test, otherSignIn.Token, true, store.current, true)
	store.checkReported(test, reportedIDs...)
}

// m2/second-factor AC-14: if the client gives up, and the wait that begins with its
// attempt can't be audited, the error is that of the audit log and none that has an
// answer of its own.
func TestAnUnauditedGivenUpAttemptFails(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	store.failFrom(test, testSourceIP, 19)
	attempt, waitError := store.beginOwnPassword(user, testSourceIP)
	if waitError != nil {
		test.Fatal(waitError)
	}
	store.breakAuditLog(test)
	clientContext, leave := context.WithCancel(context.Background())
	defer leave()
	attemptError := store.runAttempt(clientContext, passwordAttempt{
		countedAttempt: attempt, username: "Vera", sourceIP: testSourceIP,
		isPasswordRight: func(passwordHash) bool { return true },
		complete: func(User, passwordHash) error {
			leave()
			return ErrNoSession
		},
	})
	if attemptError == nil || errors.Is(attemptError, ErrNoSession) {
		test.Errorf("the attempt gives %v, want the error of the audit log", attemptError)
	}
}

// usernameWaitEntry is the audit entry for a wait of the user's username.
func usernameWaitEntry(user User, sourceIP string, waitSeconds float64) audit.Entry {
	return audit.Entry{
		ActorType: audit.ActorSystem, Action: "username.wait_started", TargetType: "user", TargetID: user.ID, TargetName: user.Username,
		Result: audit.ResultSuccess, SourceIP: sourceIP, Details: map[string]any{"waitSeconds": waitSeconds},
	}
}
