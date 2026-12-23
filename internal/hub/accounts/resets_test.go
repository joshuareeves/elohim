package accounts

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// Tests for spec m2/second-factor; AC numbers refer to it.

// resetEntry is the audit entry for a command's reset of the user.
func resetEntry(action string, user User, details map[string]any) audit.Entry {
	return audit.Entry{
		ActorType: audit.ActorSystem, Action: action, TargetType: "user", TargetID: user.ID, TargetName: user.Username,
		Result: audit.ResultSuccess, Details: details,
	}
}

// withoutVault returns the same users and sessions as a command has them: without the
// vault, whose master key it doesn't need.
func (store *testStore) withoutVault() *Store {
	return NewStore(store.mainDatabase, nil, store.auditLog, store.now, store.logger, store.reportEnded)
}

// AC-12, AC-14, AC-3: a reset of the password, for a username in any case, ends all
// sessions and unfinished sign-ins of the user, and nobody else's. The password from
// before stops working at once. The second factor stays, and so does the wait for its
// codes. The audit entry has the system as its actor.
func TestResettingAPassword(test *testing.T) {
	for _, isOn := range []bool{true, false} {
		test.Run(map[bool]string{true: "with a second factor", false: "without one"}[isOn], func(test *testing.T) {
			store := newTestStore(test)
			user, otherUser := protectedUser{User: store.addUser(test, "Vera", RoleViewer)}, store.addProtectedUser(test, "Olga", RoleAdmin)
			var unfinished StartedSignIn
			if isOn {
				user = store.addProtectedUser(test, "Viktor", RoleViewer)
				store.failCodes(test, user, 5)
				unfinished = store.beginSignIn(test, user)
			} else {
				user.session = store.signInAgain(test, user.User).Session
			}
			secondSession, otherUsersSignIn := store.signInAgain(test, user.User).Session, store.beginSignIn(test, otherUser)
			reportedCount, skippedCount := len(store.reportedSessionIDs), len(store.auditEntries(test, 0))
			wantCounts := map[string]int{"sessions": 1, "unfinished_sign_ins": 1}
			for _, tableName := range []string{"authenticators", "recovery_codes", "code_guesses", "users"} {
				wantCounts[tableName] = store.countRows(test, tableName)
			}

			reset, resetError := store.withoutVault().ResetPassword(context.Background(), strings.ToUpper(user.Username))
			if resetError != nil || reset.User != user.User || reset.IsSecondFactorOn != isOn {
				test.Fatalf("the reset gives %+v (%v), want one of %+v, with the second factor on: %v", reset.User, resetError, user.User, isOn)
			}
			store.checkRowCounts(test, "afterwards", wantCounts)
			store.checkUnfinished(test, "another user's", otherUsersSignIn.Token, true)
			if isOn {
				store.checkUnfinished(test, "after the reset", unfinished.Token, false)
			}
			reported := slices.Sorted(slices.Values(store.reportedSessionIDs[reportedCount:]))
			if want := slices.Sorted(slices.Values([]string{user.session.ID, secondSession.ID})); !slices.Equal(reported, want) {
				test.Errorf("reported as ended are %q, want %q", reported, want)
			}
			if entries, want := store.auditEntries(test, skippedCount), []audit.Entry{resetEntry("password.reset", user.User, map[string]any{})}; !reflect.DeepEqual(entries, want) {
				test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
			}
			if signInError := store.signIn(user.Username, testPassword); !errors.Is(signInError, ErrWrongPassword) {
				test.Errorf("the password from before gives %v, want %v", signInError, ErrWrongPassword)
			}
			store.beginWithPassword(test, user.User, reset.TemporaryPassword)
		})
	}
}

