package accounts

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// stepTimeout is only there so that a test fails instead of never ending.
const stepTimeout = 10 * time.Second

// takeConnection takes the pool's only connection, which must become free, and
// returns what gives it back.
func takeConnection(test *testing.T, pool *sql.DB) (release func()) {
	test.Helper()
	timeoutContext, cancel := context.WithTimeout(context.Background(), stepTimeout)
	defer cancel()
	connection, connectError := pool.Conn(timeoutContext)
	if connectError != nil {
		test.Fatalf("the database's connection isn't free: %v", connectError)
	}
	return func() {
		if closeError := connection.Close(); closeError != nil {
			test.Error(closeError)
		}
	}
}

// takeConnectionsAtTurn takes the only connections of both databases once a
// password gets its turn, which must happen while it has them, and returns what
// gives them back.
func (store *testStore) takeConnectionsAtTurn(test *testing.T, turns <-chan struct{}) (release func()) {
	test.Helper()
	for deadline := time.Now().Add(stepTimeout); time.Now().Before(deadline); {
		releaseMain, releaseAudit := takeConnection(test, store.mainDatabase), takeConnection(test, store.auditDatabase)
		select {
		case <-turns:
			return func() {
				releaseMain()
				releaseAudit()
			}
		case <-time.After(20 * time.Millisecond):
			// What is read before the turn goes ahead meanwhile, one read at a time.
			releaseMain()
			releaseAudit()
		}
	}
	test.Fatal("the password doesn't get to its turn without a connection")
	return nil
}

// AC-7: signing in, changing the password and setup hold no database connection
// while the password waits for its turn or is hashed, and need none to go on. The
// queue would otherwise take connections from the rest of the hub.
func TestNoConnectionIsHeldWhileAPasswordIsHashed(test *testing.T) {
	for name, prepare := range map[string]func(test *testing.T, store *testStore) (act func() error){
		"signing in": func(test *testing.T, store *testStore) func() error {
			store.signInFirstAdmin(test)
			return func() error { return store.signIn("Admin", testPassword) }
		},
		"signing in with an allowance": func(test *testing.T, store *testStore) func() error {
			store.signInFirstAdmin(test)
			store.failUntilWait(test, "Admin")
			store.allow(test, testSourceIP)
			return func() error { return store.signIn("Admin", testPassword) }
		},
		"changing the password": func(test *testing.T, store *testStore) func() error {
			session := store.signInFirstAdmin(test).Session
			change := PasswordChange{CurrentPassword: testPassword, NewPassword: newPassword}
			return func() error { return store.ChangePassword(context.Background(), session, change, testSourceIP) }
		},
		"setup": func(test *testing.T, store *testStore) func() error {
			setup := Setup{Token: store.issueSetupToken(test), Username: "Admin", Password: testPassword}
			return func() error {
				_, setupError := store.CompleteSetup(context.Background(), setup, testSourceIP)
				return setupError
			}
		},
	} {
		test.Run(name, func(test *testing.T) {
			store := newTestStore(test)
			act := prepare(test, store)
			// Without a buffer, a password takes its turn only when the test receives,
			// and gives it back, once it's hashed, only when the test sends.
			turns := make(chan struct{})
			store.hashing.turns = turns

			results := make(chan error, 1)
			go func() { results <- act() }()
			releaseConnections := store.takeConnectionsAtTurn(test, turns)
			select {
			case turns <- struct{}{}:
			case <-time.After(stepTimeout):
				test.Fatal("the password isn't hashed without a connection")
			}
			releaseConnections()
			if actionError := nextResult(test, results); actionError != nil {
				test.Errorf("it then gives %v, want success", actionError)
			}
		})
	}
}
