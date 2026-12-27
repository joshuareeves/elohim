package hub

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"elohim/internal/hub/backup"
	"elohim/web"
)

// Tests for spec m2/backup; AC numbers refer to it. internal/hub/backup has those of the folder
// itself, and cmd/elohim-hub those with real mounts.

// interruptedBackupName is the name of a backup without its ending.
const interruptedBackupName = "elohim-backup-20261227T150405Z-v0.1.0"

// leaveInterruptedBackup puts into dataDirectory and backupDirectory what a backup leaves when
// the hub is killed while it writes. It returns the paths of the copy of a database and of the
// partial file.
func leaveInterruptedBackup(test *testing.T, dataDirectory, backupDirectory string) (copyPath, partialPath string) {
	test.Helper()
	copiesFolder := filepath.Join(dataDirectory, interruptedBackupName+".copies")
	if createError := os.Mkdir(copiesFolder, 0o700); createError != nil {
		test.Fatal(createError)
	}
	copyPath, partialPath = filepath.Join(copiesFolder, "elohim.db"), filepath.Join(backupDirectory, interruptedBackupName+".tar.partial")
	for _, path := range []string{copyPath, partialPath, filepath.Join(copiesFolder, "partial-file-created")} {
		if writeError := os.WriteFile(path, nil, 0o600); writeError != nil {
			test.Fatal(writeError)
		}
	}
	return copyPath, partialPath
}

// exists reports whether there is anything at path.
func exists(test *testing.T, path string) bool {
	test.Helper()
	isThere, inspectError := fileExists(path)
	if inspectError != nil {
		test.Fatal(inspectError)
	}
	return isThere
}

// AC-1, AC-5: the hub's start deletes what an interrupted backup left, in the data folder and
// in the folder of the backups.
func TestRunDeletesWhatAnInterruptedBackupLeft(test *testing.T) {
	config := testConfig(ownerOnlyDirectory(test), "127.0.0.1:0")
	config.BackupDirectory = test.TempDir()
	copyPath, partialPath := leaveInterruptedBackup(test, config.DataDirectory, config.BackupDirectory)
	hub := startHubWithConfig(test, config)
	waitUntil(test, "the partial file is deleted", func() bool { return !exists(test, partialPath) })
	waitUntil(test, "the folder of the copies is deleted too", func() bool { return !exists(test, filepath.Dir(copyPath)) })
	if stopError := hub.stop(); stopError != nil {
		test.Errorf("Run returned %v, want nil", stopError)
	}
}

// AC-1: while the folder of the backups is missing, the hub starts and works, and doesn't
// create it. What it can't delete there is only a warning, which names no path.
func TestRunWithoutTheFolderOfTheBackups(test *testing.T) {
	config := testConfig(ownerOnlyDirectory(test), "127.0.0.1:0")
	config.BackupDirectory = filepath.Join(test.TempDir(), "backups")
	copyPath, _ := leaveInterruptedBackup(test, config.DataDirectory, test.TempDir())
	hub := startHubWithConfig(test, config)
	if exists(test, copyPath) {
		test.Error("the copy of a database, which takes up space, is still there")
	}
	var warning string
	waitUntil(test, "the hub warns", func() bool {
		for line := range strings.Lines(hub.logs.String()) {
			if strings.Contains(line, "couldn't delete the incomplete file") {
				warning = line
			}
		}
		return warning != ""
	})
	if !strings.Contains(warning, "no such file or directory") || strings.Contains(warning, config.BackupDirectory) || strings.Contains(warning, interruptedBackupName) {
		test.Errorf("the warning is %s, want the reason, without a path", warning)
	}
	if status, body := get(test, "https://"+hub.address+"/api/v1/machines"); status != http.StatusOK {
		test.Errorf("the hub answers %d %s", status, body)
	}
	if stopError := hub.stop(); stopError != nil || exists(test, config.BackupDirectory) {
		test.Errorf("Run returned %v, and the folder exists: %t, want neither", stopError, exists(test, config.BackupDirectory))
	}
}

// AC-1: a share that hangs holds up neither the hub's start nor its stop, nor its next start
// within the same process, which goes on with the same folder. Once the share answers, the
// start after that deletes what is left there.
func TestRunWhileTheShareHangs(test *testing.T) {
	config := testConfig(ownerOnlyDirectory(test), "127.0.0.1:0")
	config.BackupDirectory = test.TempDir()
	_, partialPath := leaveInterruptedBackup(test, config.DataDirectory, config.BackupDirectory)
	shareAnswers := make(chan struct{})
	var operationCount atomic.Int64
	backupFolder := backup.NewFolder(backup.FolderConfig{
		Path: config.BackupDirectory, DataDirectory: config.DataDirectory, MountTable: linuxMountTable, BlockDevices: linuxBlockDevices,
		BeforeOperation: func() {
			operationCount.Add(1)
			<-shareAnswers
		},
	})
	runHub := func(ctx context.Context, logger *slog.Logger) error {
		return run(ctx, config, logger, releaseSource{buildVersion: "dev", httpClient: &http.Client{}}, dailyCertificateSchedule(), web.BuiltUI(), backupFolder)
	}
	stopHub := func(hub runningHub) {
		stoppedAt := time.Now()
		if stopError := hub.stop(); stopError != nil {
			test.Errorf("Run returned %v, want nil", stopError)
		}
		// It takes at most 2 seconds. The rest is for a busy machine.
		if duration := time.Since(stoppedAt); duration > 8*time.Second {
			test.Errorf("the hub took %s to stop", duration)
		}
	}
	hub := startHubRunning(test, config.DataDirectory, runHub)
	waitUntil(test, "the start uses the folder", func() bool { return operationCount.Load() == 1 })
	stopHub(hub)
	hub = startHubSignedOut(test, runHub)
	waitUntil(test, "the next start says that the folder is in use", func() bool { return strings.Contains(hub.logs.String(), backup.ErrInUse.Error()) })
	stopHub(hub)
	if count := operationCount.Load(); count != 1 || !exists(test, partialPath) {
		test.Errorf("%d file operations wait for the share, want one", count)
	}

	close(shareAnswers)
	waitUntil(test, "nothing is stuck any more", func() bool {
		view, lookError := backupFolder.Look(context.Background())
		return lookError == nil && !view.IsStuck
	})
	hub = startHubSignedOut(test, runHub)
	waitUntil(test, "the partial file is deleted", func() bool { return !exists(test, partialPath) })
	stopHub(hub)
}