// AC-12, AC-14, AC-6, AC-3: a reset of the second factor removes the authenticator, whose
// secret goes with it, and the recovery codes, and ends sessions, unfinished sign-ins and
// open setups. The password stays: it signs a Viewer in, and leads an Admin or Operator to
// setting up a second factor. It does the rest too if there was no second factor, and says
// so.
func TestResettingASecondFactor(test *testing.T) {
	for _, role := range []Role{RoleAdmin, RoleOperator, RoleViewer} {
		for _, isOn := range []bool{true, false} {
			test.Run(string(role)+map[bool]string{true: " with one", false: " without one"}[isOn], func(test *testing.T) {
				store := newTestStore(test)
				otherUser := store.addProtectedUser(test, "Omar", RoleAdmin)
				var user protectedUser
				wantDetails := map[string]any{}
				if isOn {
					user = store.addProtectedUser(test, "Olga", role)
					if startError := store.StartReplacing(context.Background(), user.session, store.currentCode(test, user), testSourceIP); startError != nil {
						test.Fatal(startError)
					}
				} else {
					user.User = store.addUser(test, "Olga", role)
					user.session = store.signInAgain(test, user.User).Session
					if startError := store.StartTurningOn(context.Background(), user.session, testPassword, testSourceIP); startError != nil {
						test.Fatal(startError)
					}
					wantDetails["wasOffAlready"] = true
				}
				if role != RoleViewer || isOn {
					store.beginSignIn(test, user)
				}
				reportedCount, skippedCount := len(store.reportedSessionIDs), len(store.auditEntries(test, 0))

				reset, resetError := store.withoutVault().ResetSecondFactor(context.Background(), "oLGA")
				if want := (SecondFactorReset{User: user.User, WasOffAlready: !isOn}); resetError != nil || reset != want {
					test.Fatalf("the reset gives %+v (%v), want %+v", reset, resetError, want)
				}
				// What is left is the other user's.
				store.checkRowCounts(test, "afterwards", map[string]int{
					"sessions": 1, "unfinished_sign_ins": 0, "authenticators": 1, "authenticator_setups": 0, "recovery_codes": 10, "secrets": 1,
				})
				store.checkSecondFactor(test, "another user's", otherUser.User, SecondFactor{IsOn: true, IsRequired: true, RecoveryCodesLeft: 10})
				if reported := store.reportedSessionIDs[reportedCount:]; !slices.Equal(reported, []string{user.session.ID}) {
					test.Errorf("reported as ended are %q, want %q", reported, user.session.ID)
				}
				if entries, want := store.auditEntries(test, skippedCount), []audit.Entry{resetEntry("second_factor.reset", user.User, wantDetails)}; !reflect.DeepEqual(entries, want) {
					test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
				}

				result, signInError := store.SignIn(context.Background(), Credentials{Username: "Olga", Password: testPassword}, Replaced{}, testSourceIP)
				if signInError != nil {
					test.Fatal(signInError)
				}
				if role == RoleViewer {
					store.checkSession(test, result.Token, true, store.current, true)
					return
				}
				if result.UnfinishedSignIn == nil || result.UnfinishedSignIn.step != StepSetup || result.Token != "" {
					test.Fatalf("the password gives %+v, want the setup and no session", result)
				}
				if signIn, _ := store.confirmSignInSetup(test, *result.UnfinishedSignIn); isOn && signIn.RecoveryCodes[0] == user.recoveryCodes[0] {
					test.Error("the recovery codes from before are back")
				}
			})
		}
	}
}

// Decisions: a username that no user has changes nothing and isn't audited. The error has
// all usernames in their order, but not what was given, which may be a password.
func TestAnUnknownUserIsNotReset(test *testing.T) {
	store := newTestStore(test)
	resets := map[string]func(username string) error{
		"the password": func(username string) error {
			_, resetError := store.ResetPassword(context.Background(), username)
			return resetError
		},
		"the second factor": func(username string) error {
			_, resetError := store.ResetSecondFactor(context.Background(), username)
			return resetError
		},
	}
	checkUnknown := func(wantUsernames []string) {
		test.Helper()
		for name, reset := range resets {
			for _, username := range []string{"", "Olg", wrongPassword, "Olga' OR 1=1"} {
				resetError := reset(username)
				unknownUserError, isUnknown := errors.AsType[*UnknownUserError](resetError)
				if !isUnknown || !slices.Equal(unknownUserError.Usernames, wantUsernames) || username != "" && strings.Contains(resetError.Error(), username) {
					test.Errorf("a reset of %s gives %v, want an error for an unknown user, with %q", name, resetError, wantUsernames)
				}
			}
		}
	}
	checkUnknown(nil)
	for _, username := range []string{"vera", "Olga", "omar"} {
		store.addUser(test, username, RoleViewer)
	}
	valuesBefore := store.allValues(test)
	checkUnknown([]string{"Olga", "omar", "vera"})
	if store.allValues(test) != valuesBefore {
		test.Error("a reset of an unknown user changed what is stored or was audited")
	}
}

