package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"elohim/internal/hub/vault/vaulttest"
)

// moreThanAnyDisk is a size, 15 TiB, that a file with a hole in it can have but for which
// no disk of a test has the space.
const moreThanAnyDisk = 15 << 40

// AC-5: a link, a pipe, a socket or a folder with the name of a backup is refused at once,
// and isn't listed. A pipe whose other end nobody opens doesn't hold up the hub.
func TestOnlyOrdinaryFilesAreRead(test *testing.T) {
	forged := newForgery(vaulttest.Open(test, nil))
	genuineFolder := forged.write(test)
	for kind, create := range map[string]func(path string) error{
		"a symbolic link": func(path string) error { return os.Symlink(filepath.Join(genuineFolder, testName), path) },
		"a pipe":          func(path string) error { return unix.Mkfifo(path, 0o600) },
		"a folder":        func(path string) error { return os.Mkdir(path, 0o700) },
		"a socket": func(path string) error {
			listener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "unix", path)
			if listenError == nil {
				test.Cleanup(func() { _ = listener.Close() }) // the test only needs its file
			}
			return listenError
		},
	} {
		// Not test.TempDir, whose path is too long for a socket.
		folder, folderError := os.MkdirTemp("", "backup")
		if folderError != nil {
			test.Fatal(folderError)
		}
		test.Cleanup(func() {
			if removeError := os.RemoveAll(folder); removeError != nil {
				test.Error(removeError)
			}
		})
		if createError := create(filepath.Join(folder, testName)); createError != nil {
			test.Fatal(createError)
		}
		test.Run(kind, func(test *testing.T) {
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				forged.checkRefused(test, folder, testName, ErrDamaged, "isn't an ordinary file")
				if listing, listError := newTestUse(folder).list(context.Background()); listError != nil || len(listing.Backups)+len(listing.Unreadable) != 0 {
					test.Errorf("the list is %+v (%v), want it empty", listing, listError)
				}
			}()
			select {
			case <-ended:
			case <-time.After(30 * time.Second):
				panic("reading " + kind + " never ends") // the goroutine can't be stopped
			}
		})
	}
}

// checkSpaceError fails the test unless spaceError says that there is too little space,
// without a path. On the hub's own disk 64 MiB have to stay free, and the error says that
// the space needed includes them (spec decision "A backup is one file").
func checkSpaceError(test *testing.T, spaceError error, includesSpare bool) {
	test.Helper()
	if !errors.Is(spaceError, unix.ENOSPC) || errors.Is(spaceError, ErrDamaged) {
		test.Errorf("the error is %v, want too little space", spaceError)
	}
	if saysSpare := strings.Contains(fmt.Sprint(spaceError), "MiB are needed, which includes 64 MiB that have to stay free"); saysSpare != includesSpare {
		test.Errorf("the error %q says that 64 MiB have to stay free: %t, want %t", spaceError, saysSpare, includesSpare)
	}
	checkNoPath(test, spaceError)
}

// AC-5: too little space in the data folder is noticed before anything is copied.
func TestBackupChecksTheSpaceForTheCopies(test *testing.T) {
	hub, folder := newTestHub(test), test.TempDir()
	path := filepath.Join(hub.config.DataDirectory, metricsDatabaseName)
	if closeError := hub.metricsDatabase.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	// Without a number of pages in its header, the size of the file is the database's.
	content := readTestFile(test, path)
	copy(content[28:32], make([]byte, 4))
	writeTestFile(test, path, content)
	if growError := os.Truncate(path, moreThanAnyDisk); growError != nil {
		test.Fatal(growError)
	}
	watchingContext := &steppingContext{Context: context.Background(), atStep: func(int64) { checkNoCopies(test, hub) }}
	_, backupError := hub.makeBackup(watchingContext, folder, true)
	checkSpaceError(test, backupError, true)
	if names := fileNames(test, folder); len(names) != 0 {
		test.Errorf("the folder of the backups has %v, want nothing", names)
	}
	checkNoCopies(test, hub)
	if _, smallerError := hub.makeBackup(context.Background(), folder, false); smallerError != nil {
		test.Errorf("without the history there's enough space, but: %v", smallerError)
	}
}

