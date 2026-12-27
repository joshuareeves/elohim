package backup

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

// AC-3: while the hub changes its databases all the time, a backup has a sound copy of
// each, and every change in the main database has its entry in the audit log.
func TestBackupOfAHubInUseIsConsistent(test *testing.T) {
	hub := newTestHub(test)
	// So that copying the main database takes a while, in which other changes are made.
	if fillError := hub.change("filling", make([]byte, 20<<20)); fillError != nil {
		test.Fatal(fillError)
	}
	var isDone atomic.Bool
	changesEnded := make(chan error, 1)
	go func() {
		for changeNumber := 0; !isDone.Load(); changeNumber++ {
			if changeError := hub.change(fmt.Sprintf("change-%d", changeNumber), []byte("content")); changeError != nil {
				changesEnded <- changeError
				return
			}
		}
		changesEnded <- nil
	}()
	defer func() {
		isDone.Store(true)
		if changeError := <-changesEnded; changeError != nil {
			test.Errorf("changing the databases during a backup: %v", changeError)
		}
	}()

	hasOverlapped := false
	for attempt := 0; attempt < 50 && !hasOverlapped; attempt++ {
		folder, destination := test.TempDir(), test.TempDir()
		file, backupError := hub.makeBackup(context.Background(), folder, true)
		if backupError != nil {
			test.Fatal(backupError)
		}
		if _, readError := newTestUse(folder).read(context.Background(), file.Name, destination, hub.config.KeyVault); readError != nil {
			test.Fatal(readError)
		}
		restoredDatabases := map[string]*sql.DB{}
		for _, name := range []string{mainDatabaseName, auditDatabaseName, metricsDatabaseName} {
			restoredDatabases[name] = openTestDatabase(test, filepath.Join(destination, name))
			if findings := queryTexts(test, restoredDatabases[name], "PRAGMA integrity_check"); len(findings) != 1 || !hasText(findings, "ok") {
				test.Errorf("SQLite finds faults in the copy of %s: %v", name, findings)
			}
		}
		auditedNames := queryTexts(test, restoredDatabases[auditDatabaseName], "SELECT target_id FROM audit_entries WHERE action = 'test.changed'")
		changedNames := queryTexts(test, restoredDatabases[mainDatabaseName], "SELECT name FROM secrets")
		for name := range changedNames {
			if !hasText(auditedNames, name) {
				test.Errorf("%s is in the main database and has no entry in the audit log", name)
			}
		}
		// Then the hub has changed something between the two copies.
		hasOverlapped = len(auditedNames) > len(changedNames)
	}
	if !hasOverlapped {
		test.Error("the hub changed nothing during 50 backups, so the test shows nothing")
	}
}

func hasText(texts map[string]struct{}, text string) bool {
	_, isThere := texts[text]
	return isThere
}

// AC-3: copying needs no write lock, so it doesn't hold up the hub, nor the hub it: a
// backup succeeds while somebody else has the write lock of every database. What isn't
// committed isn't in it.
func TestBackupTakesNoWriteLock(test *testing.T) {
	hub := newTestHub(test)
	for _, pool := range []*sql.DB{hub.mainDatabase, hub.auditDatabase, hub.metricsDatabase} {
		transaction, beginError := pool.BeginTx(context.Background(), nil)
		if beginError != nil {
			test.Fatal(beginError)
		}
		test.Cleanup(func() {
			if rollbackError := transaction.Rollback(); rollbackError != nil {
				test.Error(rollbackError)
			}
		})
		if _, createError := transaction.ExecContext(context.Background(), "CREATE TABLE uncommitted (id INTEGER)"); createError != nil {
			test.Fatal(createError)
		}
	}
	folder, destination := test.TempDir(), test.TempDir()
	file, backupError := hub.makeBackup(context.Background(), folder, true)
	if backupError != nil {
		test.Fatal(backupError)
	}
	if _, readError := newTestUse(folder).read(context.Background(), file.Name, destination, hub.config.KeyVault); readError != nil {
		test.Fatal(readError)
	}
	for _, databaseEntry := range file.Manifest.Databases {
		restoredDatabase := openTestDatabase(test, filepath.Join(destination, databaseEntry.Name))
		if tables := queryTexts(test, restoredDatabase, "SELECT name FROM sqlite_schema"); hasText(tables, "uncommitted") || len(tables) == 0 {
			test.Errorf("the copy of %s has the tables %v, want those from before the open transaction", databaseEntry.Name, tables)
		}
	}
}