// AC-14: a reset that can't be audited changes nothing and ends no session.
func TestAnUnauditedResetChangesNothing(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	store.beginSignIn(test, user)
	store.breakAuditLog(test)
	valuesBefore := store.allValues(test)
	_, passwordError := store.ResetPassword(context.Background(), "Olga")
	_, secondFactorError := store.ResetSecondFactor(context.Background(), "Olga")
	if passwordError == nil || secondFactorError == nil {
		test.Errorf("resets without their audit entry give %v and %v, want errors", passwordError, secondFactorError)
	}
	if store.allValues(test) != valuesBefore {
		test.Error("a reset without its audit entry changed what is stored")
	}
	store.checkReported(test)
}

// AC-12: a second reset of the password cancels the temporary one of the first. The two
// commands work in either order, and the second factor's says that the password is a
// temporary one.
func TestResetsInARow(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	firstPassword := store.resetPassword(test, user.User)
	unfinished := store.beginWithPassword(test, user.User, firstPassword)
	secondPassword := store.resetPassword(test, user.User)
	store.checkUnfinished(test, "after the second reset", unfinished.Token, false)
	if signInError := store.signIn("Olga", firstPassword); !errors.Is(signInError, ErrWrongPassword) {
		test.Errorf("the first temporary password gives %v, want %v", signInError, ErrWrongPassword)
	}
	if unfinished = store.beginWithPassword(test, user.User, secondPassword); unfinished.step != StepCode {
		test.Errorf("the second temporary password leads to %q, want the code", unfinished.step)
	}

	reset, resetError := store.ResetSecondFactor(context.Background(), "Olga")
	if want := (SecondFactorReset{User: user.User, IsPasswordTemporary: true}); resetError != nil || reset != want {
		test.Errorf("the reset of the second factor gives %+v (%v), want %+v", reset, resetError, want)
	}
	if unfinished = store.beginWithPassword(test, user.User, secondPassword); unfinished.step != StepNewPassword {
		test.Errorf("without a second factor the temporary password leads to %q, want the new one", unfinished.step)
	}
	// The other way round.
	if unfinished = store.beginWithTemporaryPassword(test, user.User); unfinished.step != StepNewPassword {
		test.Errorf("a temporary password after the other reset leads to %q, want the new one", unfinished.step)
	}
}

// AC-6, AC-12, AC-13: an Admin who lost both gets back in: with the temporary password, a
// new one and a new authenticator. Then the second factor and the recovery codes work.
func TestAnAdminWhoLostBothGetsBackIn(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	store.failCodes(test, user, 5)
	if _, resetError := store.ResetSecondFactor(context.Background(), "Olga"); resetError != nil {
		test.Fatal(resetError)
	}
	unfinished := store.beginWithTemporaryPassword(test, user.User)
	if _, chooseError := store.chooseNewPassword(unfinished, newPassword); chooseError != nil {
		test.Fatal(chooseError)
	}
	atSetup := store.atStep(test, unfinished, SignInStep{Name: StepSetup, User: user.User, Remaining: 30 * time.Minute, PasswordKind: PasswordNew})
	signIn, secret := store.confirmSignInSetup(test, atSetup)
	store.checkSession(test, signIn.Token, true, store.current, true)

	// The first right code also ended the wait from before.
	if codeError := store.enterCode(store.beginWithPassword(test, user.User, newPassword), recoveryCode(test, signIn.RecoveryCodes[0])); codeError != nil {
		test.Errorf("a new recovery code gives %v, want success", codeError)
	}
	store.current = store.current.Add(time.Minute)
	if codeError := store.enterCode(store.beginWithPassword(test, user.User, newPassword), codeOfSecret(test, secret, store.current)); codeError != nil {
		test.Errorf("the next code of the new app gives %v, want success", codeError)
	}
	if codeError := store.enterCode(store.beginWithPassword(test, user.User, newPassword), recoveryCode(test, user.recoveryCodes[0])); !errors.Is(codeError, ErrWrongCode) {
		test.Errorf("a recovery code from before gives %v, want %v", codeError, ErrWrongCode)
	}
}

