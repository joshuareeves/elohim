package accounts

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"elohim/internal/hub/database"
)

// AC-4: each sign-in has a new token of 32 random bytes, of which only the hash
// is stored, and the token leads to the session's user.
func TestSessionsAreFoundByTheirToken(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	firstSignIn := store.signInFirstAdmin(test)
	secondSignIn := store.signInAgain(test, firstSignIn.Session.User)

	if !tokenForm.MatchString(firstSignIn.Token) || !tokenForm.MatchString(secondSignIn.Token) || firstSignIn.Token == secondSignIn.Token {
		test.Errorf("the tokens are %q and %q, want two different ones of 32 bytes in hex", firstSignIn.Token, secondSignIn.Token)
	}
	if firstSignIn.Session.ID == secondSignIn.Session.ID || firstSignIn.Session.ID == firstSignIn.Token {
		test.Errorf("the sessions' IDs are %q and %q, want two different ones that aren't tokens", firstSignIn.Session.ID, secondSignIn.Session.ID)
	}
	for _, signIn := range []SignIn{firstSignIn, secondSignIn} {
		session, sessionError := store.Session(testContext, signIn.Token, false)
		if sessionError != nil || session != signIn.Session {
			test.Errorf("the token leads to %+v (%v), want %+v", session, sessionError, signIn.Session)
		}
		wantHash := hashToken(signIn.Token)
		var storedHash []byte
		scanError := store.mainDatabase.QueryRowContext(testContext, "SELECT token_hash FROM sessions WHERE id = ?", signIn.Session.ID).Scan(&storedHash)
		if scanError != nil || !bytes.Equal(storedHash, wantHash[:]) {
			test.Errorf("the store has %x of the token (%v), want its hash %x", storedHash, scanError, wantHash)
		}
	}
	if user := firstSignIn.Session.User; user.Username != "Admin" || user.Role != RoleAdmin || user.ID == "" {
		test.Errorf("the first user is %+v, want Admin as an admin", user)
	}
	firstHash := hashToken(firstSignIn.Token)
	for _, wrongToken := range []string{"", newToken(), firstSignIn.Session.ID, string(firstHash[:])} {
		if _, sessionError := store.Session(testContext, wrongToken, true); !errors.Is(sessionError, ErrNoSession) {
			test.Errorf("the token %q gives %v, want %v", wrongToken, sessionError, ErrNoSession)
		}
	}
}

// AC-6: a session ends 24 hours after its last use. Requests that aren't use are
// answered but don't extend it.
func TestSessionsEndWhenIdle(test *testing.T) {
	store := newTestStore(test)
	token := store.signInFirstAdmin(test).Token
	signInTime := store.current

	store.checkSession(test, token, false, signInTime.Add(24*time.Hour-time.Millisecond), true)
	store.checkSession(test, token, true, signInTime.Add(24*time.Hour), false)

	store.checkSession(test, token, true, signInTime.Add(23*time.Hour), true)
	store.checkSession(test, token, false, signInTime.Add(47*time.Hour-time.Millisecond), true)
	store.checkSession(test, token, false, signInTime.Add(47*time.Hour), false)
}

// AC-6: a session ends 14 days after sign-in, however much it is used.
func TestSessionsEndWhenTooOld(test *testing.T) {
	store := newTestStore(test)
	token := store.signInFirstAdmin(test).Token
	signInTime := store.current

	for age := 12 * time.Hour; age < 14*24*time.Hour; age += 12 * time.Hour {
		store.checkSession(test, token, true, signInTime.Add(age), true)
	}
	store.checkSession(test, token, true, signInTime.Add(14*24*time.Hour-time.Millisecond), true)
	store.checkSession(test, token, true, signInTime.Add(14*24*time.Hour), false)
}

