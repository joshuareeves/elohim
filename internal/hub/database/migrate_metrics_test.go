package database

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests for spec m1/metrics-store; AC numbers refer to it.

// AC-8: the embedded migrations of metrics.db apply to an empty database,
// which is reported once.
func TestMetricsMigrationsApplyToAnEmptyDatabase(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "metrics.db"))
	for _, wantEmpty := range []bool{true, false} {
		wasEmpty, migrateError := MigrateMetrics(context.Background(), pool, MetricsMigrations(), discardLogger())
		if migrateError != nil || wasEmpty != wantEmpty {
			test.Errorf("MigrateMetrics returned %v, %v, want %v and no error", wasEmpty, migrateError, wantEmpty)
		}
	}
	if version := schemaVersion(test, pool); version < 1 {
		test.Errorf("schema version %d, want the metrics migrations applied", version)
	}
}

// AC-8: pending migrations are applied to a database that has a schema,
// which then wasn't empty.
func TestMigrateMetricsAppliesPendingMigrations(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "metrics.db"))
	for newestVersion := 1; newestVersion <= 3; newestVersion++ {
		wasEmpty, migrateError := MigrateMetrics(context.Background(), pool, fixtureMigrations(newestVersion), discardLogger())
		if migrateError != nil || wasEmpty != (newestVersion == 1) {
			test.Errorf("migrating to version %d returned %v, %v", newestVersion, wasEmpty, migrateError)
		}
		if version := schemaVersion(test, pool); version != int64(newestVersion) {
			test.Errorf("schema version %d, want %d", version, newestVersion)
		}
	}
}

// AC-1 of m2/upgrade: a newer schema is used as it is: no error, a warning naming both versions,
// and nothing changed.
func TestMigrateMetricsAcceptsANewerSchema(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "metrics.db"))
	if _, migrateError := MigrateMetrics(context.Background(), pool, fixtureMigrations(3), discardLogger()); migrateError != nil {
		test.Fatal(migrateError)
	}
	var logs bytes.Buffer

	wasEmpty, migrateError := MigrateMetrics(context.Background(), pool, fixtureMigrations(2), slog.New(slog.NewJSONHandler(&logs, nil)))

	if migrateError != nil || wasEmpty {
		test.Errorf("MigrateMetrics returned %v, %v, want a newer schema accepted as one that wasn't empty", wasEmpty, migrateError)
	}
	if version := schemaVersion(test, pool); version != 3 {
		test.Errorf("schema version %d, want 3 (unchanged)", version)
	}
	checkNewerSchemaWarning(test, logs.Bytes())
}

// AC-8: only a file that SQLite says isn't a database or is corrupt is
// unreadable; a lock, a missing folder or a failed statement isn't.
func TestIsUnreadable(test *testing.T) {
	testContext := context.Background()
	directory := test.TempDir()

	garbagePath := filepath.Join(directory, "garbage.db")
	if writeError := os.WriteFile(garbagePath, bytes.Repeat([]byte("garbage "), 1024), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	_, notDatabaseError := Open(testContext, garbagePath)
	_, missingFolderError := Open(testContext, filepath.Join(directory, "missing", "metrics.db"))

	pool := openForTest(test, filepath.Join(directory, "metrics.db"))
	_, statementError := pool.ExecContext(testContext, "SELECT * FROM missing")
	pool.SetMaxOpenConns(2)
	holder, holderError := pool.Conn(testContext)
	waiter, waiterError := pool.Conn(testContext)
	if connectionError := errors.Join(holderError, waiterError); connectionError != nil {
		test.Fatal(connectionError)
	}
	defer func() {
		if closeError := errors.Join(holder.Close(), waiter.Close()); closeError != nil {
			test.Error(closeError)
		}
	}()
	if _, lockError := holder.ExecContext(testContext, "BEGIN IMMEDIATE"); lockError != nil {
		test.Fatal(lockError)
	}
	_, lockedError := waiter.ExecContext(testContext, "PRAGMA busy_timeout = 0; BEGIN IMMEDIATE")
	if lockedError == nil || !strings.Contains(lockedError.Error(), "locked") {
		test.Fatalf("a second write transaction returned %v, want the lock's failure", lockedError)
	}
	if _, rollbackError := holder.ExecContext(testContext, "ROLLBACK"); rollbackError != nil {
		test.Fatal(rollbackError)
	}

	for name, testCase := range map[string]struct {
		failure error
		want    bool
	}{
		"not a database":         {notDatabaseError, true},
		"not a database, joined": {errors.Join(errors.New("closing"), fmt.Errorf("opening: %w", notDatabaseError)), true},
		"a missing folder":       {missingFolderError, false},
		"a failed statement":     {statementError, false},
		"a lock":                 {lockedError, false},
		"not from SQLite":        {errors.New("file is not a database"), false},
		"no failure":             {nil, false},
	} {
		if testCase.failure == nil && name != "no failure" {
			test.Errorf("%s: no failure to judge", name)
		}
		if unreadable := IsUnreadable(testCase.failure); unreadable != testCase.want {
			test.Errorf("%s: IsUnreadable(%v) = %v, want %v", name, testCase.failure, unreadable, testCase.want)
		}
	}
}
