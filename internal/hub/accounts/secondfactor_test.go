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

// checkSecondFactor checks how the user's second factor stands.
func (store *testStore) checkSecondFactor(test *testing.T, situation string, user User, want SecondFactor) {
	test.Helper()
	if secondFactor, readError := store.SecondFactor(context.Background(), user); readError != nil || secondFactor != want {
		test.Errorf("%s the second factor is %+v (%v), want %+v", situation, secondFactor, readError, want)
	}
}

// accountEntry is the audit entry for what the session's user did on the account page.
func accountEntry(session Session, action string, result audit.Result, details map[string]any) audit.Entry {
	entry := userEntry(session, action, testSourceIP)
	entry.Result, entry.Details = result, details
	return entry
}

// AC-9, AC-14: with the password a user starts a setup, and with the first code of the
// new app the second factor is on. Nothing changes before that. It gives ten recovery
// codes and ends the user's other sessions, and only theirs.
func TestTurningTheSecondFactorOn(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user, otherUser := store.addUser(test, "Vera", RoleViewer), store.addUser(test, "Olga", RoleAdmin)
	signIn, otherSignIn, strangersSignIn := store.signInAgain(test, user), store.signInAgain(test, user), store.signInAgain(test, otherUser)
	session := signIn.Session
	if _, setupError := store.AuthenticatorSetup(testContext, session); !errors.Is(setupError, ErrNoAuthenticatorSetup) {
		test.Errorf("before it starts the setup gives %v, want %v", setupError, ErrNoAuthenticatorSetup)
	}
	if startError := store.StartTurningOn(testContext, session, wrongPassword, testSourceIP); !errors.Is(startError, ErrWrongPassword) {
		test.Errorf("a wrong password gives %v, want %v", startError, ErrWrongPassword)
	}
	if startError := store.StartTurningOn(testContext, session, testPassword, testSourceIP); startError != nil {
		test.Fatal(startError)
	}
	setup, setupError := store.AuthenticatorSetup(testContext, session)
	if setupError != nil || len(setup.Key) != 32 || setup.AccountName != "Vera" || setup.Remaining != 30*time.Minute {
		test.Errorf("the setup is %+v (%v), want a key of 20 bytes, the username and 30 minutes", setup, setupError)
	}
	secret := store.shownSecret(test, session)
	if wantRows, drawError := drawQRCode(secret, "Vera"); drawError != nil || !slices.Equal(setup.QRCode, wantRows) {
		test.Errorf("the QR code isn't that of the key and the username (%v)", drawError)
	}
	store.checkSecondFactor(test, "before the first code", user, SecondFactor{})
	if signInError := store.signIn("Vera", testPassword); signInError != nil {
		test.Errorf("signing in before the first code gives %v, want success", signInError)
	}
	store.current = store.current.Add(time.Minute)
	if reloaded, reloadError := store.AuthenticatorSetup(testContext, session); reloadError != nil || reloaded.Key != setup.Key || reloaded.Remaining != 29*time.Minute {
		test.Errorf("a minute later the setup is %+v (%v), want the same key and 29 minutes", reloaded, reloadError)
	}
	if _, otherError := store.AuthenticatorSetup(testContext, otherSignIn.Session); !errors.Is(otherError, ErrNoAuthenticatorSetup) {
		test.Errorf("another session of the user sees the setup: %v", otherError)
	}

	recoveryCodes, confirmError := store.ConfirmAuthenticator(testContext, session, codeOfSecret(test, secret, store.current), testSourceIP)
	if confirmError != nil || len(recoveryCodes) != 10 {
		test.Fatalf("the first code gives %d recovery codes (%v), want ten", len(recoveryCodes), confirmError)
	}
	store.checkSecondFactor(test, "after the first code", user, SecondFactor{IsOn: true, RecoveryCodesLeft: 10})
	store.checkSession(test, signIn.Token, true, store.current, true)
	store.checkSession(test, otherSignIn.Token, true, store.current, false)
	store.checkSession(test, strangersSignIn.Token, true, store.current, true)
	if !slices.Contains(store.reportedSessionIDs, otherSignIn.Session.ID) || slices.Contains(store.reportedSessionIDs, session.ID) {
		test.Errorf("reported as ended are %q, want the other session of the user among them", store.reportedSessionIDs)
	}
	if _, setupError := store.AuthenticatorSetup(testContext, session); !errors.Is(setupError, ErrNoAuthenticatorSetup) {
		test.Errorf("once confirmed the setup gives %v, want %v", setupError, ErrNoAuthenticatorSetup)
	}
	if startError := store.StartTurningOn(testContext, session, testPassword, testSourceIP); !errors.Is(startError, ErrSecondFactorOn) {
		test.Errorf("turning it on again gives %v, want %v", startError, ErrSecondFactorOn)
	}
	entries := slices.DeleteFunc(store.auditEntries(test, 0), func(entry audit.Entry) bool { return entry.Action == "sign_in.completed" })
	want := []audit.Entry{
		accountEntry(session, "second_factor.change_refused", audit.ResultFailure, map[string]any{"attempted": "second_factor.setup_started"}),
		accountEntry(session, "second_factor.setup_started", audit.ResultSuccess, map[string]any{"isReplacement": false}),
		accountEntry(session, "second_factor.turned_on", audit.ResultSuccess, map[string]any{}),
	}
	if !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
}