// AC-6: a session looked up by its ID is open for as long as its token finds it, and
// looking it up is no use of it.
func TestASessionIsOpenUntilItEnds(test *testing.T) {
	testContext := context.Background()
	store := newTestStore(test)
	signIn := store.signInFirstAdmin(test)
	signInTime := store.current
	checkOpen := func(sessionID string, age time.Duration, want bool) {
		test.Helper()
		store.current = signInTime.Add(age)
		if isOpen, lookupError := store.IsSessionOpen(testContext, sessionID); lookupError != nil || isOpen != want {
			test.Errorf("after %v the session %q is open: %v (%v), want %v", age, sessionID, isOpen, lookupError, want)
		}
	}
	checkOpen(signIn.Token, 0, false)
	checkOpen("", 0, false)
	checkOpen(signIn.Session.ID, 23*time.Hour, true)
	checkOpen(signIn.Session.ID, 24*time.Hour-time.Millisecond, true)
	checkOpen(signIn.Session.ID, 24*time.Hour, false)
	for age := 12 * time.Hour; age < 14*24*time.Hour; age += 12 * time.Hour {
		store.checkSession(test, signIn.Token, true, signInTime.Add(age), true)
	}
	checkOpen(signIn.Session.ID, 14*24*time.Hour-time.Millisecond, true)
	checkOpen(signIn.Session.ID, 14*24*time.Hour, false)

	store.current = signInTime
	if signOutError := store.SignOut(testContext, signIn.Session, testSourceIP); signOutError != nil {
		test.Fatal(signOutError)
	}
	checkOpen(signIn.Session.ID, 0, false)
	givenUpContext, giveUp := context.WithCancel(testContext)
	giveUp()
	if _, lookupError := store.IsSessionOpen(givenUpContext, signIn.Session.ID); !errors.Is(lookupError, context.Canceled) {
		test.Errorf("a lookup that is given up gives %v, want its error", lookupError)
	}
}

// AC-6: the time of last use is written at most once a minute.
func TestTheLastUseIsWrittenAtMostOnceAMinute(test *testing.T) {
	store := newTestStore(test)
	token := store.signInFirstAdmin(test).Token
	signInTime := store.current
	for _, step := range []struct{ usedAfter, wantStored time.Duration }{
		{time.Minute - time.Millisecond, 0},
		{time.Minute, time.Minute},
		{2*time.Minute - time.Millisecond, time.Minute},
		{3 * time.Minute, 3 * time.Minute},
	} {
		store.checkSession(test, token, true, signInTime.Add(step.usedAfter), true)
		var lastUsedAt int64
		scanError := store.mainDatabase.QueryRowContext(context.Background(), "SELECT last_used_at FROM sessions").Scan(&lastUsedAt)
		if scanError != nil || lastUsedAt != signInTime.Add(step.wantStored).UnixMilli() {
			test.Errorf("after a use at %v the stored last use is %d (%v), want the one at %v", step.usedAfter, lastUsedAt, scanError, step.wantStored)
		}
	}
}

// Decisions: sessions that have run out are deleted, at the next sign-in.
func TestSignInDeletesSessionsThatHaveRunOut(test *testing.T) {
	store := newTestStore(test)
	idleSignIn := store.signInFirstAdmin(test)
	signInTime := store.current
	store.current = signInTime.Add(time.Hour)
	recentSignIn := store.signInAgain(test, idleSignIn.Session.User)

	store.current = signInTime.Add(24 * time.Hour)
	store.signInAgain(test, idleSignIn.Session.User)

	if _, sessionCount := store.count(test); sessionCount != 2 {
		test.Errorf("%d sessions are stored, want the two that haven't run out", sessionCount)
	}
	store.checkSession(test, recentSignIn.Token, false, store.current, true)
}

// signInAgain begins another session of the user, as a sign-in does once it has
// verified them.
func (store *testStore) signInAgain(test *testing.T, user User) SignIn {
	test.Helper()
	var signIn SignIn
	transactionError := database.InTransaction(context.Background(), store.mainDatabase, func(transaction *sql.Tx) error {
		var startError error
		signIn, startError = store.startSession(context.Background(), transaction, user)
		return startError
	})
	if transactionError != nil {
		test.Fatal(transactionError)
	}
	return signIn
}

// checkSession moves the clock to moment and checks whether the token has a
// session then. isUse is as for Session.
func (store *testStore) checkSession(test *testing.T, token string, isUse bool, moment time.Time, wantFound bool) {
	test.Helper()
	store.current = moment
	_, sessionError := store.Session(context.Background(), token, isUse)
	if wantFound && sessionError != nil {
		test.Errorf("at %v the session gives %v, want it found", moment, sessionError)
	}
	if !wantFound && !errors.Is(sessionError, ErrNoSession) {
		test.Errorf("at %v the session gives %v, want %v", moment, sessionError, ErrNoSession)
	}
}
