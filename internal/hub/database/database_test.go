package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	if migrateError := MigrateMain(testContext, pool, fixtureMigrations(2), "v0.1.0", test.TempDir(), discardLogger()); migrateError != nil {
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
	if migrateError := MigrateMain(testContext, pool, fixtureMigrations(1), "v0.1.0", test.TempDir(), discardLogger()); migrateError != nil {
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

// m2/hub-tls AC-9: OpenExisting never creates a database, leaves the journal
// mode of one as it is, and can write to it.
func TestOpenExistingChangesNothingByItself(test *testing.T) {
	testContext := context.Background()
	directory := test.TempDir()
	path := filepath.Join(directory, "elohim.db")
	if pool, openError := OpenExisting(testContext, path); openError == nil {
		_ = pool.Close() // the test has failed already
		test.Error("a missing database was opened")
	}
	if entries, listError := os.ReadDir(directory); listError != nil || len(entries) != 0 {
		test.Errorf("the folder holds %v (%v) after opening a missing database, want nothing", entries, listError)
	}

	createdPool := openForTest(test, path)
	if _, modeError := createdPool.ExecContext(testContext, "PRAGMA journal_mode = DELETE"); modeError != nil {
		test.Fatal(modeError)
	}
	pool, openError := OpenExisting(testContext, path)
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := pool.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	var journalMode string
	var foreignKeys, busyTimeout int
	scanError := pool.QueryRowContext(testContext, "SELECT journal_mode, foreign_keys, timeout FROM pragma_journal_mode, pragma_foreign_keys, pragma_busy_timeout").
		Scan(&journalMode, &foreignKeys, &busyTimeout)
	if scanError != nil {
		test.Fatal(scanError)
	}
	if journalMode != "delete" || foreignKeys != 1 || busyTimeout != busyTimeoutMilliseconds {
		test.Errorf("journal_mode=%s foreign_keys=%d busy_timeout=%d, want delete, 1, %d", journalMode, foreignKeys, busyTimeout, busyTimeoutMilliseconds)
	}
	if _, writeError := pool.ExecContext(testContext, "CREATE TABLE written (id INTEGER)"); writeError != nil {
		test.Error(writeError)
	}
}

// m2/hub-tls AC-9: IsLocked is about another connection's lock, and no other
// failure.
func TestIsLocked(test *testing.T) {
	testContext := context.Background()
	path := filepath.Join(test.TempDir(), "elohim.db")
	lockingPool := openForTest(test, path)
	lockingPool.SetMaxOpenConns(1)
	if _, lockError := lockingPool.ExecContext(testContext, "BEGIN IMMEDIATE"); lockError != nil {
		test.Fatal(lockError)
	}
	waitingPool := openForTest(test, path)
	waitingPool.SetMaxOpenConns(1)
	if _, timeoutError := waitingPool.ExecContext(testContext, "PRAGMA busy_timeout = 1"); timeoutError != nil {
		test.Fatal(timeoutError)
	}

	_, lockedError := waitingPool.ExecContext(testContext, "CREATE TABLE refused (id INTEGER)")
	_, syntaxError := waitingPool.ExecContext(testContext, "CREATE")

	if !IsLocked(fmt.Errorf("writing: %w", lockedError)) {
		test.Errorf("%v isn't recognized as a lock", lockedError)
	}
	if syntaxError == nil || IsLocked(syntaxError) || IsLocked(nil) {
		test.Errorf("%v or no error is taken for a lock", syntaxError)
	}
}

// m2/accounts-and-sessions AC-7: a pool never has more connections than its
// limit. Whoever needs another waits, until one is free, its context ends or the
// pool is closed, and a connection that was opened is kept for the next.
func TestAPoolHasALimitedNumberOfConnections(test *testing.T) {
	testContext := context.Background()
	path := filepath.Join(test.TempDir(), "elohim.db")
	openForTest(test, path)
	for name, openPool := range map[string]func(ctx context.Context, path string) (*sql.DB, error){"Open": Open, "OpenExisting": OpenExisting} {
		test.Run(name, func(test *testing.T) {
			pool, openError := openPool(testContext, path)
			if openError != nil {
				test.Fatal(openError)
			}
			test.Cleanup(func() {
				if closeError := pool.Close(); closeError != nil {
					test.Error(closeError)
				}
			})
			holdAll := func() []*sql.Conn {
				held := make([]*sql.Conn, 0, maximumConnections)
				for range maximumConnections {
					connection, connectError := pool.Conn(testContext)
					if connectError != nil {
						test.Fatal(connectError)
					}
					held = append(held, connection)
				}
				return held
			}
			release := func(held []*sql.Conn) {
				for _, connection := range held {
					if closeError := connection.Close(); closeError != nil {
						test.Error(closeError)
					}
				}
			}
			held := holdAll()

			timeoutContext, cancel := context.WithTimeout(testContext, 50*time.Millisecond)
			defer cancel()
			if pingError := pool.PingContext(timeoutContext); !errors.Is(pingError, context.DeadlineExceeded) {
				test.Errorf("with every connection taken, asking for another returned %v, want the timeout", pingError)
			}
			if statistics := pool.Stats(); statistics.OpenConnections != maximumConnections {
				test.Errorf("%d connections are open, want %d", statistics.OpenConnections, maximumConnections)
			}
			release(held)
			if statistics := pool.Stats(); statistics.Idle != maximumConnections || statistics.MaxIdleClosed != 0 {
				test.Errorf("%d connections are kept and %d closed after their use, want %d and none", statistics.Idle, statistics.MaxIdleClosed, maximumConnections)
			}

			held = holdAll()
			waitCountBefore := pool.Stats().WaitCount
			pingErrors := make(chan error, 1)
			go func() { pingErrors <- pool.PingContext(testContext) }()
			for deadline := time.Now().Add(20 * time.Second); pool.Stats().WaitCount == waitCountBefore; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					test.Fatal("nothing waits for a connection, with every one taken")
				}
			}
			if closeError := pool.Close(); closeError != nil {
				test.Error(closeError)
			}
			if pingError := <-pingErrors; pingError == nil {
				test.Error("a wait for a connection succeeded on a closed pool")
			}
			release(held)
		})
	}
}