// AC-3: the metric history is in a backup unless it's left out. The manifest says what is
// in it, and the backup has its name from the hub's version and its time in UTC.
func TestBackupHasTheHistoryUnlessItIsLeftOut(test *testing.T) {
	hub := newTestHub(test)
	hub.config.Now = func() time.Time { return testTime.In(time.FixedZone("test", 3600)).Add(999 * time.Millisecond) }
	for _, testCase := range []struct {
		includesHistory bool
		wantNames       []string
	}{
		{true, []string{"elohim.db", "audit.db", "metrics.db"}},
		{false, []string{"elohim.db", "audit.db"}},
	} {
		folder, destination := test.TempDir(), test.TempDir()
		file, backupError := hub.makeBackup(context.Background(), folder, testCase.includesHistory)
		if backupError != nil {
			test.Fatal(backupError)
		}
		if names := fileNames(test, folder); file.Name != testName || !slices.Equal(names, []string{testName}) {
			test.Errorf("the backup is called %s, and its folder has %v, want %s", file.Name, names, testName)
		}
		details, inspectError := os.Stat(filepath.Join(folder, testName))
		if inspectError != nil {
			test.Fatal(inspectError)
		}
		if details.Mode().Perm() != 0o600 {
			test.Errorf("the backup has mode %04o, want 0600", details.Mode().Perm())
		}
		manifest, readError := newTestUse(folder).read(context.Background(), testName, destination, hub.config.KeyVault)
		if readError != nil {
			test.Fatal(readError)
		}
		if writtenNames := fileNames(test, destination); len(writtenNames) != len(testCase.wantNames) {
			test.Errorf("reading the backup wrote %v, want %v", writtenNames, testCase.wantNames)
		}
		if manifest.HubVersion != "v0.1.0" || !manifest.CreatedAt.Equal(testTime) || manifest.MasterKeyID != hub.config.KeyVault.MasterKeyID() {
			test.Errorf("the manifest is %+v", manifest)
		}
		names := make([]string, 0, len(manifest.Databases))
		for _, databaseEntry := range manifest.Databases {
			names = append(names, databaseEntry.Name)
			currentVersion, _, versionsError := database.SchemaVersions(context.Background(), openTestDatabase(test, filepath.Join(destination, databaseEntry.Name)), database.MainMigrations())
			if versionsError != nil {
				test.Fatal(versionsError)
			}
			if databaseEntry.SchemaVersion != currentVersion || currentVersion == 0 {
				test.Errorf("the manifest says that %s has the schema version %d, and it has %d", databaseEntry.Name, databaseEntry.SchemaVersion, currentVersion)
			}
		}
		if !slices.Equal(names, testCase.wantNames) {
			test.Errorf("the backup has %v, want %v", names, testCase.wantNames)
		}
	}
}

// AC-3: the time of a backup is from before the first copy. A later one would claim changes
// that aren't in it.
func TestBackupHasTheTimeFromBeforeTheCopies(test *testing.T) {
	hub, callCount := newTestHub(test), 0
	hub.config.Now = func() time.Time {
		callCount++
		checkNoCopies(test, hub)
		return testTime
	}
	if _, backupError := hub.makeBackup(context.Background(), test.TempDir(), true); backupError != nil {
		test.Fatal(backupError)
	}
	if callCount == 0 {
		test.Error("the backup never asked for the time, so the test shows nothing")
	}
}

// AC-5: a backup that is cancelled, at whatever point, leaves nothing in the folder of
// the backups and none of the copies.
func TestCancelledBackupLeavesNothing(test *testing.T) {
	hub := newTestHub(test)
	namesBefore := fileNames(test, hub.config.DataDirectory)
	for step := int64(1); ; step++ {
		folder := test.TempDir()
		_, backupError := hub.makeBackup(cancelledAt(test, step), folder, true)
		if names := fileNames(test, hub.config.DataDirectory); !slices.Equal(names, namesBefore) {
			test.Fatalf("cancelled at step %d: the data folder has %v, want %v", step, names, namesBefore)
		}
		names := fileNames(test, folder)
		if backupError == nil {
			if !slices.Equal(names, []string{testName}) {
				test.Errorf("the backup succeeded, but its folder has %v", names)
			}
			if step < 20 {
				test.Errorf("the backup could be cancelled at %d points only, so the test shows little", step-1)
			}
			return
		}
		if !errors.Is(backupError, context.Canceled) {
			test.Fatalf("cancelled at step %d: the error is %v, want context.Canceled", step, backupError)
		}
		if len(names) != 0 {
			test.Errorf("cancelled at step %d: the folder of the backups has %v, want nothing", step, names)
		}
	}
}

