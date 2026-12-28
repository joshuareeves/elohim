package restore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

// Tests for spec m2/upgrade; AC numbers refer to it. swap_test.go has those that interrupt going back
// at every step.

// betaSnapshotName is the UpdateSnapshot.Name of the newest usable one in updatedHub.
const betaSnapshotName = "before-update-20261201T091500Z-v0.1.0-beta.1"

// updatedHub returns a hub that was updated to v0.3.0, with a snapshot from before each of two updates.
func updatedHub(test *testing.T, hubKey testKey) tree {
	test.Helper()
	const snapshotFolder = dataFolder + "snapshots/"
	hubKeyID := hubKey.vault.MasterKeyID()
	return joined(untouchedFiles, tree{
		dataFolder + "elohim.db":                         testDatabase(test, "after the updates", hubKeyID, 99_002, "v0.3.0", 99_002),
		dataFolder + "audit.db":                          testDatabase(test, "the audit log", "", 1, "", 0),
		dataFolder + "metrics.db":                        testDatabase(test, "the history", "", 1, "", 0),
		snapshotFolder:                                   "",
		snapshotFolder + "elohim-20261101T000000Z-v3.db": testDatabase(test, "the oldest", hubKeyID, 3, "v0.1.0", 3),
		snapshotFolder + "elohim-20261201T091500Z-v5.db": testDatabase(test, "before the last update", hubKeyID, 5, "v0.1.0-beta.1", 5),
		keyFolder: "", keyFolder + "master.key": hubKey.line,
	})
}

// goBack restores the snapshot called name, and returns what was logged.
func goBack(test *testing.T, data *HubData, name string, typedKey *vault.Vault) (logged string, restoreError error) {
	test.Helper()
	var logs bytes.Buffer
	content, restoreError := data.RestoreUpdateSnapshot(test.Context(), name, typedKey, slog.New(slog.NewTextHandler(&logs, nil)))
	if restoreError == nil && content.BackupName != name {
		test.Errorf("restored %+v, want %s", content, name)
	}
	return logs.String(), restoreError
}

// AC-3: a snapshot has a name with its time and the version until then, and the master key that it
// needs. Those from the middle of an update and those of a newer schema are left out, and one that
// can't be used has the reason. Nothing of what a file says is repeated unless it has the form of a
// version. Looking changes nothing.
func TestFindUpdateSnapshots(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	hubKeyID := hubKey.vault.MasterKeyID()
	newestSchema, versionError := database.NewestVersion(database.MainMigrations())
	if versionError != nil {
		test.Fatal(versionError)
	}
	const folder = dataFolder + "snapshots/"
	newestSnapshot := testDatabase(test, "newest", hubKeyID, newestSchema, "v0.2.0", newestSchema)
	files := joined(updatedHub(test, hubKey), tree{
		folder + "elohim-20261202T000000Z-v5.db":  testDatabase(test, "the middle of an update", hubKeyID, 6, "v0.1.0-beta.1", 5),
		folder + "elohim-20261203T000000Z-v5.db":  testDatabase(test, "an older hub's", hubKeyID, 5, "", 0),
		folder + "elohim-20261204T000000Z-v5.db":  testDatabase(test, "a wrong version", hubKeyID, 5, "../SECRET", 5),
		folder + "elohim-20261205T000000Z-v5.db":  testDatabase(test, "a wrong key", "SECRET/", 5, "v0.1.0", 5),
		folder + "elohim-20261206T000000Z-v5.db":  "damaged",
		folder + "elohim-20261207T000000Z-v23.db": newestSnapshot,
		folder + "elohim-20261208T000000Z-v99.db": testDatabase(test, "newer", hubKeyID, newestSchema+1, "v0.3.0", newestSchema+1),
	})
	root := files.write(test)

	updateSnapshots, findError := FindUpdateSnapshots(test.Context(), filepath.Join(root, dataFolder))

	if findError != nil {
		test.Fatal(findError)
	}
	wantNames := []string{"before-update-20261207T000000Z-v0.2.0", betaSnapshotName, "before-update-20261101T000000Z-v0.1.0"}
	names := make([]string, 0, len(updateSnapshots.Usable))
	for _, snapshot := range updateSnapshots.Usable {
		names = append(names, snapshot.Name)
		if !IsUpdateSnapshotName(snapshot.Name) || snapshot.MasterKeyID != hubKeyID {
			test.Errorf("%+v has no valid name, or not the key %s", snapshot, hubKeyID)
		}
	}
	if !slices.Equal(names, wantNames) {
		test.Fatalf("found %v, want %v", names, wantNames)
	}
	if newestFound := updateSnapshots.Usable[0]; newestFound.HubVersion != "v0.2.0" || newestFound.Size != int64(len(newestSnapshot)) || !newestFound.TakenAt.Equal(time.Date(2026, time.December, 7, 0, 0, 0, 0, time.UTC)) {
		test.Errorf("the newest is %+v", newestFound)
	}
	unreadableLines := make([]string, 0, len(updateSnapshots.Unreadable))
	for _, snapshot := range updateSnapshots.Unreadable {
		unreadableLines = append(unreadableLines, fmt.Sprintf("%s: %v", snapshot.FileName, snapshot.ReadError))
	}
	wantUnreadableLines := []string{
		"elohim-20261205T000000Z-v5.db: it doesn't say which master key it needs",
		"elohim-20261204T000000Z-v5.db: it has no valid version of a hub",
		"elohim-20261206T000000Z-v5.db: file is not a database (26)",
	}
	if !slices.Equal(unreadableLines, wantUnreadableLines) {
		test.Errorf("can't read %q, want %q", unreadableLines, wantUnreadableLines)
	}
	if wrong := differences(readTree(test, root), files); wrong != "" {
		test.Errorf("looking has changed something:\n%s", wrong)
	}
}