// AC-10, AC-9, AC-14: until the first code of the new app is right, the old
// authenticator signs in, and then only the new one. The recovery codes stay, but for
// one that was the proof. The other sessions end.
func TestReplacingTheAuthenticator(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addProtectedUser(test, "maple", RoleAdmin)
	skippedCount := len(store.auditEntries(test, 0))
	if startError := store.StartReplacing(testContext, user.session, recoveryCode(test, user.recoveryCodes[0]), testSourceIP); startError != nil {
		test.Fatal(startError)
	}
	setup, setupError := store.AuthenticatorSetup(testContext, user.session)
	if setupError != nil || setup.AccountName != "maple 2026-12-22" {
		test.Errorf("the new entry is called %q (%v), want the username and the date", setup.AccountName, setupError)
	}
	oldAuthenticator, newAuthenticator := user, user
	newAuthenticator.secret = store.shownSecret(test, user.session)
	if codeError := store.enterCode(store.beginSignIn(test, oldAuthenticator), store.currentCode(test, newAuthenticator)); !errors.Is(codeError, ErrWrongCode) {
		test.Errorf("before the first code the new app's code gives %v, want %v", codeError, ErrWrongCode)
	}
	if codeError := store.enterCode(store.beginSignIn(test, oldAuthenticator), store.currentCode(test, oldAuthenticator)); codeError != nil {
		test.Errorf("before the first code the old app's code gives %v, want success", codeError)
	}

	// The old app's code of the same half minute was used already, but not the new one's.
	recoveryCodes, confirmError := store.ConfirmAuthenticator(testContext, user.session, store.currentCode(test, newAuthenticator), testSourceIP)
	if confirmError != nil || len(recoveryCodes) != 0 {
		test.Fatalf("the first code gives %d recovery codes (%v), want none", len(recoveryCodes), confirmError)
	}
	store.checkSecondFactor(test, "once replaced", user.User, SecondFactor{IsOn: true, IsRequired: true, RecoveryCodesLeft: 9})
	if sessionCount, secretCount := store.countRows(test, "sessions"), store.countRows(test, "secrets"); sessionCount != 1 || secretCount != 1 {
		test.Errorf("%d sessions and %d secrets are stored, want only the session that replaced it and the new secret", sessionCount, secretCount)
	}
	store.current = store.current.Add(time.Minute)
	if codeError := store.enterCode(store.beginSignIn(test, oldAuthenticator), store.currentCode(test, oldAuthenticator)); !errors.Is(codeError, ErrWrongCode) {
		test.Errorf("once replaced the old app's code gives %v, want %v", codeError, ErrWrongCode)
	}
	if codeError := store.enterCode(store.beginSignIn(test, newAuthenticator), store.currentCode(test, newAuthenticator)); codeError != nil {
		test.Errorf("once replaced the new app's code gives %v, want success", codeError)
	}
	entries := slices.DeleteFunc(store.auditEntries(test, skippedCount), func(entry audit.Entry) bool { return strings.HasPrefix(entry.Action, "sign_in.") })
	want := []audit.Entry{
		accountEntry(user.session, "second_factor.setup_started", audit.ResultSuccess, map[string]any{"isReplacement": true, "code": "recoveryCode"}),
		accountEntry(user.session, "second_factor.replaced", audit.ResultSuccess, map[string]any{}),
	}
	if !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
}

