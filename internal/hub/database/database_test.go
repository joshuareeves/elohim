package database

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// AC-5: the database is created if missing, and every pooled connection has
// WAL mode, foreign keys and a busy timeout.
func TestOpenCreatesTheFileWithWALForeignKeysAndBusyTimeout(test *testing.T) {
	testContext := context.Background()
	path := filepath.Join(test.TempDir(), "elohim.db")

	pool := openForTest(test, path)
	if _, inspectError := os.Stat(path); inspectError != nil {
		test.Fatalf("database file not created: %v", inspectError)
	}

	// Two connections held at once, so the pragmas are checked on more than
	// the first connection of the pool.
	for connectionIndex := range 2 {
		connection, connectionError := pool.Conn(testContext)
		if connectionError != nil {
			test.Fatalf("connection %d: %v", connectionIndex, connectionError)
		}
		test.Cleanup(func() {
			if closeError := connection.Close(); closeError != nil {
				test.Error(closeError)
			}
		})

		var journalMode string
		var foreignKeys, busyTimeout int
		if scanError := connection.QueryRowContext(testContext, "PRAGMA journal_mode").Scan(&journalMode); scanError != nil {
			test.Fatal(scanError)
		}
		if scanError := connection.QueryRowContext(testContext, "PRAGMA foreign_keys").Scan(&foreignKeys); scanError != nil {
			test.Fatal(scanError)
		}
		if scanError := connection.QueryRowContext(testContext, "PRAGMA busy_timeout").Scan(&busyTimeout); scanError != nil {
			test.Fatal(scanError)
		}
		if journalMode != "wal" || foreignKeys != 1 || busyTimeout != busyTimeoutMilliseconds {
			test.Errorf("connection %d: journal_mode=%s foreign_keys=%d busy_timeout=%d, want wal, 1, %d",
				connectionIndex, journalMode, foreignKeys, busyTimeout, busyTimeoutMilliseconds)
		}
	}
}

// AC-5: foreign keys are enforced, not just declared.
func TestOpenEnforcesForeignKeys(test *testing.T) {
	testContext := context.Background()
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	if migrateError := MigrateMain(testContext, pool, fixtureMigrations(2), test.TempDir(), discardLogger()); migrateError != nil {
		test.Fatal(migrateError)
	}

	_, insertError := pool.ExecContext(testContext, "INSERT INTO pets (id, owner_id) VALUES (1, 42)")
	if insertError == nil {
		test.Fatal("inserting a pet with no owner succeeded; foreign keys are not enforced")
	}
}

// AC-17: closing the pool checkpoints the WAL and leaves no -wal file.
func TestCloseLeavesNoWALFile(test *testing.T) {
	testContext := context.Background()
	path := filepath.Join(test.TempDir(), "elohim.db")
	pool, openError := Open(testContext, path)
	if openError != nil {
		test.Fatal(openError)
	}
	if migrateError := MigrateMain(testContext, pool, fixtureMigrations(1), test.TempDir(), discardLogger()); migrateError != nil {
		test.Fatal(migrateError)
	}
	if _, insertError := pool.ExecContext(testContext, "INSERT INTO owners (id) VALUES (1)"); insertError != nil {
		test.Fatal(insertError)
	}
	if _, inspectError := os.Stat(path + "-wal"); inspectError != nil {
		test.Fatalf("expected a -wal file while open (is WAL mode on?): %v", inspectError)
	}

	if closeError := pool.Close(); closeError != nil {
		test.Fatal(closeError)
	}

	if _, inspectError := os.Stat(path + "-wal"); !errors.Is(inspectError, os.ErrNotExist) {
		test.Errorf("-wal file left behind after Close (stat error: %v)", inspectError)
	}
}