// AC-5: a backup that fails leaves nothing of its own, and what was there is untouched. The
// error names no path in the folder of the backups.
func TestFailedBackupLeavesNothing(test *testing.T) {
	existing := []byte("somebody's file")
	for _, testCase := range []struct {
		name string
		// prepare makes the backup fail. It gets the folder of the backups, and returns
		// the one to use.
		prepare func(test *testing.T, hub testHub, folder string) string
		// wantError is one that the backup's wraps, or nil if it's SQLite's.
		wantError error
		wantNames []string
	}{
		{
			"the last database is damaged",
			func(test *testing.T, hub testHub, folder string) string {
				damageDatabase(test, hub.metricsDatabase, filepath.Join(hub.config.DataDirectory, metricsDatabaseName))
				return folder
			}, nil, []string{},
		},
		{
			"a backup of the same name",
			func(test *testing.T, _ testHub, folder string) string {
				writeTestFile(test, filepath.Join(folder, testName), existing)
				return folder
			}, fs.ErrExist, []string{testName},
		},
		{
			"another hub is writing one of the same name",
			func(test *testing.T, _ testHub, folder string) string {
				writeTestFile(test, filepath.Join(folder, testName+partialSuffix), existing)
				return folder
			}, fs.ErrExist, []string{testName + partialSuffix},
		},
		{
			"no folder for the backups",
			func(_ *testing.T, _ testHub, folder string) string { return filepath.Join(folder, "missing") }, fs.ErrNotExist, []string{},
		},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			hub, folder := newTestHub(test), test.TempDir()
			usedFolder := testCase.prepare(test, hub, folder)
			_, backupError := hub.makeBackup(context.Background(), usedFolder, true)
			if backupError == nil || !errors.Is(backupError, testCase.wantError) && testCase.wantError != nil {
				test.Errorf("the backup's error is %v, want %v", backupError, testCase.wantError)
			}
			if testCase.wantError != nil {
				checkNoPath(test, backupError)
			}
			names := fileNames(test, folder)
			if !slices.Equal(names, testCase.wantNames) {
				test.Errorf("the folder of the backups has %v, want %v", names, testCase.wantNames)
			}
			for _, name := range names {
				if !bytes.Equal(readTestFile(test, filepath.Join(folder, name)), existing) {
					test.Errorf("%s was changed", name)
				}
			}
			checkNoCopies(test, hub)
		})
	}
}

// damageDatabase overwrites a part of the database at path, which nobody may use at the
// time.
func damageDatabase(test *testing.T, pool *sql.DB, path string) {
	test.Helper()
	if _, checkpointError := pool.ExecContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)"); checkpointError != nil {
		test.Fatal(checkpointError)
	}
	content := readTestFile(test, path)
	// The first page has the header and the schema, which are needed to begin at all.
	copy(content[4096:], bytes.Repeat([]byte{0xff}, len(content)-4096))
	writeTestFile(test, path, content)
}

func checkNoCopies(test *testing.T, hub testHub) {
	test.Helper()
	copyPaths, listError := filepath.Glob(filepath.Join(hub.config.DataDirectory, "*.copies"))
	if listError != nil || len(copyPaths) != 0 {
		test.Errorf("the data folder still has %v (%v)", copyPaths, listError)
	}
}