// AC-9, AC-14: ten new recovery codes cancel the old ones and end no session.
func TestRenewingTheRecoveryCodes(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	otherSignIn := store.signInAgain(test, user.User)
	skippedCount := len(store.auditEntries(test, 0))
	newCodes, renewError := store.RenewRecoveryCodes(context.Background(), user.session, store.currentCode(test, user), testSourceIP)
	if renewError != nil || len(newCodes) != 10 {
		test.Fatalf("it gives %d codes (%v), want ten", len(newCodes), renewError)
	}
	store.checkSession(test, otherSignIn.Token, true, store.current, true)
	want := []audit.Entry{accountEntry(user.session, "recovery_codes.renewed", audit.ResultSuccess, map[string]any{"code": "authenticator"})}
	if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
	if codeError := store.enterCode(store.beginSignIn(test, user), recoveryCode(test, user.recoveryCodes[0])); !errors.Is(codeError, ErrWrongCode) {
		test.Errorf("an old recovery code gives %v, want %v", codeError, ErrWrongCode)
	}
	if codeError := store.enterCode(store.beginSignIn(test, user), recoveryCode(test, newCodes[9])); codeError != nil {
		test.Errorf("a new recovery code gives %v, want success", codeError)
	}
}

// AC-9, AC-14: only a Viewer turns the second factor off, with a code. The password
// alone signs them in then, and nothing of the second factor is left. For the other
// roles, and one that the hub doesn't know, the code isn't even looked at.
func TestTurningTheSecondFactorOff(test *testing.T) {
	for role, isRequired := range map[Role]bool{RoleViewer: false, RoleOperator: true, RoleAdmin: true, "janitor": true} {
		test.Run(string(role), func(test *testing.T) {
			store := newTestStore(test)
			user := store.addProtectedUser(test, "Kim", role)
			otherSignIn := store.signInAgain(test, user.User)
			skippedCount := len(store.auditEntries(test, 0))
			store.checkSecondFactor(test, "at first", user.User, SecondFactor{IsOn: true, IsRequired: isRequired, RecoveryCodesLeft: 10})
			turnOffError := store.TurnOffSecondFactor(context.Background(), user.session, store.currentCode(test, user), testSourceIP)
			if isRequired {
				if !errors.Is(turnOffError, ErrSecondFactorRequired) || len(store.auditEntries(test, skippedCount)) != 0 {
					test.Errorf("turning it off gives %v, want %v and no audit entry", turnOffError, ErrSecondFactorRequired)
				}
				store.checkSecondFactor(test, "still", user.User, SecondFactor{IsOn: true, IsRequired: true, RecoveryCodesLeft: 10})
				if codeError := store.enterCode(store.beginSignIn(test, user), store.currentCode(test, user)); codeError != nil {
					test.Errorf("the code gives %v afterwards, want success: it wasn't used", codeError)
				}
				return
			}
			if turnOffError != nil {
				test.Fatal(turnOffError)
			}
			store.checkSecondFactor(test, "turned off", user.User, SecondFactor{})
			store.checkSession(test, otherSignIn.Token, true, store.current, false)
			if !slices.Contains(store.reportedSessionIDs, otherSignIn.Session.ID) {
				test.Error("the ended session isn't reported")
			}
			for _, tableName := range []string{"authenticators", "authenticator_setups", "recovery_codes", "code_guesses", "secrets"} {
				if rowCount := store.countRows(test, tableName); rowCount != 0 {
					test.Errorf("%s has %d rows, want none", tableName, rowCount)
				}
			}
			want := []audit.Entry{accountEntry(user.session, "second_factor.turned_off", audit.ResultSuccess, map[string]any{"code": "authenticator"})}
			if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, want) {
				test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
			}
			result, signInError := store.SignIn(context.Background(), Credentials{Username: "Kim", Password: testPassword}, Replaced{}, testSourceIP)
			if signInError != nil || result.UnfinishedSignIn != nil {
				test.Errorf("the password then gives %+v (%v), want a session", result, signInError)
			}
			if againError := store.TurnOffSecondFactor(context.Background(), user.session, wrongRecoveryCode, testSourceIP); !errors.Is(againError, ErrSecondFactorOff) {
				test.Errorf("turning it off again gives %v, want %v", againError, ErrSecondFactorOff)
			}
		})
	}
}

