package accounts

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"elohim/internal/hub/audit"
)

// Tests for spec m2/backup, AC-12; AC numbers refer to it.

const testDataName = "elohim-backup-20261227T150405Z-v0.1.0.tar"

// useForRestore uses code for a restore in the user's session.
func (store *testStore) useForRestore(user protectedUser, code Code) (codeStep int64, useError error) {
	return store.UseCodeForRestore(context.Background(), user.session, code, testDataName, testSourceIP)
}

// AC-12: a right code works once, and gives its time step for the restored data. A wrong one is audited
// with what was to be restored.
func TestACodeForARestoreWorksOnce(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	skippedCount := len(store.auditEntries(test, 0))
	code := store.currentCode(test, user)
	if codeStep, useError := store.useForRestore(user, code); useError != nil || codeStep != store.current.Unix()/timeStepSeconds {
		test.Errorf("the code gives the time step %d (%v), want %d", codeStep, useError, store.current.Unix()/timeStepSeconds)
	}
	if entries := store.auditEntries(test, skippedCount); len(entries) != 0 {
		test.Errorf("the right code is audited as %+v, want nothing: the restore will be", entries)
	}
	if _, useError := store.useForRestore(user, code); !errors.Is(useError, ErrWrongCode) {
		test.Errorf("the same code again gives %v, want %v", useError, ErrWrongCode)
	}
	want := []audit.Entry{{
		ActorType: audit.ActorUser, ActorID: user.ID, ActorName: user.Username, SessionID: user.session.ID, SourceIP: testSourceIP,
		Action: "backup.restore_refused", TargetType: "backup", TargetName: testDataName, Result: audit.ResultFailure, Details: map[string]any{"code": "authenticator"},
	}}
	if entries := store.auditEntries(test, skippedCount); !reflect.DeepEqual(entries, want) {
		test.Errorf("audited\n%+v\nwant\n%+v", entries, want)
	}
}

// AC-12: wrong codes for a restore count together with those of the account page, up to the same wait. A
// recovery code is refused without counting, and stays unused. A session that has ended gives nothing.
func TestWrongCodesForARestoreCount(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	for range 6 {
		if _, useError := store.useForRestore(user, recoveryCode(test, user.recoveryCodes[0])); !errors.Is(useError, ErrRecoveryCodeRefused) {
			test.Errorf("a recovery code gives %v, want %v", useError, ErrRecoveryCodeRefused)
		}
	}
	for range 3 {
		if _, useError := store.useForRestore(user, store.wrongCode(test, user)); !errors.Is(useError, ErrWrongCode) {
			test.Errorf("a wrong code gives %v, want %v", useError, ErrWrongCode)
		}
	}
	for range 2 {
		if startError := store.StartReplacing(context.Background(), user.session, wrongRecoveryCode, testSourceIP); !errors.Is(startError, ErrWrongCode) {
			test.Errorf("a wrong code on the account page gives %v, want %v", startError, ErrWrongCode)
		}
	}
	_, useError := store.useForRestore(user, store.currentCode(test, user))
	checkCodeWait(test, "after five wrong codes", useError, time.Minute)
	store.current = store.current.Add(time.Minute)
	if _, useError := store.useForRestore(user, store.currentCode(test, user)); useError != nil {
		test.Errorf("after the wait the code gives %v, want success", useError)
	}
	store.current = store.current.Add(time.Minute)
	endedUser := user
	endedUser.session.ID = "another"
	if _, endedError := store.useForRestore(endedUser, store.currentCode(test, user)); !errors.Is(endedError, ErrNoSession) {
		test.Errorf("in a session that has ended the code gives %v, want %v", endedError, ErrNoSession)
	}
	store.checkSecondFactor(test, "after all that", user.User, SecondFactor{IsOn: true, IsRequired: true, RecoveryCodesLeft: 10})
}

// AC-12: of many restores at once with the same code, one gets it.
func TestSimultaneousRestoresShareACode(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	store.openConnections(test, 16)
	code := store.currentCode(test, user)
	usedCount := 0
	for _, useError := range runAtOnce(20, func(int) error {
		_, useError := store.useForRestore(user, code)
		return useError
	}) {
		if useError == nil {
			usedCount++
		}
	}
	if usedCount != 1 {
		test.Errorf("the code was taken %d times, want once", usedCount)
	}
}
