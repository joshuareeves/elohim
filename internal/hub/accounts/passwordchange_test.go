package accounts

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/audit"
)

const newPassword = "another long password"

// AC-8, AC-6, AC-15: with the current password a user changes it. That ends their
// other sessions, but neither the one that changed it nor other users' ones, and
// is audited. Only the new password signs in from then on.
func TestAUserChangesTheirPassword(test *testing.T) {
	store := newTestStore(test)
	user, otherUser := store.addUser(test, "Olga", "viewer"), store.addUser(test, "Oleg", RoleAdmin)
	changingSignIn, secondSignIn, thirdSignIn := store.signInAgain(test, user), store.signInAgain(test, user), store.signInAgain(test, user)
	otherUsersSignIn := store.signInAgain(test, otherUser)
	change := PasswordChange{CurrentPassword: testPassword, NewPassword: newPassword}
	if changeError := store.ChangePassword(context.Background(), changingSignIn.Session, change, testSourceIP); changeError != nil {
		test.Fatal(changeError)
	}

	store.checkSession(test, changingSignIn.Token, true, store.current, true)
	store.checkSession(test, secondSignIn.Token, true, store.current, false)
	store.checkSession(test, thirdSignIn.Token, true, store.current, false)
	store.checkSession(test, otherUsersSignIn.Token, true, store.current, true)
	store.checkReported(test, secondSignIn.Session.ID, thirdSignIn.Session.ID)
	want := []audit.Entry{{
		ActorType: audit.ActorUser, ActorID: user.ID, ActorName: "Olga", Action: "password.changed",
		TargetType: "user", TargetID: user.ID, TargetName: "Olga",
		Result: audit.ResultSuccess, SourceIP: testSourceIP, SessionID: changingSignIn.Session.ID, Details: map[string]any{},
	}}
	if entries := store.auditEntries(test, 0); !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
	if signInError := store.signIn("Olga", testPassword); !errors.Is(signInError, ErrWrongPassword) {
		test.Errorf("the old password gives %v, want %v", signInError, ErrWrongPassword)
	}
	if signInError := store.signIn("Olga", newPassword); signInError != nil {
		test.Errorf("the new password gives %v, want success", signInError)
	}
	if signInError := store.signIn("Oleg", testPassword); signInError != nil {
		test.Errorf("the other user's password gives %v, want success", signInError)
	}
}

// AC-8: a wrong current password changes nothing, is audited with the user, and
// counts towards the limits of the username and the address too.
func TestWrongCurrentPasswordsCount(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleAdmin)
	store.addUser(test, "Oleg", RoleAdmin)
	signIn, otherSignIn := store.signInAgain(test, user), store.signInAgain(test, user)
	wrongChange := PasswordChange{CurrentPassword: wrongPassword, NewPassword: newPassword}
	failureEntry := userEntry(signIn.Session, "password.change_failed", testSourceIP)
	failureEntry.Result, failureEntry.Details = audit.ResultFailure, map[string]any{}
	wantEntries := make([]audit.Entry, 0, 6)
	for failureNumber := range 5 {
		if changeError := store.ChangePassword(testContext, signIn.Session, wrongChange, testSourceIP); !errors.Is(changeError, ErrWrongPassword) {
			test.Errorf("wrong password %d gives %v, want %v", failureNumber+1, changeError, ErrWrongPassword)
		}
		wantEntries = append(wantEntries, failureEntry)
	}
	wantEntries = append(wantEntries, usernameWaitEntry(user, testSourceIP, 60))
	rightChange := PasswordChange{CurrentPassword: testPassword, NewPassword: newPassword}
	for range 3 {
		checkWait(test, "the right password after five wrong ones",
			store.ChangePassword(testContext, signIn.Session, rightChange, testSourceIP), time.Minute)
	}
	if entries := store.auditEntries(test, 0); !reflect.DeepEqual(entries, wantEntries) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, wantEntries)
	}
	if logs := store.logs.String(); strings.Contains(logs, wrongPassword) || strings.Count(logs, "\n") != 6 {
		test.Errorf("logged\n%s\nwant a line for each of the six audit entries, without what was typed", logs)
	}

	_, signInError := store.SignIn(testContext, Credentials{Username: "Olga", Password: testPassword}, Replaced{}, "192.0.2.8")
	checkWait(test, "a sign-in with the username, from another address,", signInError, time.Minute)
	for usernameNumber := range 15 {
		if signInError := store.signIn(fmt.Sprintf("name%d", usernameNumber), testPassword); !errors.Is(signInError, ErrWrongPassword) {
			test.Errorf("failure %d from the address gives %v, want %v", usernameNumber+6, signInError, ErrWrongPassword)
		}
	}
	checkWait(test, "a sign-in from the address with another username", store.signIn("Oleg", testPassword), 15*time.Minute)

	store.checkSession(test, otherSignIn.Token, true, store.current, true)
	store.current = store.current.Add(time.Minute)
	if changeError := store.ChangePassword(testContext, signIn.Session, rightChange, testSourceIP); changeError != nil {
		test.Errorf("the right password after the wait gives %v, want success", changeError)
	}
}

