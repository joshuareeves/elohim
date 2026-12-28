package restore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"elohim/internal/hub/database"
)

// lockedHub returns a hub's folder that isn't open yet, with a backup in it to restore, and the
// source for that.
func lockedHub(test *testing.T) (root string, source *Source) {
	test.Helper()
	hubKey := newTestKey(test, "KEY-OF-HUB")
	files := joined(untouchedFiles, hubFiles(dataFolder, "current"), backupFiles(folderInData(restoredPrefix+testRestoredID), "backup"), tree{keyFolder: "", keyFolder + "master.key": hubKey.line})
	return files.write(test), &Source{content: testBackup, restoredID: testRestoredID, keyVault: hubKey.vault}
}

// checkCurrentData fails the test unless the hub's data in root is as lockedHub has made it.
func checkCurrentData(test *testing.T, root string) {
	test.Helper()
	left := readTree(test, root)
	for path, content := range hubFiles(dataFolder, "current") {
		if leftContent, isThere := left[path]; !isThere || leftContent != content {
			test.Errorf("%s has %q (there: %t), want %q", path, leftContent, isThere, content)
		}
	}
}

// Spec m2/backup, "A lock on the data folder": a second hub, or a restore while the hub runs,
// waits a few seconds and is then refused. If the first one ends in that time, it goes on. That
// is also how a hub starts again within its process.
func TestOpenWaitsForTheLock(test *testing.T) {
	root, _ := lockedHub(test)
	config := Config{DataDirectory: filepath.Join(root, dataFolder), MasterKeyFile: filepath.Join(root, keyFolder, "master.key"), Now: time.Now}
	synctest.Test(test, func(test *testing.T) {
		first := openTestData(test, root, false)
		startedAt := time.Now()
		if _, openError := Open(test.Context(), config); !errors.Is(openError, ErrInUse) || time.Since(startedAt) != lockLimit {
			test.Errorf("the second one gets %v after %v, want ErrInUse after %v", openError, time.Since(startedAt), lockLimit)
		}
		time.AfterFunc(2*time.Second, func() { closeTestData(test, first) })
		startedAt = time.Now()
		second, openError := Open(test.Context(), config)
		if openError != nil || time.Since(startedAt) > 2*time.Second+lockInterval {
			test.Fatalf("with the first one closed after 2 seconds, the second gets %v after %v", openError, time.Since(startedAt))
		}
		interruptedContext, interrupt := context.WithCancel(test.Context())
		time.AfterFunc(time.Second, interrupt)
		if _, openError = Open(interruptedContext, config); !errors.Is(openError, context.Canceled) {
			test.Errorf("interrupted while it waits, Open returns %v", openError)
		}
		closeTestData(test, second)
	})
}

// Spec m2/backup, "A lock on the data folder": commands work beside the hub and beside each
// other. A swap waits for them, and is refused if they take too long. Nothing has changed then.
func TestSwapWaitsForCommands(test *testing.T) {
	root, source := lockedHub(test)
	dataDirectory := filepath.Join(root, dataFolder)
	synctest.Test(test, func(test *testing.T) {
		data := openTestData(test, root, false)
		defer closeTestData(test, data)
		var unlocks [2]func()
		for commandIndex := range unlocks {
			var lockError error
			if unlocks[commandIndex], lockError = LockForCommand(test.Context(), dataDirectory); lockError != nil {
				test.Fatal(lockError)
			}
		}
		if _, lockError := data.lockForMoving(test.Context()); lockError == nil {
			test.Error("a swap doesn't wait for the commands")
		}
		unlocks[0]()
		checkCurrentData(test, root)
		time.AfterFunc(time.Second, unlocks[1])

		if swapError := data.Swap(test.Context(), source, Order{}); swapError != nil {
			test.Errorf("once the commands have ended, the swap returns %v", swapError)
		}

		unlock, lockError := data.lockForMoving(test.Context())
		if lockError != nil {
			test.Fatal(lockError)
		}
		if _, commandError := LockForCommand(test.Context(), dataDirectory); commandError == nil {
			test.Error("a command works with the databases while a swap moves them")
		}
		unlock()
	})
}

