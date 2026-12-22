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

// waitForRequest waits until count requests in all have had to wait for a
// connection of pool.
func waitForRequest(test *testing.T, pool *sql.DB, count int64) {
	test.Helper()
	for deadline := time.Now().Add(stepTimeout); pool.Stats().WaitCount < count; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			test.Fatalf("%d requests waited for a connection, want %d", pool.Stats().WaitCount, count)
		}
	}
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

			releaseMain := takeConnection(test, store.mainDatabase)
			waitCountBefore := store.mainDatabase.Stats().WaitCount
			results := make(chan error, 1)
			go func() { results <- act() }()
			// What it reads first goes ahead of the test, which then takes the
			// connection back, and the audit log's, until the password is hashed.
			waitForRequest(test, store.mainDatabase, waitCountBefore+1)
			releaseMain()
			releaseMain = takeConnection(test, store.mainDatabase)
			releaseAudit := takeConnection(test, store.auditDatabase)
			select {
			case <-turns:
			case <-time.After(stepTimeout):
				test.Fatal("the password doesn't get to its turn without a connection")
			}
			select {
			case turns <- struct{}{}:
			case <-time.After(stepTimeout):
				test.Fatal("the password isn't hashed without a connection")
			}
			releaseMain()
			releaseAudit()
			if actionError := nextResult(test, results); actionError != nil {
				test.Errorf("it then gives %v, want success", actionError)
			}
		})
	}
}