// Decisions: failed sign-ins that keep the username and the address waiting don't
// keep the user from changing the password, which clears none of those counts.
func TestStrangersCannotStopAPasswordChange(test *testing.T) {
	store := newTestStore(test)
	signIn := store.signInAgain(test, store.addUser(test, "Olga", RoleAdmin))
	for range 5 {
		if signInError := store.signIn("Olga", wrongPassword); !errors.Is(signInError, ErrWrongPassword) {
			test.Fatal(signInError)
		}
	}
	for usernameNumber := range 15 {
		if signInError := store.signIn(fmt.Sprintf("name%d", usernameNumber), testPassword); !errors.Is(signInError, ErrWrongPassword) {
			test.Fatal(signInError)
		}
	}
	change := PasswordChange{CurrentPassword: testPassword, NewPassword: newPassword}
	if changeError := store.ChangePassword(context.Background(), signIn.Session, change, testSourceIP); changeError != nil {
		test.Errorf("the change gives %v, want success", changeError)
	}
	checkWait(test, "a sign-in from the address", store.signIn("Olga", newPassword), 15*time.Minute)
	_, signInError := store.SignIn(context.Background(), Credentials{Username: "Olga", Password: newPassword}, Replaced{}, "192.0.2.8")
	checkWait(test, "a sign-in from another address", signInError, time.Minute)
}

// AC-8: a new password that breaks the rules is refused with what is wrong, before
// anything is hashed or counted.
func TestANewPasswordHasToKeepTheRules(test *testing.T) {
	store := newTestStore(test)
	signIn := store.signInAgain(test, store.addUser(test, "Olga", RoleAdmin))
	freeTurns := store.fillHashingTurns()
	for range 6 {
		for _, currentPassword := range []string{testPassword, wrongPassword} {
			changeError := store.ChangePassword(context.Background(), signIn.Session, PasswordChange{CurrentPassword: currentPassword, NewPassword: "too short"}, testSourceIP)
			invalid, isInvalid := errors.AsType[*InvalidInputError](changeError)
			if !isInvalid || invalid.PasswordDetail != "Must be at least 15 characters." {
				test.Errorf("a short new password gives %+v, want what is wrong with it", changeError)
			}
		}
	}
	freeTurns()
	if entries := store.auditEntries(test, 0); len(entries) != 0 {
		test.Errorf("audited %+v, want nothing", entries)
	}
}

// Decisions: of two changes that both checked the same current password only the
// first one is stored. The other counts as one with a wrong password.
func TestOnlyOneOfTwoChangesReplacesAPassword(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	signIn := store.signInAgain(test, store.addUser(test, "Olga", RoleAdmin))
	_, currentHash, readError := store.userWithHash(testContext, "Olga")
	if readError != nil {
		test.Fatal(readError)
	}
	firstHash := passwordHash{key: []byte("first"), salt: []byte("salt"), cost: cheapHashCost}
	secondHash := passwordHash{key: []byte("second"), salt: []byte("salt"), cost: cheapHashCost}
	if changeError := store.replacePassword(testContext, signIn.Session, currentHash, firstHash, testSourceIP); changeError != nil {
		test.Fatal(changeError)
	}
	if changeError := store.replacePassword(testContext, signIn.Session, currentHash, secondHash, testSourceIP); !errors.Is(changeError, errPasswordReplaced) {
		test.Errorf("the second change gives %v, want %v", changeError, errPasswordReplaced)
	}
	if _, storedHash, rereadError := store.userWithHash(testContext, "Olga"); rereadError != nil || string(storedHash.key) != "first" {
		test.Errorf("the stored hash is %q (%v), want the first change's", storedHash.key, rereadError)
	}
}

// AC-15: a change that can't be audited changes nothing and ends no session.
func TestAnUnauditedPasswordChangeFails(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Olga", RoleAdmin)
	signIn, otherSignIn := store.signInAgain(test, user), store.signInAgain(test, user)
	store.breakAuditLog(test)
	change := PasswordChange{CurrentPassword: testPassword, NewPassword: newPassword}
	if changeError := store.ChangePassword(context.Background(), signIn.Session, change, testSourceIP); changeError == nil || errors.Is(changeError, ErrWrongPassword) {
		test.Errorf("a change without its audit entry gives %v, want the error of the audit log", changeError)
	}
	store.checkSession(test, otherSignIn.Token, true, store.current, true)
	store.checkReported(test)
	if _, storedHash, readError := store.userWithHash(context.Background(), "Olga"); readError != nil || !storedHash.isOf(testPassword) {
		test.Errorf("the stored hash is no longer the old password's (%v)", readError)
	}
}