// AC-9, AC-2, AC-14: no change happens with a wrong or a used code. Each is audited with
// the change that it was for. If the session has just ended, the entry for a right code
// says so.
func TestChangesNeedARightCode(test *testing.T) {
	testContext := context.Background()
	for action, change := range map[string]func(store *testStore, session Session, code Code) error{
		"second_factor.setup_started": func(store *testStore, session Session, code Code) error {
			return store.StartReplacing(testContext, session, code, testSourceIP)
		},
		"recovery_codes.renewed": func(store *testStore, session Session, code Code) error {
			_, renewError := store.RenewRecoveryCodes(testContext, session, code, testSourceIP)
			return renewError
		},
		"second_factor.turned_off": func(store *testStore, session Session, code Code) error {
			return store.TurnOffSecondFactor(testContext, session, code, testSourceIP)
		},
	} {
		test.Run(action, func(test *testing.T) {
			store := newTestStore(test)
			user := store.addProtectedUser(test, "Vera", RoleViewer)
			usedCode, usedRecoveryCode := store.currentCode(test, user), recoveryCode(test, user.recoveryCodes[0])
			for _, code := range []Code{usedCode, usedRecoveryCode} {
				if codeError := store.enterCode(store.beginSignIn(test, user), code); codeError != nil {
					test.Fatal(codeError)
				}
			}
			tables := []string{"authenticators", "authenticator_setups", "secrets", "recovery_codes", "sessions"}
			countsBefore := make([]int, 0, len(tables))
			for _, tableName := range tables {
				countsBefore = append(countsBefore, store.countRows(test, tableName))
			}
			skippedCount := len(store.auditEntries(test, 0))
			wantEntries := make([]audit.Entry, 0, 4)
			for _, code := range []Code{usedCode, usedRecoveryCode, wrongRecoveryCode, store.wrongCode(test, user)} {
				if changeError := change(store, user.session, code); !errors.Is(changeError, ErrWrongCode) {
					test.Errorf("a wrong code gives %v, want %v", changeError, ErrWrongCode)
				}
				wantEntries = append(wantEntries, accountEntry(user.session, "second_factor.change_refused", audit.ResultFailure,
					map[string]any{"attempted": action, "code": string(code.kind)}))
			}
			for tableIndex, tableName := range tables {
				if rowCount := store.countRows(test, tableName); rowCount != countsBefore[tableIndex] {
					test.Errorf("%s has %d rows after wrong codes, want %d", tableName, rowCount, countsBefore[tableIndex])
				}
			}
			if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, wantEntries) {
				test.Errorf("audited\n%+v\nwant\n%+v", entries, wantEntries)
			}
			store.current = store.current.Add(time.Minute) // for another code of the app
			endedSession := store.signInAgain(test, user.User).Session
			for _, statement := range []string{"DELETE FROM sessions", "DELETE FROM code_guesses"} {
				store.runOnMainDatabase(test, statement)
			}
			skippedCount = len(store.auditEntries(test, 0))
			for _, code := range []Code{recoveryCode(test, user.recoveryCodes[1]), store.currentCode(test, user), wrongRecoveryCode} {
				if changeError := change(store, endedSession, code); !errors.Is(changeError, ErrNoSession) {
					test.Errorf("a session that has just ended gives %v, want %v", changeError, ErrNoSession)
				}
			}
			store.checkSecondFactor(test, "after that", user.User, SecondFactor{IsOn: true, RecoveryCodesLeft: 9})
			wantEntries = []audit.Entry{
				accountEntry(endedSession, "second_factor.change_refused", audit.ResultFailure, map[string]any{"attempted": action, "code": "recoveryCode", "sessionEnded": true}),
				accountEntry(endedSession, "second_factor.change_refused", audit.ResultFailure, map[string]any{"attempted": action, "code": "authenticator", "sessionEnded": true}),
				accountEntry(endedSession, "second_factor.change_refused", audit.ResultFailure, map[string]any{"attempted": action, "code": "recoveryCode"}),
			}
			if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, wantEntries) {
				test.Errorf("audited for the ended session\n%+v\nwant\n%+v", entries, wantEntries)
			}
		})
	}
}