// temporaryFileFolders returns the folders of the files that this process has open and
// that have no name any more, as SQLite's temporary files have none.
func temporaryFileFolders(test *testing.T) []string {
	test.Helper()
	const openFilesDirectory = "/proc/self/fd"
	entries, listError := os.ReadDir(openFilesDirectory)
	if listError != nil {
		test.Fatal(listError)
	}
	var folders []string
	for _, entry := range entries {
		// The listing's own file is closed by now.
		target, _ := os.Readlink(filepath.Join(openFilesDirectory, entry.Name()))
		if namedPath, isDeleted := strings.CutSuffix(target, " (deleted)"); isDeleted {
			folders = append(folders, filepath.Dir(namedPath))
		}
	}
	return folders
}

// The ruling on temporary files of m2/hub-image: a sort that doesn't fit into memory
// writes to the directory given, whatever characters its name has. One that can't be
// written to is an error.
func TestKeepTemporaryFilesInADirectory(test *testing.T) {
	testContext := context.Background()
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	directory := filepath.Join(test.TempDir(), `the hub's "data"; %Q`)
	if missingError := KeepTemporaryFilesIn(testContext, pool, directory); missingError == nil {
		test.Error("a directory that doesn't exist was accepted")
	}
	if createDirectoryError := os.Mkdir(directory, 0o700); createDirectoryError != nil {
		test.Fatal(createDirectoryError)
	}

	if keepError := KeepTemporaryFilesIn(testContext, pool, directory); keepError != nil {
		test.Fatal(keepError)
	}

	rows, queryError := pool.QueryContext(testContext, `
		WITH RECURSIVE numbers (number) AS (SELECT 1 UNION ALL SELECT number + 1 FROM numbers WHERE number < 15000)
		SELECT hex(randomblob(100)) AS text FROM numbers ORDER BY text`)
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	if !rows.Next() {
		test.Fatalf("the sort gave no rows: %v", rows.Err())
	}
	if folders := temporaryFileFolders(test); len(folders) != 1 || folders[0] != directory {
		test.Errorf("the sort's temporary files are in %q, want one in %q", folders, directory)
	}
}
