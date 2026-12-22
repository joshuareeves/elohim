package accounts

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// Tests for spec m2/accounts-and-sessions; AC numbers refer to it.

const (
	testSourceIP = "192.0.2.7"
	testPassword = "correct horse battery"
)

// testStore is a store over a migrated elohim.db and audit.db in a fresh
// directory, with a clock the test moves and everything it logged.
type testStore struct {
	*Store
	current       time.Time
	auditDatabase *sql.DB
	logs          *bytes.Buffer
}

func newTestStore(test *testing.T) *testStore {
	test.Helper()
	directory := test.TempDir()
	quietLogger := slog.New(slog.DiscardHandler)
	mainDatabase := openDatabase(test, filepath.Join(directory, "elohim.db"))
	migrateError := database.MigrateMain(context.Background(), mainDatabase, database.MainMigrations(), filepath.Join(directory, "snapshots"), quietLogger)
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	auditDatabase := openDatabase(test, filepath.Join(directory, "audit.db"))
	if migrateAuditError := database.MigrateAudit(context.Background(), auditDatabase, database.AuditMigrations(), quietLogger); migrateAuditError != nil {
		test.Fatal(migrateAuditError)
	}
	store := &testStore{current: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC), auditDatabase: auditDatabase, logs: &bytes.Buffer{}}
	store.Store = NewStore(mainDatabase, audit.New(auditDatabase), func() time.Time { return store.current }, slog.New(slog.NewJSONHandler(store.logs, nil)))
	return store
}

// openDatabase opens a database with a single connection, so that a store that
// asks for a second one while it holds one never goes on, and the test fails
// (AC-7). A test in which transactions race needs openConnections.
func openDatabase(test *testing.T, path string) *sql.DB {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	pool.SetMaxOpenConns(1)
	test.Cleanup(func() {
		if closeError := pool.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	return pool
}

// openConnections lets elohim.db have count connections, and opens them all, so
// that transactions that start together don't wait for one another to connect.
func (store *testStore) openConnections(test *testing.T, count int) {
	test.Helper()
	store.mainDatabase.SetMaxOpenConns(count)
	store.mainDatabase.SetMaxIdleConns(count)
	connections := make([]*sql.Conn, 0, count)
	for range count {
		connection, connectError := store.mainDatabase.Conn(context.Background())
		if connectError != nil {
			test.Fatal(connectError)
		}
		connections = append(connections, connection)
	}
	for _, connection := range connections {
		if closeError := connection.Close(); closeError != nil {
			test.Fatal(closeError)
		}
	}
}

// issueSetupToken is IssueSetupToken for a store that must have no users.
func (store *testStore) issueSetupToken(test *testing.T) string {
	test.Helper()
	token, issueError := store.IssueSetupToken(context.Background())
	if issueError != nil {
		test.Fatal(issueError)
	}
	if token == "" {
		test.Fatal("the store gave no setup token")
	}
	return token
}

// signInFirstAdmin sets the hub up and returns the admin's session.
func (store *testStore) signInFirstAdmin(test *testing.T) SignIn {
	test.Helper()
	signIn, setupError := store.CompleteSetup(context.Background(),
		Setup{Token: store.issueSetupToken(test), Username: "Admin", Password: testPassword}, testSourceIP)
	if setupError != nil {
		test.Fatal(setupError)
	}
	return signIn
}

func (store *testStore) auditRecords(test *testing.T) []audit.Record {
	test.Helper()
	records, readError := store.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		test.Fatal(readError)
	}
	return records
}

// count returns how many users and sessions are stored.
func (store *testStore) count(test *testing.T) (userCount, sessionCount int) {
	test.Helper()
	scanError := store.mainDatabase.QueryRowContext(context.Background(), "SELECT (SELECT COUNT(*) FROM users), (SELECT COUNT(*) FROM sessions)").
		Scan(&userCount, &sessionCount)
	if scanError != nil {
		test.Fatal(scanError)
	}
	return userCount, sessionCount
}