// Decisions: a wrong password when turning it on counts like one when changing the
// password, for the username and the address too, and strangers can't keep a user from
// it.
func TestWrongPasswordsWhenTurningItOn(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	session := store.signInAgain(test, user).Session
	store.failUntilWait(test, "Vera")
	store.failFrom(test, testSourceIP, 20)
	for range 2 {
		if startError := store.StartTurningOn(testContext, session, wrongPassword, testSourceIP); !errors.Is(startError, ErrWrongPassword) {
			test.Errorf("a wrong password gives %v, want %v", startError, ErrWrongPassword)
		}
	}
	for range 3 {
		changeError := store.ChangePassword(testContext, session, PasswordChange{CurrentPassword: wrongPassword, NewPassword: newPassword}, testSourceIP)
		if !errors.Is(changeError, ErrWrongPassword) {
			test.Errorf("a wrong password for a change gives %v, want %v", changeError, ErrWrongPassword)
		}
	}
	checkWait(test, "after five of both", store.StartTurningOn(testContext, session, testPassword, testSourceIP), time.Minute)
	checkWait(test, "signing in from another address", store.signInFrom("192.0.2.8", "Vera", testPassword), 15*time.Minute)
	store.current = store.current.Add(time.Minute)
	if startError := store.StartTurningOn(testContext, session, testPassword, testSourceIP); startError != nil {
		test.Errorf("the right password after the wait gives %v, want success", startError)
	}
}

// Decisions: a setup belongs to its session. It ends after 30 minutes, not later if the
// clock is set back, is replaced by starting again, and its secret goes with it.
func TestASetupEnds(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	session, laterSession := store.signInAgain(test, user).Session, store.signInAgain(test, user).Session
	start := func(session Session) {
		test.Helper()
		if startError := store.StartTurningOn(testContext, session, testPassword, testSourceIP); startError != nil {
			test.Fatal(startError)
		}
	}
	start(session)
	firstSecret := store.shownSecret(test, session)
	start(session)
	secret := store.shownSecret(test, session)
	if slices.Equal(firstSecret, secret) || store.countRows(test, "secrets") != 1 {
		test.Error("starting again gives the same secret, or keeps the replaced one")
	}
	if _, confirmError := store.ConfirmAuthenticator(testContext, session, codeOfSecret(test, firstSecret, store.current), testSourceIP); !errors.Is(confirmError, ErrWrongCode) {
		test.Errorf("a code of the replaced setup gives %v, want %v", confirmError, ErrWrongCode)
	}
	startedAt := store.current
	for _, elapsed := range []time.Duration{30 * time.Minute, -time.Millisecond} {
		store.current = startedAt.Add(elapsed)
		_, setupError := store.AuthenticatorSetup(testContext, session)
		_, confirmError := store.ConfirmAuthenticator(testContext, session, codeOfSecret(test, secret, store.current), testSourceIP)
		if !errors.Is(setupError, ErrNoAuthenticatorSetup) || !errors.Is(confirmError, ErrNoAuthenticatorSetup) {
			test.Errorf("%v after its start the setup gives %v and %v, want %v", elapsed, setupError, confirmError, ErrNoAuthenticatorSetup)
		}
	}
	store.current = startedAt.Add(30*time.Minute - time.Millisecond)
	if _, setupError := store.AuthenticatorSetup(testContext, session); setupError != nil {
		test.Errorf("just before its end the setup gives %v, want it", setupError)
	}
	for _, act := range []func(){func() { start(laterSession) }, func() { store.signInAgain(test, user) }} {
		store.current = store.current.Add(30 * time.Minute)
		act()
		if secretCount, setupCount := store.countRows(test, "secrets"), store.countRows(test, "authenticator_setups"); secretCount != setupCount || setupCount > 1 {
			test.Errorf("%d secrets of %d setups are stored, want none that has run out", secretCount, setupCount)
		}
	}
	if setupCount := store.countRows(test, "authenticator_setups"); setupCount != 0 {
		test.Errorf("%d setups are stored after a sign-in, want none: all have run out", setupCount)
	}
}

