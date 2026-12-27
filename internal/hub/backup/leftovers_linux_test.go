package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// otherPartialName is a file that another hub, which shares the folder, is writing.
const otherPartialName = "elohim-backup-20261227T150406Z-v0.1.0.tar" + partialSuffix

// crash writes a backup of hub into folder until the file operation with this number, which
// it doesn't do any more, and nothing after it either, as when the hub's process is killed. It
// reports whether the backup was complete before that.
func crash(test *testing.T, hub testHub, folder string, atOperation int) (isComplete bool) {
	test.Helper()
	copies, copyError := makeCopies(context.Background(), hub.config, false)
	if copyError != nil {
		test.Fatal(copyError)
	}
	operationCount := 0
	use := newFolderUse(folder, func() {
		operationCount++
		if operationCount >= atOperation {
			runtime.Goexit()
		}
	})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, writeError := copies.write(context.Background(), use)
		if writeError != nil {
			test.Error(writeError)
		}
		isComplete = true
	}()
	<-ended
	return isComplete
}

// startAgain does what the hub's start does about interrupted backups.
func startAgain(test *testing.T, folder *Folder) {
	test.Helper()
	if copiesError := folder.DeleteLeftoverCopies(); copiesError != nil {
		test.Error(copiesError)
	}
	if partialError := folder.DeletePartialFiles(context.Background()); partialError != nil {
		test.Error(partialError)
	}
}

// AC-5: wherever a backup is interrupted, the next start deletes what it left, in the data
// folder and in the folder of the backups, where a file of another hub stays. What is there
// under a backup's name is a whole backup. The one exception is a partial file of which this
// hub hasn't noted yet that it's its own: it stays, and is empty.
func TestNextStartDeletesWhatAnInterruptedBackupLeft(test *testing.T) {
	hub, exceptionCount, partialCount, completeCount := newTestHub(test), 0, 0, 0
	for atOperation, isComplete := 1, false; !isComplete; atOperation++ {
		fixture := newFolderFixture(test)
		fixture.config.DataDirectory = hub.config.DataDirectory
		writeTestFile(test, filepath.Join(fixture.config.Path, otherPartialName), []byte("another hub's"))
		isComplete = crash(test, hub, fixture.config.Path, atOperation)
		if _, hasPartial := presentNames(test, fixture.config.Path)[testName+partialSuffix]; hasPartial {
			partialCount++
		}

		startAgain(test, fixture.open(test))
		checkNoCopies(test, hub)
		names := fileNames(test, fixture.config.Path)
		switch {
		case slices.Equal(names, []string{otherPartialName}):
		case slices.Equal(names, []string{testName, otherPartialName}):
			completeCount++
			if _, readError := newTestUse(fixture.config.Path).read(context.Background(), testName, test.TempDir(), hub.config.KeyVault); readError != nil {
				test.Errorf("interrupted at operation %d: there is a backup that can't be read: %v", atOperation, readError)
			}
		case slices.Equal(names, []string{testName + partialSuffix, otherPartialName}):
			exceptionCount++
			if content := readTestFile(test, filepath.Join(fixture.config.Path, testName+partialSuffix)); len(content) != 0 {
				test.Errorf("interrupted at operation %d: a partial file with %d bytes stays", atOperation, len(content))
			}
		default:
			test.Errorf("interrupted at operation %d: the folder has %v", atOperation, names)
		}
	}
	if exceptionCount != 1 || partialCount < 10 || completeCount < 2 {
		test.Errorf("a partial file was there %d times and stayed %d times, and the backup was complete %d times, want one that stays", partialCount, exceptionCount, completeCount)
	}
}

// Without a record that it's this hub's, a partial file stays, even one with the name of the
// interrupted backup. The folder isn't touched at all then, so a start wakes up no disk.
func TestNextStartLeavesTheFilesOfOthers(test *testing.T) {
	hub, fixture := newTestHub(test), newFolderFixture(test)
	fixture.config.DataDirectory = hub.config.DataDirectory
	copies, copyError := makeCopies(context.Background(), hub.config, false)
	if copyError != nil {
		test.Fatal(copyError)
	}
	partialPath := filepath.Join(fixture.config.Path, testName+partialSuffix)
	writeTestFile(test, partialPath, []byte("another hub's"))
	fixture.config.BeforeOperation = func() { test.Error("the start uses the folder of the backups") }
	folder := fixture.open(test)
	// Also while the copies are there, as when the start couldn't delete them.
	if partialError := folder.DeletePartialFiles(context.Background()); partialError != nil {
		test.Error(partialError)
	}
	startAgain(test, folder)
	if _, inspectError := os.Stat(copies.folder); !errors.Is(inspectError, os.ErrNotExist) {
		test.Errorf("the copies are still there (%v)", inspectError)
	}
	if content := string(readTestFile(test, partialPath)); content != "another hub's" {
		test.Errorf("the other hub's file has %q", content)
	}
}