// AC-5: a backup that fails in the middle of its file leaves neither the file nor the
// copies, and until it's complete its file isn't taken for a backup. The error doesn't
// blame the writing when it was a copy that couldn't be read.
func TestBackupThatFailsWhileWritingLeavesNothing(test *testing.T) {
	hub, folder := newTestHub(test), test.TempDir()
	copies, copyError := makeCopies(context.Background(), hub.config, true)
	if copyError != nil {
		test.Fatal(copyError)
	}
	// The last one is shorter than the manifest says.
	if truncateError := os.Truncate(filepath.Join(copies.folder, metricsDatabaseName), 100); truncateError != nil {
		test.Fatal(truncateError)
	}
	var namesMeanwhile []string
	watchingContext := &steppingContext{Context: context.Background(), atStep: func(int64) { namesMeanwhile = append(namesMeanwhile, fileNames(test, folder)...) }}
	_, writeError := copies.write(watchingContext, newTestUse(folder))
	if text := fmt.Sprint(writeError); !errors.Is(writeError, io.ErrUnexpectedEOF) || !strings.Contains(text, "adding metrics.db: reading") || strings.Contains(text, "writing") {
		test.Errorf("the error is %v, want one that says that a copy couldn't be read", writeError)
	}
	if len(namesMeanwhile) == 0 {
		test.Error("nothing was written before the failure, so the test shows little")
	}
	for _, name := range namesMeanwhile {
		if fileNamePattern.MatchString(name) {
			test.Errorf("the incomplete backup is called %s", name)
		}
	}
	if names := fileNames(test, folder); len(names) != 0 {
		test.Errorf("the folder of the backups has %v, want nothing", names)
	}
	checkNoCopies(test, hub)
}

// AC-5: a copy that is gone fails the backup, with an error that says so without its path.
func TestBackupWithoutACopyFails(test *testing.T) {
	hub, folder := newTestHub(test), test.TempDir()
	copies, copyError := makeCopies(context.Background(), hub.config, true)
	if copyError != nil {
		test.Fatal(copyError)
	}
	if removeError := os.Remove(filepath.Join(copies.folder, auditDatabaseName)); removeError != nil {
		test.Fatal(removeError)
	}
	_, writeError := copies.write(context.Background(), newTestUse(folder))
	if !errors.Is(writeError, fs.ErrNotExist) || !strings.Contains(fmt.Sprint(writeError), "adding audit.db: opening the copy") {
		test.Errorf("the error is %v, want one that says that a copy is missing", writeError)
	}
	checkNoPath(test, writeError)
	if names := fileNames(test, folder); len(names) != 0 {
		test.Errorf("the folder of the backups has %v, want nothing", names)
	}
	checkNoCopies(test, hub)
}

// AC-5: a backup that is cancelled while its last database is written doesn't get its name,
// although nothing is left to copy.
func TestBackupCancelledAtTheEndLeavesNothing(test *testing.T) {
	hub, folder := newTestHub(test), test.TempDir()
	copies, copyError := makeCopies(context.Background(), hub.config, true)
	if copyError != nil {
		test.Fatal(copyError)
	}
	history := copies.manifest.Databases[2]
	if history.Size > copyChunkSize {
		test.Fatalf("an empty history has %d bytes, too many to be written at once", history.Size)
	}
	sizeBeforeHistory := copies.manifest.archiveSize(int64(len(copies.manifestDocument))) - entrySize(history.Size) - entrySize(vault.BackupSealSize) - archiveEndSize
	cancellableContext, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancellingContext := &steppingContext{Context: cancellableContext, atStep: func(int64) {
		details, inspectError := os.Stat(filepath.Join(folder, testName+partialSuffix))
		if errors.Is(inspectError, fs.ErrNotExist) {
			return // the backup hasn't created it yet
		}
		if inspectError != nil {
			test.Error(inspectError)
		} else if details.Size() > sizeBeforeHistory {
			cancel()
		}
	}}
	_, writeError := copies.write(cancellingContext, newTestUse(folder))
	if names := fileNames(test, folder); !errors.Is(writeError, context.Canceled) || len(names) != 0 {
		test.Errorf("the error is %v, and the folder of the backups has %v, want context.Canceled and nothing", writeError, names)
	}
	checkNoCopies(test, hub)
}

// A version that can't be a part of a name fails the backup, rather than making one that
// can't be read. The error isn't the one of a damaged backup: nobody has changed any.
func TestBackupOfAnImpossibleVersionFails(test *testing.T) {
	hub, folder := newTestHub(test), test.TempDir()
	hub.config.HubVersion = "v0.1.0 beta"
	_, backupError := hub.makeBackup(context.Background(), folder, false)
	if !strings.Contains(fmt.Sprint(backupError), "no valid format or version") || errors.Is(backupError, ErrDamaged) {
		test.Errorf("the error of a backup of version \"v0.1.0 beta\" is %v, want one that names the version and not a damaged backup", backupError)
	}
	checkNoCopies(test, hub)
}
