package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// fixtureMigrationSQL stands in for real migrations: this spec ships no
// product tables. Version 2 adds a foreign key for TestOpenEnforcesForeignKeys.
var fixtureMigrationSQL = []string{
	"-- +goose Up\nCREATE TABLE owners (id INTEGER PRIMARY KEY);\n",
	"-- +goose Up\nCREATE TABLE pets (id INTEGER PRIMARY KEY, owner_id INTEGER NOT NULL REFERENCES owners (id));\n",
	"-- +goose Up\nALTER TABLE owners ADD COLUMN name TEXT;\n",
}

// fixtureMigrations returns migrations 1 through newestVersion.
func fixtureMigrations(newestVersion int) fs.FS {
	files := fstest.MapFS{}
	for version := 1; version <= newestVersion; version++ {
		name := fmt.Sprintf("%05d_fixture.sql", version)
		files[name] = &fstest.MapFile{Data: []byte(fixtureMigrationSQL[version-1])}
	}
	return files
}

func openForTest(test *testing.T, path string) *sql.DB {
	test.Helper()
	pool, openError := Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := pool.Close(); closeError != nil {
			test.Errorf("closing %s: %v", path, closeError)
		}
	})
	return pool
}

func discardLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

func schemaVersion(test *testing.T, pool *sql.DB) int64 {
	test.Helper()
	var version int64
	if scanError := pool.QueryRowContext(context.Background(), "SELECT MAX(version_id) FROM goose_db_version").Scan(&version); scanError != nil {
		test.Fatal(scanError)
	}
	return version
}