// checkPasswordStays checks that a request that began before the reset stored no other
// password than the temporary one, and left no session or unfinished sign-in.
func (store *testStore) checkPasswordStays(test *testing.T, user User, temporaryPassword string) {
	test.Helper()
	store.checkRowCounts(test, "after the reset", map[string]int{"sessions": 0, "unfinished_sign_ins": 0})
	store.beginWithPassword(test, user, temporaryPassword)
}

// Decisions: what began before a reset of the password doesn't undo it: neither a sign-in
// or a change whose password is checked already, nor a step.
func TestNothingUndoesAResetOfThePassword(test *testing.T) {
	newHash := passwordHash{key: []byte("a key"), salt: []byte("a salt"), cost: cheapHashCost}
	for name, begin := range map[string]func(test *testing.T, store *testStore, user User) (finish func() error, want error){
		"a sign-in": func(test *testing.T, store *testStore, user User) (func() error, error) {
			_, hash, readError := store.userWithHash(context.Background(), user.Username)
			if readError != nil {
				test.Fatal(readError)
			}
			return func() error {
				_, followError := store.followPassword(context.Background(), user, hash, Replaced{}, testSourceIP, false)
				return followError
			}, errPasswordReplaced
		},
		"a change of the password": func(test *testing.T, store *testStore, user User) (func() error, error) {
			session := store.signInAgain(test, user).Session
			_, hash, readError := store.userWithHash(context.Background(), user.Username)
			if readError != nil {
				test.Fatal(readError)
			}
			return func() error { return store.replacePassword(context.Background(), session, hash, newHash, testSourceIP) }, errPasswordReplaced
		},
		"a new password after another temporary one": func(test *testing.T, store *testStore, user User) (func() error, error) {
			unfinished := store.beginWithTemporaryPassword(test, user)
			return func() error {
				_, chooseError := store.chooseNewPassword(unfinished, newPassword)
				return chooseError
			}, ErrNoUnfinishedSignIn
		},
		"the first code of an authenticator": func(test *testing.T, store *testStore, user User) (func() error, error) {
			store.runOnMainDatabase(test, "UPDATE users SET role = 'operator'")
			unfinished := store.beginSetup(test, user)
			code := store.firstCode(test, unfinished)
			return func() error { return store.confirmSetupFrom(testSourceIP, unfinished, code) }, ErrNoUnfinishedSignIn
		},
	} {
		test.Run(name, func(test *testing.T) {
			store := newTestStore(test)
			user := store.addUser(test, "Vera", RoleViewer)
			finish, want := begin(test, store, user)
			temporaryPassword := store.resetPassword(test, user)
			if finishError := finish(); !errors.Is(finishError, want) {
				test.Errorf("finished after the reset it gives %v, want %v", finishError, want)
			}
			store.checkPasswordStays(test, user, temporaryPassword)
		})
	}
}