// If the share isn't mounted at the next start, the partial file is deleted at a later one:
// neither a missing folder nor one in the share's place that the hub can't write to counts as
// the share. The copies, which take up the space, are gone at once.
func TestPartialFileIsDeletedOnceTheShareIsBack(test *testing.T) {
	if os.Geteuid() == 0 {
		test.Skip("root can write everywhere")
	}
	hub, fixture := newTestHub(test), newFolderFixture(test)
	fixture.config.DataDirectory = hub.config.DataDirectory
	crash(test, hub, fixture.config.Path, 10)
	partialPath := filepath.Join(fixture.config.Path, testName+partialSuffix)
	if content := readTestFile(test, partialPath); len(content) == 0 {
		test.Error("the partial file is empty, so the backup was interrupted too early")
	}
	placeholder := filepath.Join(test.TempDir(), "placeholder")
	if createError := os.Mkdir(placeholder, 0o500); createError != nil {
		test.Fatal(createError)
	}
	mountedPath := fixture.config.Path
	for _, path := range []string{filepath.Join(placeholder, "missing"), placeholder} {
		fixture.config.Path = path
		folder := fixture.open(test)
		if copiesError := folder.DeleteLeftoverCopies(); copiesError != nil {
			test.Error(copiesError)
		}
		deleteError := folder.DeletePartialFiles(context.Background())
		if deleteError == nil {
			test.Error("a share that isn't mounted counts as one without the partial file")
		}
		checkNoPath(test, deleteError)
	}
	copiesFolder := filepath.Join(hub.config.DataDirectory, strings.TrimSuffix(testName, fileNameEnding)+".copies")
	if names := fileNames(test, copiesFolder); !slices.Equal(names, []string{partialRecordName}) {
		test.Errorf("while the share is gone, the folder of the copies has %v, want only the record", names)
	}
	fixture.config.Path = mountedPath
	startAgain(test, fixture.open(test))
	checkNoCopies(test, hub)
	if names := fileNames(test, mountedPath); len(names) != 0 {
		test.Errorf("the folder of the backups still has %v", names)
	}
}

// leaveInterruptedBackup leaves what an interrupted backup of this hub does, a partial file
// and the note of it, and returns the name of the partial file. createdAt tells it from others.
func (fixture *folderFixture) leaveInterruptedBackup(test *testing.T, createdAt time.Time) (partialName string) {
	test.Helper()
	baseName := Manifest{HubVersion: "v0.1.0", CreatedAt: createdAt}.baseName()
	copiesFolder := filepath.Join(fixture.config.DataDirectory, baseName+".copies")
	if createError := os.Mkdir(copiesFolder, 0o700); createError != nil {
		test.Fatal(createError)
	}
	writeTestFile(test, filepath.Join(copiesFolder, partialRecordName), nil)
	partialName = baseName + fileNameEnding + partialSuffix
	writeTestFile(test, filepath.Join(fixture.config.Path, partialName), []byte("a part"))
	return partialName
}

// AC-1: without a folder that is set up, by the setting or by a line in the container's compose
// file, a start has nothing to say about a partial file. It keeps its note of it, and deletes
// the file once the folder is set up again.
func TestPartialFileStaysWhileNoFolderIsSetUp(test *testing.T) {
	fixture := newFolderFixture(test)
	partialName, mountedPath := fixture.leaveInterruptedBackup(test, testTime), fixture.config.Path
	fixture.config.InContainer = true
	fixture.mountLines = nil
	fixture.addMount("0:80", "/", "overlay")
	for _, path := range []string{"", filepath.Join(test.TempDir(), "missing"), mountedPath} {
		fixture.config.Path = path
		startAgain(test, fixture.open(test))
		if noteCount, names := len(fileNames(test, fixture.config.DataDirectory)), fileNames(test, mountedPath); noteCount != 1 || !slices.Equal(names, []string{partialName}) {
			test.Errorf("with the folder %q there are %d notes and the files %v, want one of each", path, noteCount, names)
		}
	}

	mountTable := fixture.config.MountTable
	fixture.config.MountTable = filepath.Join(test.TempDir(), "missing")
	tableError := NewFolder(fixture.config).DeletePartialFiles(context.Background())
	if !errors.Is(tableError, os.ErrNotExist) {
		test.Errorf("the error is %v, want one of a missing mount table", tableError)
	}
	checkNoPath(test, tableError)

	fixture.config.MountTable = mountTable
	fixture.addMount("8:17", mountedPath, "ext4")
	startAgain(test, fixture.open(test))
	if noteCount, names := len(fileNames(test, fixture.config.DataDirectory)), fileNames(test, mountedPath); noteCount != 0 || len(names) != 0 {
		test.Errorf("with the folder back there are %d notes and the files %v, want none", noteCount, names)
	}
}