// AC-5: too little space in the folder of the backups is noticed before anything is
// written there.
func TestBackupChecksTheSpaceForItsFile(test *testing.T) {
	hub, folder := newTestHub(test), test.TempDir()
	copies, copyError := makeCopies(context.Background(), hub.config, true)
	if copyError != nil {
		test.Fatal(copyError)
	}
	copies.manifest.Databases[2].Size = moreThanAnyDisk
	watchingContext := &steppingContext{Context: context.Background(), atStep: func(int64) {
		if names := fileNames(test, folder); len(names) != 0 {
			test.Errorf("%v was begun", names)
		}
	}}
	_, writeError := copies.write(watchingContext, newTestUse(folder))
	checkSpaceError(test, writeError, false)
	if names := fileNames(test, folder); len(names) != 0 {
		test.Errorf("the folder of the backups has %v, want nothing", names)
	}
	checkNoCopies(test, hub)
}

// writeHuge writes the forgery into a folder of its own, which it returns, with a history of
// moreThanAnyDisk that is a hole in the file.
func (forgery *forgery) writeHuge(test *testing.T) (folder string) {
	test.Helper()
	forgery.manifest.Databases[2].Size = moreThanAnyDisk
	content := forgery.content(test)
	folder = test.TempDir()
	path := filepath.Join(folder, testName)
	writeTestFile(test, path, content[:3*blockSize])
	manifest, manifestSize, manifestError := readManifest(strings.NewReader(string(content)), testName)
	if manifestError != nil {
		test.Fatal(manifestError)
	}
	if growError := os.Truncate(path, manifest.archiveSize(manifestSize)); growError != nil {
		test.Fatal(growError)
	}
	return folder
}

// AC-5: a file with a hole takes up nothing, but the databases in it would fill the hub's
// disk. It's refused before anything is written.
func TestReadChecksTheSpace(test *testing.T) {
	forged := newForgery(vaulttest.Open(test, nil))
	folder, destination := forged.writeHuge(test), test.TempDir()
	watchingContext := &steppingContext{Context: context.Background(), atStep: func(int64) { test.Error("reading was begun") }}
	_, readError := newTestUse(folder).read(watchingContext, testName, destination, forged.keyVault)
	checkSpaceError(test, readError, true)
	// What has to stay free is needed too, also for a small backup.
	if spaceError := checkFreeSpace(destination, 1, moreThanAnyDisk); !errors.Is(spaceError, unix.ENOSPC) {
		test.Errorf("the error is %v, want too little space", spaceError)
	}
	if names := fileNames(test, destination); !slices.Equal(names, []string{}) {
		test.Errorf("reading leaves %v, want nothing", names)
	}
}

// AC-3: the list reads no more of a file than its manifest: one of 15 TiB is listed, and as
// complete, which would take hours otherwise.
func TestListOfAHugeFile(test *testing.T) {
	folder := newForgery(vaulttest.Open(test, nil)).writeHuge(test)
	listing, listError := newTestUse(folder).list(context.Background())
	if listError != nil || len(listing.Backups) != 1 || listing.Backups[0].IsIncomplete {
		test.Errorf("the list has %+v (%v), want one complete backup", listing.Backups, listError)
	}
}

// AC-5: when it's the hub's own disk that fails while a backup is read, the error doesn't
// blame the backup. /dev/full is a disk without any space.
func TestUnpackingOntoAFullDisk(test *testing.T) {
	forged := newForgery(vaulttest.Open(test, nil))
	fullDisk, openError := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if openError != nil {
		test.Fatal(openError)
	}
	source := bytes.NewReader(entryBytes(test, forged.databases[0]))
	unpackError := unpackDatabase(context.Background(), &pathlessFile{file: fullDisk, use: newTestUse("")}, source, forged.manifest.Databases[0])
	if text := fmt.Sprint(unpackError); !errors.Is(unpackError, unix.ENOSPC) || text != "unpacking elohim.db: writing: no space left on device" {
		test.Errorf("the error is %q, want one that says that writing failed", text)
	}
}