// Decisions: what began before a reset of the second factor turns none on, and leaves no
// session, no recovery codes and no other password.
func TestNothingUndoesAResetOfTheSecondFactor(test *testing.T) {
	for name, begin := range map[string]func(test *testing.T, store *testStore) (finish func() error, want error){
		"a code": func(test *testing.T, store *testStore) (func() error, error) {
			user := store.addProtectedUser(test, "Vera", RoleViewer)
			unfinished, code := store.beginSignIn(test, user), store.currentCode(test, user)
			return func() error { return store.enterCode(unfinished, code) }, ErrNoUnfinishedSignIn
		},
		"the first code at a sign-in": func(test *testing.T, store *testStore) (func() error, error) {
			unfinished := store.beginSetup(test, store.addUser(test, "Vera", RoleOperator))
			code := store.firstCode(test, unfinished)
			return func() error { return store.confirmSetupFrom(testSourceIP, unfinished, code) }, ErrNoUnfinishedSignIn
		},
		"the first code on the account page": func(test *testing.T, store *testStore) (func() error, error) {
			session := store.signInAgain(test, store.addUser(test, "Vera", RoleViewer)).Session
			if startError := store.StartTurningOn(context.Background(), session, testPassword, testSourceIP); startError != nil {
				test.Fatal(startError)
			}
			setup, readError := store.storedSetup(context.Background(), setupOwner{sessionID: session.ID})
			if readError != nil {
				test.Fatal(readError)
			}
			return func() error {
				_, replaceError := store.replaceAuthenticator(context.Background(), session, setup.secretName, 1, testSourceIP) // any time step
				return replaceError
			}, ErrNoAuthenticatorSetup
		},
		"starting to turn it on": func(test *testing.T, store *testStore) (func() error, error) {
			session := store.signInAgain(test, store.addUser(test, "Vera", RoleViewer)).Session
			return func() error { return store.StartTurningOn(context.Background(), session, testPassword, testSourceIP) }, ErrNoSession
		},
		"new recovery codes": func(test *testing.T, store *testStore) (func() error, error) {
			user := store.addProtectedUser(test, "Vera", RoleViewer)
			code := store.currentCode(test, user)
			return func() error {
				_, renewError := store.RenewRecoveryCodes(context.Background(), user.session, code, testSourceIP)
				return renewError
			}, ErrSecondFactorOff
		},
		"a change of the password": func(test *testing.T, store *testStore) (func() error, error) {
			session := store.signInAgain(test, store.addUser(test, "Vera", RoleViewer)).Session
			change := PasswordChange{CurrentPassword: testPassword, NewPassword: newPassword}
			return func() error { return store.ChangePassword(context.Background(), session, change, testSourceIP) }, ErrNoSession
		},
	} {
		test.Run(name, func(test *testing.T) {
			store := newTestStore(test)
			finish, want := begin(test, store)
			if _, resetError := store.ResetSecondFactor(context.Background(), "Vera"); resetError != nil {
				test.Fatal(resetError)
			}
			if finishError := finish(); !errors.Is(finishError, want) {
				test.Errorf("finished after the reset it gives %v, want %v", finishError, want)
			}
			store.checkRowCounts(test, "afterwards", map[string]int{
				"sessions": 0, "unfinished_sign_ins": 0, "authenticators": 0, "authenticator_setups": 0, "secrets": 0, "recovery_codes": 0,
			})
			if _, hash, readError := store.userWithHash(context.Background(), "Vera"); readError != nil || !hash.isOf(testPassword) {
				test.Errorf("the password isn't the one from before (%v)", readError)
			}
		})
	}
}

// Decisions: of a reset and a request at the same moment either one can come first, but
// the reset always counts: its password is the stored one, or the second factor is off,
// and no session is left.
func TestAResetAndAStepAtOnce(test *testing.T) {
	for range 5 {
		store := newTestStore(test)
		user := store.addUser(test, "Olga", RoleAdmin)
		unfinished := store.beginWithTemporaryPassword(test, user)
		store.openConnections(test, 16)
		var temporaryPassword string
		actErrors := runAtOnce(3, func(callIndex int) error {
			if callIndex == 0 {
				reset, resetError := store.ResetPassword(context.Background(), "Olga")
				temporaryPassword = reset.TemporaryPassword
				return resetError
			}
			chooseError := store.chooseOnceFree(unfinished, newPassword)
			if errors.Is(chooseError, ErrNoUnfinishedSignIn) || errors.Is(chooseError, ErrOtherStep) {
				return nil
			}
			return chooseError
		})
		if actError := errors.Join(actErrors...); actError != nil {
			test.Fatal(actError)
		}
		store.checkPasswordStays(test, user, temporaryPassword)
	}
	for range 5 {
		store := newTestStore(test)
		unfinished := store.beginSetup(test, store.addUser(test, "Olga", RoleAdmin))
		code := store.firstCode(test, unfinished)
		store.openConnections(test, 16)
		actErrors := runAtOnce(2, func(callIndex int) error {
			if callIndex == 0 {
				_, resetError := store.ResetSecondFactor(context.Background(), "Olga")
				return resetError
			}
			if confirmError := store.confirmSetupFrom(testSourceIP, unfinished, code); !errors.Is(confirmError, ErrNoUnfinishedSignIn) {
				return confirmError
			}
			return nil
		})
		if actError := errors.Join(actErrors...); actError != nil {
			test.Fatal(actError)
		}
		store.checkRowCounts(test, "after the reset of the second factor", map[string]int{
			"sessions": 0, "unfinished_sign_ins": 0, "authenticators": 0, "authenticator_setups": 0, "secrets": 0, "recovery_codes": 0,
		})
	}
}