// AC-5: the deleting of partial files that is stopped while the share answers has ended by the
// time that DeletePartialFiles returns, and has a note of each file that is still there.
func TestStoppedDeletingEndsBeforeItReturns(test *testing.T) {
	const operationDuration, backupCount = 100 * time.Millisecond, 3
	stoppedCount := 0
	for stopAfter, hasSucceeded := operationDuration/2, false; !hasSucceeded; stopAfter += operationDuration {
		fixture := newFolderFixture(test)
		for backupIndex := range backupCount {
			fixture.leaveInterruptedBackup(test, testTime.Add(time.Duration(backupIndex)*time.Hour))
		}
		synctest.Test(test, func(test *testing.T) {
			fixture.config.BeforeOperation = newShareStandIn(0, operationDuration).beforeOperation
			folder := fixture.open(test)
			stopContext, stop := context.WithTimeout(context.Background(), stopAfter)
			defer stop()
			deleteError := folder.DeletePartialFiles(stopContext)
			if hasSucceeded = deleteError == nil; !hasSucceeded {
				stoppedCount++
				checkStopError(test, deleteError, context.DeadlineExceeded)
			}
			checkNotInUse(test, folder)
			noteCount, fileCount := len(fileNames(test, fixture.config.DataDirectory)), len(fileNames(test, fixture.config.Path))
			if noteCount != fileCount || hasSucceeded && fileCount != 0 {
				test.Errorf("stopped after %s (%v): there are %d notes and %d files", stopAfter, deleteError, noteCount, fileCount)
			}
		})
	}
	if stoppedCount < backupCount {
		test.Errorf("the deleting could be stopped at %d points only", stoppedCount)
	}
}

// AC-5: a backup that fails because its share is gone keeps the record of the partial file that
// it can't delete, so that the next start does. The share is gone in the middle of the file.
func TestPartialFileOfABackupThatLostItsShare(test *testing.T) {
	hub, fixture := newTestHub(test), newFolderFixture(test)
	fixture.config.DataDirectory = hub.config.DataDirectory
	copies, copyError := makeCopies(context.Background(), hub.config, false)
	if copyError != nil {
		test.Fatal(copyError)
	}
	elsewhere := filepath.Join(test.TempDir(), "elsewhere")
	use, operationCount := newTestUse(fixture.config.Path), 0
	use.beforeOperation = func() {
		if operationCount++; operationCount == 10 {
			if renameError := os.Rename(fixture.config.Path, elsewhere); renameError != nil {
				test.Error(renameError)
			}
		}
	}
	_, writeError := copies.write(context.Background(), use)
	if !strings.Contains(errors.Join(writeError).Error(), "deleting what was written of the backup") {
		test.Errorf("the error is %v, want one that says that the partial file is left", writeError)
	}
	if names := fileNames(test, copies.folder); !slices.Equal(names, []string{partialRecordName}) {
		test.Errorf("the folder of the copies has %v, want only the record", names)
	}
	fixture.config.Path = elsewhere
	startAgain(test, fixture.open(test))
	checkNoCopies(test, hub)
	if names := fileNames(test, elsewhere); len(names) != 0 {
		test.Errorf("the folder of the backups still has %v", names)
	}
}

// The hub's state of the folder outlives a restart within the process: what was stuck before
// still counts, and the start doesn't touch the folder a second time. Deleting partial files
// that hangs ends soon after the hub is to stop. Once the share answers, everything is
// cleaned up.
func TestRestartWhileTheShareHangs(test *testing.T) {
	hub := newTestHub(test)
	for hangsFrom, hasSucceeded := 1, false; !hasSucceeded; hangsFrom++ {
		fixture := newFolderFixture(test)
		fixture.config.DataDirectory = hub.config.DataDirectory
		crash(test, hub, fixture.config.Path, 10)
		synctest.Test(test, func(test *testing.T) {
			standIn := newShareStandIn(hangsFrom, 0)
			fixture.config.BeforeOperation = standIn.beforeOperation
			folder := fixture.open(test)
			if copiesError := folder.DeleteLeftoverCopies(); copiesError != nil {
				test.Error(copiesError)
			}
			stopContext, stop := context.WithTimeout(context.Background(), time.Second)
			defer stop()
			var deleteError error
			duration := lasting(func() { deleteError = folder.DeletePartialFiles(stopContext) })
			if deleteError == nil {
				hasSucceeded = true
				return
			}
			checkStopError(test, deleteError, context.DeadlineExceeded)
			if duration > stopLimit {
				test.Errorf("operation %d hangs: the deleting ends %s after the start", hangsFrom, duration)
			}

			if copiesError := folder.DeleteLeftoverCopies(); copiesError != nil {
				test.Error(copiesError)
			}
			secondError := folder.DeletePartialFiles(context.Background())
			if !errors.Is(secondError, ErrInUse) {
				test.Errorf("operation %d hangs: at the second start the error is %v, want %v", hangsFrom, secondError, ErrInUse)
			}
			checkLook(test, folder, true)
			checkInUse(test, folder, hub)
			standIn.checkCounts(test, 2)
			standIn.answer()
			checkLook(test, folder, false)
			// Whatever the stuck start was at, the next one finishes it.
			startAgain(test, folder)
			checkNoCopies(test, hub)
			if names := fileNames(test, fixture.config.Path); len(names) != 0 {
				test.Errorf("operation %d hung: the folder of the backups still has %v", hangsFrom, names)
			}
		})
	}
}