func snapshotFileNames(test *testing.T, snapshotDirectory string) []string {
	test.Helper()
	entries, readError := os.ReadDir(snapshotDirectory)
	if os.IsNotExist(readError) {
		return nil
	}
	if readError != nil {
		test.Fatal(readError)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func migrateForTest(test *testing.T, pool *sql.DB, newestVersion int, snapshotDirectory string) {
	test.Helper()
	if migrateError := MigrateMain(context.Background(), pool, fixtureMigrations(newestVersion), "v0.1.0", snapshotDirectory, discardLogger()); migrateError != nil {
		test.Fatalf("migrating to version %d: %v", newestVersion, migrateError)
	}
}

// AC-5: the embedded migrations load and apply to a new database.
func TestMainMigrationsApplyToANewDatabase(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	if migrateError := MigrateMain(context.Background(), pool, MainMigrations(), "v0.1.0", test.TempDir(), discardLogger()); migrateError != nil {
		test.Fatal(migrateError)
	}
	if version := schemaVersion(test, pool); version < 1 {
		test.Errorf("schema version %d after applying the embedded migrations, want at least 1", version)
	}
}

// AC-5, AC-6: a new database is migrated without a snapshot.
func TestMigrateMainAppliesMigrationsToANewDatabaseWithoutSnapshot(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	snapshotDirectory := filepath.Join(test.TempDir(), "snapshots")

	migrateForTest(test, pool, 2, snapshotDirectory)

	if version := schemaVersion(test, pool); version != 2 {
		test.Errorf("schema version %d, want 2", version)
	}
	if names := snapshotFileNames(test, snapshotDirectory); len(names) != 0 {
		test.Errorf("snapshots %v taken of a new database, want none", names)
	}
}

// AC-6: nothing pending, no snapshot.
func TestMigrateMainTakesNoSnapshotWhenNothingIsPending(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	snapshotDirectory := filepath.Join(test.TempDir(), "snapshots")
	migrateForTest(test, pool, 2, snapshotDirectory)

	migrateForTest(test, pool, 2, snapshotDirectory)

	if names := snapshotFileNames(test, snapshotDirectory); len(names) != 0 {
		test.Errorf("snapshots %v taken with nothing pending, want none", names)
	}
}

// AC-6: pending migrations on an existing database are preceded by a
// snapshot of the old schema, named with its version and a UTC timestamp.
func TestMigrateMainSnapshotsTheExistingDatabaseBeforeApplyingPendingMigrations(test *testing.T) {
	testContext := context.Background()
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	snapshotDirectory := filepath.Join(test.TempDir(), "snapshots")
	migrateForTest(test, pool, 1, snapshotDirectory)
	if _, insertError := pool.ExecContext(testContext, "INSERT INTO owners (id) VALUES (7)"); insertError != nil {
		test.Fatal(insertError)
	}

	migrateForTest(test, pool, 2, snapshotDirectory)

	names := snapshotFileNames(test, snapshotDirectory)
	if len(names) != 1 || !snapshotNamePattern.MatchString(names[0]) || !strings.HasSuffix(names[0], "-v1.db") {
		test.Fatalf("snapshots %v, want one elohim-<UTC timestamp>-v1.db", names)
	}
	snapshot := openForTest(test, filepath.Join(snapshotDirectory, names[0]))
	if version := schemaVersion(test, snapshot); version != 1 {
		test.Errorf("snapshot schema version %d, want 1", version)
	}
	var ownerCount, petsTables int
	if scanError := snapshot.QueryRowContext(testContext, "SELECT COUNT(*) FROM owners").Scan(&ownerCount); scanError != nil {
		test.Fatal(scanError)
	}
	if scanError := snapshot.QueryRowContext(testContext, "SELECT COUNT(*) FROM sqlite_schema WHERE name = 'pets'").Scan(&petsTables); scanError != nil {
		test.Fatal(scanError)
	}
	if ownerCount != 1 || petsTables != 0 {
		test.Errorf("snapshot has %d owners and %d pets tables, want the pre-migration state (1, 0)", ownerCount, petsTables)
	}
	if version := schemaVersion(test, pool); version != 2 {
		test.Errorf("schema version %d after migrating, want 2", version)
	}
}

// AC-6: a new snapshot is followed by the deletion of old ones.
func TestMigrateMainDeletesOldSnapshots(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	snapshotDirectory := filepath.Join(test.TempDir(), "snapshots")
	migrateForTest(test, pool, 1, snapshotDirectory)
	olderSnapshot := "elohim-20200101T000000Z-v1.db"
	writeSnapshotDatabase(test, snapshotDirectory, olderSnapshot, 1, 0)

	migrateForTest(test, pool, 2, snapshotDirectory)

	if names := snapshotFileNames(test, snapshotDirectory); len(names) != 1 || names[0] == olderSnapshot {
		test.Errorf("snapshots %v, want only the new one of version 1", names)
	}
}

// AC-7: if the snapshot can't be written, no migration is applied.
func TestMigrateMainAppliesNothingWhenTheSnapshotFails(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	// A regular file where the snapshot directory should be makes the
	// snapshot fail deterministically, even when tests run as root.
	snapshotDirectory := filepath.Join(test.TempDir(), "snapshots")
	if writeError := os.WriteFile(snapshotDirectory, []byte("not a directory"), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	migrateForTest(test, pool, 1, snapshotDirectory)

	migrateError := MigrateMain(context.Background(), pool, fixtureMigrations(2), "v0.1.0", snapshotDirectory, discardLogger())

	if migrateError == nil || !strings.Contains(migrateError.Error(), "snapshot") {
		test.Fatalf("MigrateMain error = %v, want a snapshot error", migrateError)
	}
	if version := schemaVersion(test, pool); version != 1 {
		test.Errorf("schema version %d after a failed snapshot, want 1 (unchanged)", version)
	}
}

// AC-8: a schema newer than the newest migration is refused, naming both
// versions, and the database is left unchanged.
func TestMigrateMainRefusesASchemaNewerThanItsMigrations(test *testing.T) {
	testContext := context.Background()
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	snapshotDirectory := filepath.Join(test.TempDir(), "snapshots")
	migrateForTest(test, pool, 3, snapshotDirectory)
	var rowsBefore int
	if scanError := pool.QueryRowContext(testContext, "SELECT COUNT(*) FROM goose_db_version").Scan(&rowsBefore); scanError != nil {
		test.Fatal(scanError)
	}

	migrateError := MigrateMain(testContext, pool, fixtureMigrations(2), "v0.1.0", snapshotDirectory, discardLogger())

	if migrateError == nil {
		test.Fatal("MigrateMain accepted a schema newer than its migrations")
	}
	if newerError, isNewer := errors.AsType[*NewerSchemaError](migrateError); !isNewer || *newerError != (NewerSchemaError{SchemaVersion: 3, NewestVersion: 2}) {
		test.Errorf("the error is %#v, want a NewerSchemaError about the versions 3 and 2", migrateError)
	}
	if message := migrateError.Error(); !strings.Contains(message, "version 3") || !strings.Contains(message, "migration 2") {
		test.Errorf("error %q doesn't state both versions (3 and 2)", message)
	}
	var rowsAfter int
	if scanError := pool.QueryRowContext(testContext, "SELECT COUNT(*) FROM goose_db_version").Scan(&rowsAfter); scanError != nil {
		test.Fatal(scanError)
	}
	if version := schemaVersion(test, pool); version != 3 || rowsAfter != rowsBefore {
		test.Errorf("schema version %d with %d version rows, want 3 with %d (unchanged)", version, rowsAfter, rowsBefore)
	}
	if names := snapshotFileNames(test, snapshotDirectory); len(names) != 0 {
		test.Errorf("snapshots %v taken for a refused schema, want none", names)
	}
}

// AC-17: a snapshot that fails part-way, here because a shutdown
// signal cancelled it, leaves no file that pruning would count.
func TestWriteSnapshotLeavesNoFileWhenCancelled(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	snapshotDirectory := filepath.Join(test.TempDir(), "snapshots")
	migrateForTest(test, pool, 1, snapshotDirectory)
	cancelledContext, cancel := context.WithCancel(context.Background())
	cancel()

	_, snapshotError := writeSnapshot(cancelledContext, pool, snapshotDirectory, 1)

	if !errors.Is(snapshotError, context.Canceled) {
		test.Errorf("writeSnapshot error = %v, want context.Canceled", snapshotError)
	}
	if names := snapshotFileNames(test, snapshotDirectory); len(names) != 0 {
		test.Errorf("files %v left after a cancelled snapshot, want none", names)
	}
}

// AC-6: an existing snapshot with the same name is never overwritten or
// removed by a failed attempt.
func TestWriteSnapshotNeverReplacesAnExistingFile(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	snapshotDirectory := test.TempDir()
	migrateForTest(test, pool, 1, snapshotDirectory)
	firstPath, firstError := writeSnapshot(context.Background(), pool, snapshotDirectory, 1)
	if firstError != nil {
		test.Fatal(firstError)
	}

	// Same second and version give the same name: the next attempt must fail
	// without touching the existing snapshot. A few attempts cover the clock
	// ticking over between two calls.
	for attempt := 1; attempt <= 3; attempt++ {
		secondPath, secondError := writeSnapshot(context.Background(), pool, snapshotDirectory, 1)
		if secondError == nil {
			if secondPath == firstPath {
				test.Fatalf("a second snapshot overwrote %s", firstPath)
			}
			firstPath = secondPath
			continue
		}
		if _, inspectError := os.Stat(firstPath); inspectError != nil {
			test.Fatalf("the existing snapshot was removed: %v", inspectError)
		}
		return
	}
	test.Fatal("never produced a name clash to test")
}

// m2/backup AC-5: the newest version that NewestVersion tells from the files alone is the
// one that the hub brings a database up to. A file that isn't a migration is an error.
func TestNewestVersionIsTheOneMigratedTo(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	for name, migrations := range map[string]fs.FS{"main": MainMigrations(), "audit": AuditMigrations(), "metrics": MetricsMigrations()} {
		_, want, versionsError := SchemaVersions(context.Background(), pool, migrations)
		if versionsError != nil {
			test.Fatal(versionsError)
		}
		if newestVersion, versionError := NewestVersion(migrations); versionError != nil || newestVersion != want || want == 0 {
			test.Errorf("the newest %s version is %d (%v), want %d", name, newestVersion, versionError, want)
		}
	}
	if _, versionError := NewestVersion(fstest.MapFS{"notes.txt": {}}); versionError == nil {
		test.Error("a folder with another file gives no error")
	}
}

// AC-17: pruning stops when a shutdown signal cancels its context.
func TestPruneSnapshotsStopsWhenCancelled(test *testing.T) {
	snapshotDirectory := test.TempDir()
	for day := 1; day <= 5; day++ {
		writeSnapshotDatabase(test, snapshotDirectory, fmt.Sprintf("elohim-202001%02dT000000Z-v1.db", day), 1, 1)
	}
	cancelledContext, cancel := context.WithCancel(context.Background())
	cancel()

	pruneError := pruneSnapshots(cancelledContext, snapshotDirectory, "elohim-20200105T000000Z-v1.db")

	if !errors.Is(pruneError, context.Canceled) {
		test.Errorf("pruneSnapshots error = %v, want context.Canceled", pruneError)
	}
	if names := snapshotFileNames(test, snapshotDirectory); len(names) != 5 {
		test.Errorf("%d files left, want all 5 (nothing deleted after cancellation)", len(names))
	}
}

// m2/hub-tls AC-9: SchemaVersions gives the database's version and the newest
// known one, and leaves a database without a schema without one.
func TestSchemaVersionsOnlyReads(test *testing.T) {
	testContext := context.Background()
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	for _, migratedTo := range []int64{0, 1, 3} {
		if migratedTo > 0 {
			if migrateError := MigrateMain(testContext, pool, fixtureMigrations(int(migratedTo)), "v0.1.0", test.TempDir(), discardLogger()); migrateError != nil {
				test.Fatal(migrateError)
			}
		}
		currentVersion, newestVersion, versionsError := SchemaVersions(testContext, pool, fixtureMigrations(2))
		if versionsError != nil || currentVersion != migratedTo || newestVersion != 2 {
			test.Errorf("versions %d and %d (%v), want %d and 2", currentVersion, newestVersion, versionsError, migratedTo)
		}
		var objectCount int
		if scanError := pool.QueryRowContext(testContext, "SELECT COUNT(*) FROM sqlite_schema").Scan(&objectCount); scanError != nil {
			test.Fatal(scanError)
		}
		if migratedTo == 0 && objectCount != 0 {
			test.Errorf("reading the version of an empty database made %d tables", objectCount)
		}
	}
}