// AC-3: the command can list the snapshots while a hub that starts deletes some of them. One that is
// gone in the middle of that is neither damaged nor an error.
func TestFindUpdateSnapshotsWhileTheyAreDeleted(test *testing.T) {
	dataDirectory := test.TempDir()
	folder := filepath.Join(dataDirectory, snapshotsName)
	if createError := os.Mkdir(folder, 0o700); createError != nil {
		test.Fatal(createError)
	}
	const snapshotCount = 60
	content := []byte(testDatabase(test, "a snapshot", newTestKey(test, "KEY-OF-HUB").vault.MasterKeyID(), 5, "v0.1.0", 5))
	paths := make([]string, 0, snapshotCount)
	for minute := range snapshotCount {
		path := filepath.Join(folder, fmt.Sprintf("elohim-20261201T00%02d00Z-v5.db", minute))
		if writeError := os.WriteFile(path, content, 0o600); writeError != nil {
			test.Fatal(writeError)
		}
		paths = append(paths, path)
	}
	deletionErrors := make(chan error, 1)
	go func() {
		removeErrors := make([]error, 0, len(paths))
		for _, path := range paths { // the list begins with the last of them
			removeErrors = append(removeErrors, os.Remove(path))
		}
		deletionErrors <- errors.Join(removeErrors...)
	}()

	for remainingCount := snapshotCount; remainingCount > 0; {
		updateSnapshots, findError := FindUpdateSnapshots(test.Context(), dataDirectory)
		if findError != nil || len(updateSnapshots.Unreadable) != 0 {
			test.Fatalf("while snapshots are deleted, the list has the unreadable ones %+v, and the error is %v", updateSnapshots.Unreadable, findError)
		}
		remainingCount = len(updateSnapshots.Usable)
	}
	if deleteError := <-deletionErrors; deleteError != nil {
		test.Error(deleteError)
	}
}

// checkCountingContext is a context that is cancelled while something asks it for the checksLeft-th time
// whether it is.
type checkCountingContext struct {
	context.Context
	cancel     context.CancelFunc
	checksLeft atomic.Int64
}

// Err implements context.Context.
func (countingContext *checkCountingContext) Err() error {
	if countingContext.checksLeft.Add(-1) == 0 {
		countingContext.cancel()
	}
	return countingContext.Context.Err()
}