// Decisions, AC-14: cancelling ends the session's setup with its secret, and only that
// one. Without a setup it changes and audits nothing.
func TestCancellingASetup(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	session, otherSession := store.signInAgain(test, user).Session, store.signInAgain(test, user).Session
	start := func(startedSession Session) {
		test.Helper()
		if startError := store.StartTurningOn(testContext, startedSession, testPassword, testSourceIP); startError != nil {
			test.Fatal(startError)
		}
	}
	cancel := func() {
		test.Helper()
		if cancelError := store.CancelSetup(testContext, session, testSourceIP); cancelError != nil {
			test.Errorf("cancelling gives %v, want success", cancelError)
		}
	}
	start(otherSession)
	start(session)
	otherSecret, secret := store.shownSecret(test, otherSession), store.shownSecret(test, session)
	skippedCount := len(store.auditEntries(test, 0))
	cancel()
	cancel()
	if _, setupError := store.AuthenticatorSetup(testContext, session); !errors.Is(setupError, ErrNoAuthenticatorSetup) {
		test.Errorf("once cancelled the setup gives %v, want %v", setupError, ErrNoAuthenticatorSetup)
	}
	if _, confirmError := store.ConfirmAuthenticator(testContext, session, codeOfSecret(test, secret, store.current), testSourceIP); !errors.Is(confirmError, ErrNoAuthenticatorSetup) {
		test.Errorf("the first code of a cancelled setup gives %v, want %v", confirmError, ErrNoAuthenticatorSetup)
	}
	if !slices.Equal(store.shownSecret(test, otherSession), otherSecret) || store.countRows(test, "secrets") != 1 {
		test.Error("the setup of the other session is gone, or the cancelled one's secret isn't")
	}
	wantEntries := []audit.Entry{accountEntry(session, "second_factor.setup_cancelled", audit.ResultSuccess, map[string]any{})}
	if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, wantEntries) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, wantEntries)
	}

	start(session)
	skippedCount = len(store.auditEntries(test, 0))
	store.current = store.current.Add(30 * time.Minute)
	cancel()
	if entries := store.auditEntries(test, skippedCount); len(entries) != 0 {
		test.Errorf("cancelling a setup that has run out audited %+v, want nothing", entries)
	}

	start(session)
	store.breakAuditLog(test)
	if cancelError := store.CancelSetup(testContext, session, testSourceIP); cancelError == nil {
		test.Error("cancelling succeeds without its audit entry")
	}
	if secretCount, setupCount := store.countRows(test, "secrets"), store.countRows(test, "authenticator_setups"); secretCount != 1 || setupCount != 1 {
		test.Errorf("afterwards %d secrets of %d setups are stored, want the setup as it was", secretCount, setupCount)
	}
}