// AC-13, AC-15: while a reset holds the database, a new password waits for it and then
// finds its sign-in ended. A test that only starts both at once can't be sure of the
// order.
func TestANewPasswordWaitsForAReset(test *testing.T) {
	store := newTestStore(test)
	unfinished := store.beginWithTemporaryPassword(test, store.addUser(test, "Vera", RoleViewer))
	store.openConnections(test, 4)
	chooseErrors := make(chan error, 1)
	resetError := database.InTransaction(context.Background(), store.mainDatabase, func(transaction *sql.Tx) error {
		if endError := endUnfinishedSignIns(context.Background(), transaction, unfinished.User.ID); endError != nil {
			return endError
		}
		go func() {
			_, chooseError := store.chooseNewPassword(unfinished, newPassword)
			chooseErrors <- chooseError
		}()
		select {
		case chooseError := <-chooseErrors:
			test.Errorf("a new password beside an open reset gives %v, want it to wait", chooseError)
			chooseErrors <- chooseError
		case <-time.After(300 * time.Millisecond): // longer than its hashing takes
		}
		return nil
	})
	if resetError != nil {
		test.Fatal(resetError)
	}
	if chooseError := <-chooseErrors; !errors.Is(chooseError, ErrNoUnfinishedSignIn) {
		test.Errorf("after the reset the new password gives %v, want %v", chooseError, ErrNoUnfinishedSignIn)
	}
	store.checkRowCounts(test, "afterwards", map[string]int{"sessions": 0, "unfinished_sign_ins": 0})
}

// AC-13: with a temporary password, no operation of a session can be reached: there is no
// session before a new password is chosen, for any role, with or without a second factor.
func TestATemporaryPasswordGivesNoSession(test *testing.T) {
	store := newTestStore(test)
	viewer, protected := store.addUser(test, "Vera", RoleViewer), store.addProtectedUser(test, "Olga", RoleAdmin)
	atNewPassword, atCode := store.beginWithTemporaryPassword(test, viewer), store.beginWithTemporaryPassword(test, protected.User)
	if codeError := store.enterCode(atCode, store.currentCode(test, protected)); codeError != nil {
		test.Fatal(codeError)
	}
	store.checkRowCounts(test, "with every other step done", map[string]int{"sessions": 0, "unfinished_sign_ins": 2})
	for _, unfinished := range []StartedSignIn{atNewPassword, atCode} {
		store.checkSession(test, unfinished.Token, true, store.current, false)
	}
}

// AC-15: a temporary password is nowhere in the databases, their audit entries and the
// logs. Its hash is only in the row of its user, until a new password is chosen.
func TestATemporaryPasswordIsStoredOnlyAsAHash(test *testing.T) {
	store := newTestStore(test)
	user := store.addUser(test, "Vera", RoleViewer)
	temporaryPassword := store.resetPassword(test, user)
	_, hash, readError := store.userWithHash(context.Background(), "Vera")
	if readError != nil {
		test.Fatal(readError)
	}
	texts := map[string]string{"after the reset": store.allValues(test)}
	unfinished := store.beginWithPassword(test, user, temporaryPassword)
	if _, chooseError := store.chooseNewPassword(unfinished, temporaryPassword); chooseError == nil {
		test.Error("the temporary password again is accepted")
	}
	texts["at the step"] = store.allValues(test)
	result, chooseError := store.chooseNewPassword(unfinished, newPassword)
	if chooseError != nil {
		test.Fatal(chooseError)
	}
	store.current = store.current.Add(time.Hour)
	if signInError := store.signIn("Vera", temporaryPassword); !errors.Is(signInError, ErrWrongPassword) {
		test.Fatal(signInError)
	}
	texts["afterwards"], texts["in the logs"] = store.allValues(test), store.logs.String()
	for name, text := range texts {
		for _, secretText := range []string{temporaryPassword, strings.ReplaceAll(temporaryPassword, "-", ""), newPassword, unfinished.Token, result.Token} {
			if strings.Contains(text, secretText) {
				test.Errorf("%s a password or token is there in the clear", name)
			}
		}
		wantHashCount := map[string]int{"after the reset": 1, "at the step": 1}[name]
		if hashCount := strings.Count(text, string(hash.key)); hashCount != wantHashCount || strings.Contains(text, hex.EncodeToString(hash.key)) {
			test.Errorf("%s the hash of the temporary password is there %d times, want %d", name, hashCount, wantHashCount)
		}
	}
}