// A command may not work with what can be a mixture.
func TestLockForCommandRefusesAnUnfinishedRestore(test *testing.T) {
	root, _ := lockedHub(test)
	dataDirectory := filepath.Join(root, dataFolder)
	if writeError := os.WriteFile(filepath.Join(dataDirectory, unfinishedName), []byte("{}"), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	if _, lockError := LockForCommand(test.Context(), dataDirectory); lockError == nil {
		test.Error("the command isn't refused")
	}
	// The refusal gives its lock back.
	data := openTestData(test, root, false)
	defer closeTestData(test, data)
	unlock, lockError := data.lockForMoving(test.Context())
	if lockError != nil {
		test.Fatal(lockError)
	}
	unlock()
}

// Spec m2/backup, "A lock on the data folder": a hub of v0.1.0-alpha.1 takes no lock, and is
// noticed by its open databases, each on its own.
func TestSwapNoticesAnOpenDatabase(test *testing.T) {
	for _, name := range databaseNames {
		test.Run(name, func(test *testing.T) {
			root, source := lockedHub(test)
			databasePath := filepath.Join(root, dataFolder, name)
			for _, path := range []string{databasePath, databasePath + "-wal", databasePath + "-shm", databasePath + "-journal"} {
				if removeError := os.RemoveAll(path); removeError != nil {
					test.Fatal(removeError)
				}
			}
			openDatabase, openError := database.Open(test.Context(), databasePath)
			if openError != nil {
				test.Fatal(openError)
			}
			defer func() {
				if closeError := openDatabase.Close(); closeError != nil {
					test.Error(closeError)
				}
			}()
			if _, createError := openDatabase.ExecContext(test.Context(), "CREATE TABLE test (id INTEGER)"); createError != nil {
				test.Fatal(createError)
			}
			data := openTestData(test, root, false)
			defer closeTestData(test, data)

			// Nothing here may read the database's file before: closing it would end SQLite's
			// locks, which are this process's own.
			swapError := data.Swap(test.Context(), source, Order{})

			if !errors.Is(swapError, ErrInUse) {
				test.Errorf("the error is %v, want ErrInUse", swapError)
			}
			if _, isMoved := readTree(test, root)[folderInData(ReplacedDataName)]; isMoved {
				test.Error("the databases were moved")
			}
		})
	}
}

// m2/upgrade, AC 4 and the decision "What is copied": going back has the databases to itself from before
// the first copy until all is in place, so that nothing gets into the audit log that the copy lacks.
func TestGoingBackKeepsCommandsOut(test *testing.T) {
	root := updatedHub(test, newTestKey(test, "KEY-OF-HUB")).write(test)
	data := openTestData(test, root, false)
	defer closeTestData(test, data)
	folder, openError := os.Open(filepath.Clean(filepath.Join(root, dataFolder)))
	if openError != nil {
		test.Fatal(openError)
	}
	defer func() {
		if closeError := folder.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	copyCount := 0
	data.files.carryOut = func(operation fileOperation, change func() error) error {
		if lockError := tryLock(folder, true); !errors.Is(lockError, errLocked) {
			test.Errorf("a command can lock the databases (%v) before %s %s", lockError, operation.kind, filepath.Base(operation.path))
		}
		if operation.kind == copyDatabaseOperation {
			copyCount++
		}
		return change()
	}

	if _, restoreError := goBack(test, data, betaSnapshotName, nil); restoreError != nil {
		test.Fatal(restoreError)
	}

	if copyCount != 4 {
		test.Errorf("%d databases were copied, want 4", copyCount)
	}
	if lockError := tryLock(folder, true); lockError != nil {
		test.Errorf("a command still can't lock the databases afterwards: %v", lockError)
	}
}