// Decisions: of a Cancel and the right first code at once, one wins, whole: either the
// setup is gone and the old authenticator still works, or the new one is the user's.
func TestCancellingAndConfirmingAtOnce(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	store.openConnections(test, 16)
	cancelledCount := 0
	for round := range 40 {
		if startError := store.StartReplacing(testContext, user.session, store.currentCode(test, user), testSourceIP); startError != nil {
			test.Fatal(startError)
		}
		newAuthenticator := user
		newAuthenticator.secret = store.shownSecret(test, user.session)
		firstCode := store.currentCode(test, newAuthenticator)
		skippedCount := len(store.auditEntries(test, 0))
		callErrors := runAtOnce(2, func(callIndex int) error {
			if callIndex == 0 {
				if round%2 == 1 {
					// Confirming has more to do before it writes, and would always lose.
					time.Sleep(time.Duration(round) * 10 * time.Microsecond)
				}
				return store.CancelSetup(testContext, user.session, testSourceIP)
			}
			_, confirmError := store.ConfirmAuthenticator(testContext, user.session, firstCode, testSourceIP)
			return confirmError
		})
		cancelError, confirmError := callErrors[0], callErrors[1]
		wantAction := "second_factor.replaced"
		if errors.Is(confirmError, ErrNoAuthenticatorSetup) {
			wantAction = "second_factor.setup_cancelled"
			cancelledCount++
		} else {
			user = newAuthenticator
		}
		if cancelError != nil || confirmError != nil && !errors.Is(confirmError, ErrNoAuthenticatorSetup) {
			test.Fatalf("cancelling gives %v and confirming %v, want success and either that or %v", cancelError, confirmError, ErrNoAuthenticatorSetup)
		}
		wantEntries := []audit.Entry{accountEntry(user.session, wantAction, audit.ResultSuccess, map[string]any{})}
		if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, wantEntries) {
			test.Fatalf("audited\n%+v\nwant\n%+v", entries, wantEntries)
		}
		if secretCount, setupCount := store.countRows(test, "secrets"), store.countRows(test, "authenticator_setups"); secretCount != 1 || setupCount != 0 {
			test.Fatalf("%d secrets and %d setups are stored, want only the authenticator's secret", secretCount, setupCount)
		}
		// The next round starts with a code of the authenticator that is the user's now.
		store.current = store.current.Add(time.Minute)
	}
	test.Logf("cancelling won %d of 40 rounds", cancelledCount)
}

// Decisions: when several sessions of a user set up an authenticator at once, the
// first right code wins and ends the others' setups with their sessions.
func TestTheFirstRightCodeEndsOtherSetups(test *testing.T) {
	const sessionCount = 8
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	store.openConnections(test, 16)
	sessions, codes := make([]Session, 0, sessionCount), make([]Code, 0, sessionCount)
	for range sessionCount {
		session := store.signInAgain(test, user).Session
		if startError := store.StartTurningOn(testContext, session, testPassword, testSourceIP); startError != nil {
			test.Fatal(startError)
		}
		sessions, codes = append(sessions, session), append(codes, codeOfSecret(test, store.shownSecret(test, session), store.current))
	}
	recoveryCodes := make([][]string, sessionCount)
	confirmErrors := runAtOnce(sessionCount, func(sessionIndex int) error {
		var confirmError error
		recoveryCodes[sessionIndex], confirmError = store.ConfirmAuthenticator(testContext, sessions[sessionIndex], codes[sessionIndex], testSourceIP)
		return confirmError
	})
	checkOneSuccess(test, confirmErrors, ErrNoAuthenticatorSetup)
	for _, tableName := range []string{"sessions", "secrets", "authenticators"} {
		if rowCount := store.countRows(test, tableName); rowCount != 1 {
			test.Errorf("%s has %d rows, want only that of the first one", tableName, rowCount)
		}
	}
	winner := slices.Index(confirmErrors, nil)
	if winner < 0 {
		return
	}
	if len(recoveryCodes[winner]) != 10 {
		test.Fatalf("the first one got %d recovery codes, want ten", len(recoveryCodes[winner]))
	}
	if turnOffError := store.TurnOffSecondFactor(testContext, sessions[winner], recoveryCode(test, recoveryCodes[winner][0]), testSourceIP); turnOffError != nil {
		test.Errorf("a recovery code of the first one gives %v, want success", turnOffError)
	}
}