// AC-3: however far looking for snapshots gets, its error says what the hub was doing, and comes with
// empty slices, which are never nil.
func TestFindUpdateSnapshotsFails(test *testing.T) {
	checkEmpty := func(occasion string, updateSnapshots UpdateSnapshots) {
		test.Helper()
		if updateSnapshots.Usable == nil || len(updateSnapshots.Usable) != 0 || updateSnapshots.Unreadable == nil || len(updateSnapshots.Unreadable) != 0 {
			test.Errorf("%s: there are %#v, want two empty slices", occasion, updateSnapshots)
		}
	}
	emptyDirectory := test.TempDir()
	updateSnapshots, findError := FindUpdateSnapshots(test.Context(), emptyDirectory)
	if findError != nil {
		test.Error(findError)
	}
	checkEmpty("no folder", updateSnapshots)
	if writeError := os.WriteFile(filepath.Join(emptyDirectory, snapshotsName), nil, 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	updateSnapshots, findError = FindUpdateSnapshots(test.Context(), emptyDirectory)
	if findError == nil {
		test.Error("a file in the place of the folder gives no error")
	}
	checkEmpty("a file in the place of the folder", updateSnapshots)

	root := joined(updatedHub(test, newTestKey(test, "KEY-OF-HUB")), tree{dataFolder + "snapshots/elohim-20261206T000000Z-v5.db": "damaged"}).write(test)
	hasEnded := false
	for checkCount := int64(1); !hasEnded; checkCount++ {
		cancellableContext, cancel := context.WithCancel(test.Context())
		countingContext := &checkCountingContext{Context: cancellableContext, cancel: cancel}
		countingContext.checksLeft.Store(checkCount)
		updateSnapshots, findError = FindUpdateSnapshots(countingContext, filepath.Join(root, dataFolder))
		hasEnded = countingContext.checksLeft.Load() > 0
		cancel()
		if hasEnded {
			if findError != nil || len(updateSnapshots.Usable) != 2 || len(updateSnapshots.Unreadable) != 1 {
				test.Errorf("without an interruption there are %+v (%v), want 2 and an unreadable one", updateSnapshots, findError)
			}
			continue
		}
		if !errors.Is(findError, context.Canceled) || !strings.Contains(findError.Error(), "of the main database: ") {
			test.Errorf("cancelled at check %d, the error is %v, want what the hub was doing", checkCount, findError)
		}
		checkEmpty(fmt.Sprintf("cancelled at check %d", checkCount), updateSnapshots)
	}
}

func TestIsUpdateSnapshotName(test *testing.T) {
	for name, want := range map[string]bool{
		betaSnapshotName:                            true,
		"before-update-20261201T091500Z-dev":        true,
		"before-update-20261201T091500Z-":           false,
		"before-update-20261201T091500Z":            false,
		"before-update-20261301T091500Z-v0.1.0":     false,
		"before-update-20261201T091500Z-../x":       false,
		"before-update-20261201T091500Z-v1\n":       false,
		"x/before-update-20261201T091500Z-v1":       false,
		"elohim-backup-20261201T091500Z-v0.1.0.tar": false,
		ReplacedDataName:                            false,
		"":                                          false,
	} {
		if isName := IsUpdateSnapshotName(name); isName != want {
			test.Errorf("%q is a name: %t, want %t", name, isName, want)
		}
	}
}

// AC-4: a hub that was killed has the newest entries of its audit log only in the WAL. They are taken
// along, and the data moved aside is as it was, WAL and all. The copies are for the hub's user only.
func TestGoingBackTakesWhatAKilledHubHasWritten(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	root := updatedHub(test, hubKey).write(test)
	dataDirectory := filepath.Join(root, dataFolder)
	runningFolder := test.TempDir()
	runningDatabase, openError := database.Open(test.Context(), filepath.Join(runningFolder, "audit.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	_, writeError := runningDatabase.ExecContext(test.Context(), "CREATE TABLE words (word TEXT); INSERT INTO words VALUES ('the last entry')")
	removeError := os.Remove(filepath.Join(dataDirectory, "audit.db"))
	// While it's open, its files are as they are after its hub was killed.
	copyError := os.CopyFS(dataDirectory, os.DirFS(runningFolder))
	if prepareError := errors.Join(writeError, removeError, copyError, runningDatabase.Close()); prepareError != nil {
		test.Fatal(prepareError)
	}
	walContent := readTree(test, root)[dataFolder+"audit.db-wal"]
	data := openTestData(test, root, false)
	defer closeTestData(test, data)

	if logged, restoreError := goBack(test, data, betaSnapshotName, nil); restoreError != nil || logged != "" {
		test.Fatalf("going back gives %v and logs %s", restoreError, logged)
	}

	left := readTree(test, root).readable()
	if left[dataFolder+"audit.db"] != "a database with the last entry" || len(walContent) == 0 || left[folderInData(ReplacedDataName)+"audit.db-wal"] != walContent {
		test.Errorf("the audit log is %q, and the replaced one has a WAL with %d bytes, want one with %d",
			left[dataFolder+"audit.db"], len(left[folderInData(ReplacedDataName)+"audit.db-wal"]), len(walContent))
	}
	for name, want := range map[string]os.FileMode{
		"elohim.db": 0o600, "audit.db": 0o600, "metrics.db": 0o600, "snapshots": 0o700 | os.ModeDir, "snapshots/elohim-20261101T000000Z-v3.db": 0o600,
	} {
		if details, inspectError := os.Stat(filepath.Join(dataDirectory, name)); inspectError != nil || details.Mode() != want {
			test.Errorf("%s has the mode %v (%v), want %v", name, details.Mode(), inspectError, want)
		}
	}
}

// AC-4, decision "Going back twice works": first to the newer snapshot, then to the older one, and then
// back to the data from after both updates, whose snapshots are complete.
func TestGoingBackTwiceAndForthAgain(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	initial := updatedHub(test, hubKey)
	root := initial.write(test)
	data := openTestData(test, root, false)
	defer closeTestData(test, data)
	checkMainDatabase := func(occasion, want string) {
		test.Helper()
		if word := readTree(test, root).readable()[dataFolder+"elohim.db"]; word != "a database with "+want {
			test.Errorf("%s: the main database is %s, want that with %s", occasion, word, want)
		}
	}

	if _, restoreError := goBack(test, data, betaSnapshotName, nil); restoreError != nil {
		test.Fatal(restoreError)
	}
	checkMainDatabase("back once", "before the last update")
	// The one that was restored can't be restored again: it's what the hub has.
	if _, restoreError := goBack(test, data, betaSnapshotName, nil); !errors.Is(restoreError, ErrUnknownUpdateSnapshot) {
		test.Errorf("the same snapshot again gives %v, want ErrUnknownUpdateSnapshot", restoreError)
	}
	// No start has worked in between, so the first data stays the replaced one.
	if _, restoreError := goBack(test, data, "before-update-20261101T000000Z-v0.1.0", nil); restoreError != nil {
		test.Fatal(restoreError)
	}
	checkMainDatabase("back twice", "the oldest")
	source, sourceError := data.ReplacedSource(test.Context(), nil)
	if sourceError != nil {
		test.Fatal(sourceError)
	}
	if source.content.HubVersion != "v0.3.0" {
		test.Errorf("the replaced data is from %s, want v0.3.0, which its main database has", source.content.HubVersion)
	}
	if swapError := data.Swap(test.Context(), source, Order{}); swapError != nil {
		test.Fatal(swapError)
	}
	if confirmError := data.Confirm(); confirmError != nil {
		test.Fatal(confirmError)
	}
	left := readTree(test, root)
	for path := range left {
		if strings.HasPrefix(path, folderInData(ReplacedDataName)) {
			delete(left, path)
		}
	}
	if wrong := differences(left, initial); wrong != "" {
		test.Errorf("the data from after the updates isn't as it was:\n%s", wrong)
	}
}

// AC-4: which snapshots are older than the restored one doesn't depend on the clock, which was ahead
// before the first of two updates here: the older one is kept, and the newer one isn't.
func TestGoingBackWithAClockThatWasSetBack(test *testing.T) {
	const oldestPath, newestPath = dataFolder + "snapshots/elohim-29990101T000000Z-v3.db", dataFolder + "snapshots/elohim-20261201T091500Z-v5.db"
	files := updatedHub(test, newTestKey(test, "KEY-OF-HUB"))
	files[oldestPath] = files[dataFolder+"snapshots/elohim-20261101T000000Z-v3.db"]
	delete(files, dataFolder+"snapshots/elohim-20261101T000000Z-v3.db")
	for name, wantOldest := range map[string]bool{betaSnapshotName: true, "before-update-29990101T000000Z-v0.1.0": false} {
		root := files.write(test)
		data := openTestData(test, root, false)
		if _, restoreError := goBack(test, data, name, nil); restoreError != nil {
			test.Errorf("%s: %v", name, restoreError)
		}
		closeTestData(test, data)
		left := readTree(test, root)
		_, hasOldest := left[oldestPath]
		_, hasNewest := left[newestPath]
		if hasOldest != wantOldest || hasNewest {
			test.Errorf("after going back to %s the hub has the older snapshot: %t, want %t, and the newer one: %t", name, hasOldest, wantOldest, hasNewest)
		}
	}
}

// AC-4: a restore that waits for the hub's start is the one of this name only while the main database is
// as it left it.
func TestRestoredUpdateSnapshot(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	hubKeyID := hubKey.vault.MasterKeyID()
	root := updatedHub(test, hubKey).write(test)
	data := openTestData(test, root, false)
	defer closeTestData(test, data)
	checkRestored := func(occasion, name string, want bool) {
		test.Helper()
		content, isRestored, planError := data.RestoredUpdateSnapshot(test.Context(), name)
		if planError != nil || isRestored != want || isRestored && content.HubVersion != "v0.1.0-beta.1" || !isRestored && content != (Content{}) {
			test.Errorf("%s: restored %+v: %t (%v), want %t", occasion, content, isRestored, planError, want)
		}
	}
	checkRestored("before going back", betaSnapshotName, false)
	if _, restoreError := goBack(test, data, betaSnapshotName, nil); restoreError != nil {
		test.Fatal(restoreError)
	}
	checkRestored("after it", betaSnapshotName, true)
	checkRestored("another name", "before-update-20261101T000000Z-v0.1.0", false)

	databasePath := filepath.Join(root, dataFolder, "elohim.db")
	for _, testCase := range []struct {
		name, content string
		want          bool
	}{
		// testDatabase has the version v0.9.9 as the last that began to change it, as in updatedHub.
		{"the same version has worked with it", testDatabase(test, "completed", hubKeyID, 5, "v0.1.0-beta.1", 5), true},
		{"half updated", testDatabase(test, "half updated", hubKeyID, 6, "v0.1.0-beta.1", 5), false},
		{"another version has worked with it", testDatabase(test, "another version", hubKeyID, 5, "v0.1.0", 5), false},
		{"damaged", "damaged", false},
	} {
		if writeError := os.WriteFile(databasePath, []byte(testCase.content), 0o600); writeError != nil {
			test.Fatal(writeError)
		}
		checkRestored(testCase.name, betaSnapshotName, testCase.want)
	}
	if removeError := os.Remove(databasePath); removeError != nil {
		test.Fatal(removeError)
	}
	checkRestored("missing", betaSnapshotName, false)
}

// cutDatabase returns the content of a database whose record can be read, but not all of its tables.
func cutDatabase(test *testing.T, keyID string, schemaVersion int64, startedVersion string) string {
	test.Helper()
	const pageSize = 512
	content := []byte(testDatabase(test, "lost", keyID, schemaVersion, startedVersion, schemaVersion))
	copy(content[pageSize:], bytes.Repeat([]byte{0xff}, pageSize)) // the first table is the one with the word
	return string(content)
}

// AC-4, decision "What is copied": a damaged audit log and a damaged snapshot end the command with
// nothing changed. A damaged history, a damaged older snapshot, and whatever is missing, are left out
// with a warning.
func TestGoingBackWithDamagedOrMissingData(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	hubKeyID := hubKey.vault.MasterKeyID()
	const (
		chosenPath, olderPath  = dataFolder + "snapshots/elohim-20261201T091500Z-v5.db", dataFolder + "snapshots/elohim-20261101T000000Z-v3.db"
		auditPath, metricsPath = dataFolder + "audit.db", dataFolder + "metrics.db"
		// missing is for a file that isn't there.
		missing = ""
	)
	for _, testCase := range []struct {
		name, path, content string
		// wantError is a part of the error, or empty if the restore works.
		wantError, wantWarning string
		// wantMissing is what the restored data doesn't have.
		wantMissing string
	}{
		{"an audit log that is no database", auditPath, "damaged", "the hub's audit log is damaged, and would be lost: restore a backup instead", "", ""},
		{"a partly damaged audit log", auditPath, cutDatabase(test, "", 1, ""), "the hub's audit log is damaged, and would be lost: restore a backup instead", "", ""},
		{"no audit log", auditPath, missing, "", "the hub has no audit log that could be kept; its next start begins a new one", auditPath},
		{"a damaged history", metricsPath, cutDatabase(test, "", 1, ""), "", "the metric history is damaged and is left out; the hub's next start begins a new one", metricsPath},
		{"no history", metricsPath, missing, "", "the hub has no metric history that could be kept; its next start begins a new one", metricsPath},
		{"a damaged snapshot", chosenPath, cutDatabase(test, hubKeyID, 5, "v0.1.0-beta.1"), "copying the snapshot: database disk image is malformed", "", ""},
		{"a damaged older snapshot", olderPath, cutDatabase(test, hubKeyID, 3, "v0.1.0"), "", "an older snapshot is damaged and is left out", olderPath},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			files := joined(updatedHub(test, hubKey), tree{testCase.path: testCase.content})
			if testCase.content == missing {
				delete(files, testCase.path)
			}
			root := files.write(test)
			data := openTestData(test, root, false)
			defer closeTestData(test, data)

			logged, restoreError := goBack(test, data, betaSnapshotName, nil)

			left := readTree(test, root)
			if testCase.wantError != "" {
				if restoreError == nil || !strings.Contains(restoreError.Error(), testCase.wantError) || strings.Contains(restoreError.Error(), root) {
					test.Errorf("the error is %v, want %q in it, and no path", restoreError, testCase.wantError)
				}
				if wrong := differences(left, files); wrong != "" {
					test.Errorf("something has changed:\n%s", wrong)
				}
				return
			}
			if restoreError != nil || strings.Count(logged, "level=WARN") != 1 || !strings.Contains(logged, testCase.wantWarning) {
				test.Errorf("going back gives %v and logs\n%s\nwant one warning: %s", restoreError, logged, testCase.wantWarning)
			}
			for _, path := range []string{dataFolder + "elohim.db", auditPath, metricsPath, olderPath} {
				if _, isThere := left[path]; isThere == (path == testCase.wantMissing) {
					test.Errorf("%s is there: %t", path, isThere)
				}
			}
			replacedPath := strings.Replace(testCase.path, dataFolder, folderInData(ReplacedDataName), 1)
			if left[replacedPath] != testCase.content {
				test.Errorf("%s isn't in the replaced data as it was", testCase.path)
			}
		})
	}
}

// AC-4: without the space for the copies, going back fails like a backup does, and leaves nothing: if
// that shows beforehand, and if SQLite or a file operation runs out of it while the history is copied,
// which isn't left out then: it isn't damaged.
func TestGoingBackWithoutTheSpace(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	files := joined(updatedHub(test, hubKey), replacedSet(test, folderInData(ReplacedDataName), "older", hubKey))
	checkRefusal := func(test *testing.T, root string, restoreError error, wantText string) {
		test.Helper()
		spaceError, isWithoutSpace := errors.AsType[*NoSpaceError](restoreError)
		if !isWithoutSpace || spaceError.ReplacedSize == 0 || !strings.Contains(restoreError.Error(), wantText) {
			test.Errorf("the error is %v, want a NoSpaceError with %q that has the size of the replaced data", restoreError, wantText)
		}
		left := readTree(test, root)
		left[dataFolder+"metrics.db"] = files[dataFolder+"metrics.db"]
		if wrong := differences(left, files); wrong != "" {
			test.Errorf("something has changed:\n%s", wrong)
		}
	}
	test.Run("beforehand", func(test *testing.T) {
		root := files.write(test)
		if growError := os.Truncate(filepath.Join(root, dataFolder, "metrics.db"), 1<<43); growError != nil { // a hole
			test.Fatal(growError)
		}
		data := openTestData(test, root, false)
		defer closeTestData(test, data)
		data.files.carryOut = func(operation fileOperation, change func() error) error {
			if operation.kind == copyDatabaseOperation {
				return errors.New("copied without the space") // and not for real, since that would take hours
			}
			return change()
		}
		_, restoreError := goBack(test, data, betaSnapshotName, nil)
		if shrinkError := os.Truncate(filepath.Join(root, dataFolder, "metrics.db"), 0); shrinkError != nil {
			test.Fatal(shrinkError)
		}
		checkRefusal(test, root, restoreError, "are needed")
	})
	for name, failure := range map[string]error{"in SQLite": fullDatabaseError(test), "in a file operation": syscall.ENOSPC} {
		test.Run(name, func(test *testing.T) {
			root := files.write(test)
			data := openTestData(test, root, false)
			defer closeTestData(test, data)
			copyCount := 0
			data.files.carryOut = func(operation fileOperation, change func() error) error {
				if operation.kind == copyDatabaseOperation {
					if copyCount++; copyCount == 3 {
						return failure
					}
				}
				return change()
			}
			_, restoreError := goBack(test, data, betaSnapshotName, nil)
			checkRefusal(test, root, restoreError, failure.Error())
		})
	}
}

// fullDatabaseError returns the error of SQLite for a disk without space.
func fullDatabaseError(test *testing.T) error {
	test.Helper()
	pool, openError := database.Open(test.Context(), filepath.Join(test.TempDir(), "full.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	_, fullError := pool.ExecContext(test.Context(), "PRAGMA max_page_count = 1; CREATE TABLE words (word TEXT)")
	if closeError := pool.Close(); closeError != nil || !database.IsFull(fullError) {
		test.Fatalf("a full database gives %v (closing: %v)", fullError, closeError)
	}
	return fullError
}

// Decision "Another master key": the snapshot says which one it needs. If the hub doesn't have that,
// nothing happens without it, and it becomes the hub's once the user has typed it. If the hub has kept
// the file with it, but can't use that, the error says so, and doesn't speak of the replaced data.
func TestGoingBackWithAnotherKey(test *testing.T) {
	hubKey, neededKey := newTestKey(test, "KEY-OF-HUB"), newTestKey(test, "KEY-FROM-BEFORE")
	files := updatedHub(test, neededKey)
	files[keyFolder+"master.key"] = hubKey.line
	root := files.write(test)
	data := openTestData(test, root, false)
	defer closeTestData(test, data)
	for name, typedKey := range map[string]*vault.Vault{"no key": nil, "the wrong key": hubKey.vault} {
		_, restoreError := goBack(test, data, betaSnapshotName, typedKey)
		if neededError, isKeyNeeded := errors.AsType[*KeyNeededError](restoreError); !isKeyNeeded || neededError.MasterKeyID != neededKey.vault.MasterKeyID() {
			test.Errorf("%s: the error is %v, want a KeyNeededError with the ID", name, restoreError)
		}
		if wrong := differences(readTree(test, root), files); wrong != "" {
			test.Errorf("%s: something has changed:\n%s", name, wrong)
		}
	}
	keptPath := filepath.Join(root, replacedKeyPath(neededKey))
	if writeError := os.WriteFile(keptPath, []byte("damaged"), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	_, unusableKeyError := goBack(test, data, betaSnapshotName, nil)
	if wantText := "the file " + filepath.Base(keptPath) + " with the master key that the data needs can't be used: "; unusableKeyError == nil || !strings.HasPrefix(unusableKeyError.Error(), wantText) {
		test.Errorf("with a damaged file of the key, the error is %v, want %q", unusableKeyError, wantText)
	}
	if removeError := os.Remove(keptPath); removeError != nil {
		test.Fatal(removeError)
	}

	if _, restoreError := goBack(test, data, betaSnapshotName, neededKey.vault); restoreError != nil {
		test.Fatal(restoreError)
	}

	left := readTree(test, root)
	if left[keyFolder+"master.key"] != neededKey.line || left[replacedKeyPath(hubKey)] != hubKey.line {
		test.Error("the hub doesn't have the key that the snapshot needs, or its old one isn't kept")
	}
}

// AC-4, decision "Replaced data from a newer version": the page may not restore data that this version
// can't use, and gets the version that the data is from. The command can restore it.
func TestReplacedDataOfANewerVersion(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	newestSchema, versionError := database.NewestVersion(database.MainMigrations())
	if versionError != nil {
		test.Fatal(versionError)
	}
	for _, testCase := range []struct {
		name        string
		mainContent string
		wantVersion string
		isNewer     bool
	}{
		{"newer", testDatabase(test, "newer", hubKey.vault.MasterKeyID(), newestSchema+1, "v0.3.0", newestSchema+1), "v0.3.0", true},
		// testDatabase has v0.9.9 for the version that last began to change it.
		{"from the middle of an update", testDatabase(test, "half", hubKey.vault.MasterKeyID(), newestSchema+1, "v0.1.0", newestSchema), "v0.9.9", true},
		{"newer, of a version that isn't one", testDatabase(test, "wrong", hubKey.vault.MasterKeyID(), newestSchema+1, "SECRET\n", newestSchema+1), "v0.2.0", true},
		{"of the same schema", testDatabase(test, "same", hubKey.vault.MasterKeyID(), newestSchema, "v0.1.9", newestSchema), "v0.1.9", false},
		{"damaged", "damaged", "v0.2.0", false},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			root := joined(updatedHub(test, hubKey), tree{dataFolder + "elohim.db": testCase.mainContent}).write(test)
			data := openTestData(test, root, false)
			defer closeTestData(test, data)
			if _, restoreError := goBack(test, data, betaSnapshotName, nil); restoreError != nil {
				test.Fatal(restoreError)
			}

			replacedData, findError := FindReplacedData(filepath.Join(root, dataFolder))
			if findError != nil || replacedData.HubVersion != testCase.wantVersion {
				test.Errorf("the replaced data is from %q (%v), want %s", replacedData.HubVersion, findError, testCase.wantVersion)
			}
			restorableError := data.CheckReplacedRestorable(test.Context())
			newerError, isNewer := errors.AsType[*NewerDataError](restorableError)
			if isNewer != testCase.isNewer || !isNewer && restorableError != nil || isNewer && newerError.HubVersion != testCase.wantVersion {
				test.Errorf("restoring it from the page gives %v, want a refusal: %t", restorableError, testCase.isNewer)
			}

			source, sourceError := data.ReplacedSource(test.Context(), nil)
			if sourceError != nil {
				test.Fatal(sourceError)
			}
			if swapError := data.Swap(test.Context(), source, Order{}); swapError != nil {
				test.Errorf("the command can't restore it: %v", swapError)
			}
			if left := readTree(test, root); left[dataFolder+"elohim.db"] != testCase.mainContent {
				test.Error("the main database isn't the one from before")
			}
		})
	}
}

// Decision "The restore's own files": these are the files as this version stores them. A later one has
// to read them, since going back or updating can come between a restore and what goes on with it. Only
// add examples here, and change none.
func TestStoredFilesOfARestoreStayReadable(test *testing.T) {
	const planText = `{"id":"abcdefghijklmnopqrstuvwxyz","content":{"backupName":"before-update-20261201T091500Z-v0.1.0-beta.1","createdAt":"2026-12-01T09:15:00Z",` +
		`"hubVersion":"v0.1.0-beta.1"},"restoredAt":"2026-12-27T15:04:05Z","order":{"caller":{"UserID":"one","Username":"maple","SessionID":"two","SourceIP":"192.0.2.7"},"codeStep":42},` +
		`"masterKeyId":"0123456789abcdef","changesKey":true,"isReplacedData":true,"hasCurrentData":true,"isCurrentLastWorking":true,"isRestoredLastWorking":true,"discardsCurrentData":true,` +
		`"restoredRecord":{"schemaVersion":23,"startedVersion":"v0.1.0-beta.1","startedSchemaVersion":23,"migratingVersion":"v0.1.0-beta.0"}}`
	const noteText = `{"replacedAt":"2026-12-27T15:04:05Z","hubVersion":"v0.3.0","schemaVersion":24,"masterKeyId":"0123456789abcdef","wasLastWorking":true}`
	folder := test.TempDir()
	data := &HubData{config: Config{DataDirectory: folder}, files: newFileOperations()}
	wantPlan := plan{
		Restore: Restore{
			ID: testRestoredID, Content: Content{BackupName: betaSnapshotName, CreatedAt: time.Date(2026, time.December, 1, 9, 15, 0, 0, time.UTC), HubVersion: "v0.1.0-beta.1"},
			RestoredAt: testTime, Order: testOrder,
		},
		MasterKeyID: "0123456789abcdef", ChangesKey: true, IsReplacedData: true, HasCurrentData: true, IsCurrentLastWorking: true, IsRestoredLastWorking: true, DiscardsCurrentData: true,
		RestoredRecord: database.VersionRecord{SchemaVersion: 23, StartedVersion: "v0.1.0-beta.1", StartedSchemaVersion: 23, MigratingVersion: "v0.1.0-beta.0"},
	}
	for _, name := range []string{unfinishedName, awaitedName} {
		if writeError := os.WriteFile(filepath.Join(folder, name), []byte(planText), 0o600); writeError != nil {
			test.Fatal(writeError)
		}
		stored, readError := data.readPlan(name)
		if readError != nil {
			test.Fatalf("%s: %v", name, readError)
		}
		if *stored.Order.Caller != *testOrder.Caller {
			test.Errorf("%s: ordered by %+v, want %+v", name, *stored.Order.Caller, *testOrder.Caller)
		}
		stored.Order.Caller = testOrder.Caller // now the pointers are the same too
		if *stored != wantPlan {
			test.Errorf("%s is read as %+v, want %+v", name, *stored, wantPlan)
		}
	}
	if writeError := os.WriteFile(filepath.Join(folder, replacedNoteName), []byte(noteText), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	wantNote := replacedNote{ReplacedAt: testTime, HubVersion: "v0.3.0", SchemaVersion: 24, MasterKeyID: "0123456789abcdef", WasLastWorking: true}
	if note, readError := readReplacedNote(folder); readError != nil || note != wantNote {
		test.Errorf("%s is read as %+v (%v), want %+v", replacedNoteName, note, readError, wantNote)
	}
	// What is written now is the same, so the examples are complete.
	if writeError := errors.Join(data.writeDocument(filepath.Join(folder, "plan"), &wantPlan), data.writeDocument(filepath.Join(folder, "note"), &wantNote)); writeError != nil {
		test.Fatal(writeError)
	}
	written := readTree(test, folder)
	if written["plan"] != planText || written["note"] != noteText {
		test.Errorf("written now:\n%s\n%s\nwant\n%s\n%s", written["plan"], written["note"], planText, noteText)
	}
}
