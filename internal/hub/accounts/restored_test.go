package accounts

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// m2/backup, AC-10 (settled: used codes): no code that was used before a restore works a second time,
// not even one of the next time step, which the hub accepts too. The restored database doesn't know
// of any of them. The first code that nobody can have used works.
func TestNoUsedCodeWorksAfterARestore(test *testing.T) {
	const timeStep = timeStepSeconds * time.Second
	for _, testCase := range []struct {
		name string
		// codeSteps is how many time steps after now the code for the restore was, or 0 if there
		// was none.
		codeSteps int64
		// lastUsedSteps is the latest time step after now whose code mustn't work.
		lastUsedSteps int
	}{
		{"with the command", 0, 1},
		{"with a code of the next time step", 1, 1},
		{"with a code that is ahead of the hub's clock by now", 2, 2},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			store := newTestStore(test)
			vera := store.addProtectedUser(test, "Vera", RoleViewer)
			restoredAt := store.current
			if codeError := store.enterCode(store.beginSignIn(test, vera), codeOfSecret(test, vera.secret, restoredAt.Add(timeStep))); codeError != nil {
				test.Fatalf("before the restore, a code of the next time step gives %v", codeError)
			}
			// The restored database is from before that.
			store.runOnMainDatabase(test, "UPDATE authenticators SET last_used_step = 0")
			codeStep := int64(0)
			if testCase.codeSteps != 0 {
				codeStep = restoredAt.Unix()/timeStepSeconds + testCase.codeSteps
			}

			endError := database.InTransaction(context.Background(), store.mainDatabase, func(transaction *sql.Tx) error {
				return EndRestoredSignIns(context.Background(), transaction, restoredAt, codeStep)
			})
			if endError != nil {
				test.Fatal(endError)
			}

			for stepsAfter := -1; stepsAfter <= testCase.lastUsedSteps; stepsAfter++ {
				code := codeOfSecret(test, vera.secret, restoredAt.Add(time.Duration(stepsAfter)*timeStep))
				// As early as the hub accepts it otherwise.
				store.current = restoredAt.Add(time.Duration(max(stepsAfter-acceptedStepDistance, 0)) * timeStep)
				if codeError := store.enterCode(store.beginSignIn(test, vera), code); !errors.Is(codeError, ErrWrongCode) {
					test.Errorf("a code %+d steps after the restore gives %v, want ErrWrongCode", stepsAfter, codeError)
				}
			}
			store.current = restoredAt.Add(time.Duration(testCase.lastUsedSteps) * timeStep)
			firstNewCode := codeOfSecret(test, vera.secret, store.current.Add(timeStep))
			if codeError := store.enterCode(store.beginSignIn(test, vera), firstNewCode); codeError != nil {
				test.Errorf("the first new code gives %v", codeError)
			}
		})
	}
}

// m2/backup, "After the swap": a temporary password from before a restore has run out, since it may
// have been used, also if the clock is set back afterwards. A new reset gives one that works, and
// passwords that users have chosen stay.
func TestTemporaryPasswordsEndWithARestore(test *testing.T) {
	store := newTestStore(test)
	resetUser, otherUser := store.addUser(test, "Vera", RoleViewer), store.addUser(test, "Otto", RoleViewer)
	temporaryPassword := store.resetPassword(test, resetUser)
	restoredAt := store.current.Add(time.Minute)

	endError := database.InTransaction(context.Background(), store.mainDatabase, func(transaction *sql.Tx) error {
		return EndRestoredSignIns(context.Background(), transaction, restoredAt, 0)
	})
	if endError != nil {
		test.Fatal(endError)
	}

	for _, elapsed := range []time.Duration{0, -30 * time.Minute, -time.Hour} {
		store.current = restoredAt.Add(elapsed)
		skippedCount := len(store.auditEntries(test, 0))
		if signInError := store.signIn("Vera", temporaryPassword); !errors.Is(signInError, ErrWrongPassword) {
			test.Errorf("%v after the restore the temporary password gives %v, want ErrWrongPassword", elapsed, signInError)
		}
		want := []audit.Entry{anonymousEntry("sign_in.failed", audit.ResultFailure, resetUser, map[string]any{"temporaryPasswordRanOut": true})}
		if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, want) {
			test.Errorf("%v after the restore audited\n%+v\nwant\n%+v", elapsed, entries, want)
		}
	}
	store.current = restoredAt
	if signInError := store.signIn(otherUser.Username, testPassword); signInError != nil {
		test.Errorf("a password that the user has chosen gives %v", signInError)
	}
	store.beginWithTemporaryPassword(test, resetUser)
}