// Decisions, AC-14: a wrong first code neither touches the user's count nor waits for
// it. It counts for the address, waits at its limit and is audited. The right one
// clears the user's count.
func TestWrongFirstCodes(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	if startError := store.StartReplacing(testContext, user.session, store.currentCode(test, user), testSourceIP); startError != nil {
		test.Fatal(startError)
	}
	newAuthenticator := user
	newAuthenticator.secret = store.shownSecret(test, user.session)
	confirm := func(sourceIP string, code Code) error {
		_, confirmError := store.ConfirmAuthenticator(testContext, user.session, code, sourceIP)
		return confirmError
	}
	store.failCodes(test, user, 5)
	skippedCount := len(store.auditEntries(test, 0))
	wantEntry := accountEntry(user.session, "second_factor.first_code_refused", audit.ResultFailure, map[string]any{})
	wantEntries := make([]audit.Entry, 0, 21)
	wrongCode := store.wrongCode(test, newAuthenticator)
	for range 20 {
		if confirmError := confirm(testSourceIP, wrongCode); !errors.Is(confirmError, ErrWrongCode) {
			test.Fatalf("a wrong first code gives %v, want %v", confirmError, ErrWrongCode)
		}
		wantEntries = append(wantEntries, wantEntry)
	}
	wantEntries = append(wantEntries, audit.Entry{
		ActorType: audit.ActorSystem, Action: "address.wait_started", TargetType: "address", TargetID: testSourceIP,
		Result: audit.ResultSuccess, SourceIP: testSourceIP, Details: map[string]any{"waitSeconds": float64(15 * 60)},
	})
	checkWait(test, "the right one from the address", confirm(testSourceIP, store.currentCode(test, newAuthenticator)), 15*time.Minute)
	if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, wantEntries) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, wantEntries)
	}
	checkCodeWait(test, "the user's codes", store.StartReplacing(testContext, user.session, wrongRecoveryCode, testSourceIP), time.Minute)
	if confirmError := confirm("192.0.2.8", store.currentCode(test, newAuthenticator)); confirmError != nil {
		test.Errorf("the right one from another address gives %v, want success", confirmError)
	}
	if guessedUsers := store.countRows(test, "code_guesses"); guessedUsers != 0 {
		test.Errorf("%d users have a count of wrong codes, want none", guessedUsers)
	}
	if confirmError := confirm("192.0.2.8", store.currentCode(test, newAuthenticator)); !errors.Is(confirmError, ErrNoAuthenticatorSetup) {
		test.Errorf("the right one again gives %v, want %v", confirmError, ErrNoAuthenticatorSetup)
	}
}

// AC-15: the secret of an authenticator is in elohim.db only encrypted, before the
// first code and after it, and neither it nor a code, a recovery code or a token is in
// the log or the audit log.
func TestSecretsAreNowhereInTheClear(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	if startError := store.StartReplacing(testContext, user.session, recoveryCode(test, user.recoveryCodes[0]), testSourceIP); startError != nil {
		test.Fatal(startError)
	}
	setupSecret := store.shownSecret(test, user.session)
	unfinished := store.beginSignIn(test, user)
	for _, code := range []Code{store.wrongCode(test, user), wrongRecoveryCode} {
		if codeError := store.enterCode(unfinished, code); !errors.Is(codeError, ErrWrongCode) {
			test.Fatal(codeError)
		}
	}
	tokenHash := hashToken(unfinished.Token)
	storedText := store.allValues(test)
	for name, secret := range map[string]string{
		"an authenticator's secret": string(user.secret), "its key": base32.StdEncoding.EncodeToString(user.secret),
		"a setup's secret": string(setupSecret), "a setup's key": base32.StdEncoding.EncodeToString(setupSecret),
		"a recovery code": user.recoveryCodes[1], "a recovery code without dashes": strings.ReplaceAll(user.recoveryCodes[1], "-", ""),
		"the token of an unfinished sign-in": unfinished.Token,
	} {
		if strings.Contains(storedText, secret) || strings.Contains(store.logs.String(), secret) {
			test.Errorf("%s is stored or logged", name)
		}
	}
	if !strings.Contains(storedText, string(tokenHash[:])) || !strings.Contains(storedText, string(recoveryCode(test, user.recoveryCodes[1]).hash())) {
		test.Error("the search of the databases doesn't find the hashes that are there")
	}
}
