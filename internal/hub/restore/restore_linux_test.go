package restore

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"elohim/internal/hub/backup"
)

// AC-8, AC-11 and spec decision "When the disk is short of space": there has to be room for the
// databases of the backup beside the hub's own and the replaced ones. If there isn't, the error
// says how much the replaced ones take, and whether they are the last that worked, which a damaged
// note leaves open. Nothing has changed.
func TestReadBackupWithoutTheSpace(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	const outdatedSize = 5 << 20
	withReplaced := confirmableHub(test, hubKey, hubKey, hubKey)
	withReplaced[folderInData(outdatedPrefix+testRestoredID)+"metrics.db"] = strings.Repeat("x", outdatedSize)
	withDamagedNote := joined(withReplaced, tree{folderInData(ReplacedDataName) + replacedNoteName: "damaged"})
	withDamagedOutdated := joined(withReplaced, tree{folderInData(outdatedPrefix+testRestoredID) + replacedNoteName: "damaged"})
	// As after the user has deleted the replaced data by hand. DeleteReplacedData leaves the rest.
	withoutReplaced := joined(withReplaced)
	for path := range withReplaced {
		if strings.HasPrefix(path, folderInData(ReplacedDataName)) {
			delete(withoutReplaced, path)
		}
	}
	withUntried := joined(withReplaced, untriedSet(test, folderInData(ReplacedDataName), "replaced", hubKey))
	confirmed := joined(withReplaced)
	delete(confirmed, dataFolder+awaitedName)
	backupDirectory, name := test.TempDir(), "elohim-backup-20261220T000000Z-v0.1.0.tar"
	writeHugeBackup(test, filepath.Join(backupDirectory, name), hubKey)
	for _, testCase := range []struct {
		name          string
		files         tree
		hasMoreSpace  bool
		isLastWorking bool
	}{
		{"with replaced data", withReplaced, true, true},
		{"with a damaged note", withDamagedNote, true, true},
		{"with a damaged note beside older data", withDamagedOutdated, true, true},
		{"with only older data", withoutReplaced, false, false},
		{"with replaced data that never worked", withUntried, true, false},
		{"after the restored data has worked", confirmed, true, false},
		{"without", joined(untouchedFiles, hubFiles(dataFolder, "current"), tree{keyFolder: "", keyFolder + "master.key": hubKey.line}), false, false},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			root := testCase.files.write(test)
			data := openTestData(test, root, false)
			defer closeTestData(test, data)
			folder := backup.NewFolder(backup.FolderConfig{
				Path: backupDirectory, DataDirectory: filepath.Join(root, dataFolder), MountTable: "/proc/self/mountinfo", BlockDevices: "/sys/dev/block",
			})

			source, readError := data.ReadBackup(test.Context(), folder, name, hubKey.vault)

			var spaceError *NoSpaceError
			if !errors.As(readError, &spaceError) || source != nil {
				test.Fatalf("the error is %v, want a NoSpaceError", readError)
			}
			if testCase.hasMoreSpace != (spaceError.ReplacedSize > outdatedSize) || !testCase.hasMoreSpace && spaceError.ReplacedSize != 0 {
				test.Errorf("the replaced data takes %d bytes", spaceError.ReplacedSize)
			}
			if spaceError.IsReplacedLastWorking != testCase.isLastWorking {
				test.Errorf("the replaced data is the last that worked: %t, want %t", spaceError.IsReplacedLastWorking, testCase.isLastWorking)
			}
			if !strings.Contains(spaceError.Error(), "are needed") {
				test.Errorf("the error is %q", spaceError)
			}
			if wrong := differences(readTree(test, root), testCase.files); wrong != "" {
				test.Errorf("something has changed:\n%s", wrong)
			}
			if deleteError := data.DeleteReplacedData(); testCase.hasMoreSpace && fmt.Sprint(spaceError.DeletionError) != fmt.Sprint(deleteError) || !testCase.hasMoreSpace && spaceError.DeletionError != nil {
				test.Errorf("deleting the replaced data is to give %v, and gives %v", spaceError.DeletionError, deleteError)
			}
		})
	}
}

// writeHugeBackup writes a backup to path that no disk has the space for. All of it but the
// manifest is a hole in the file.
func writeHugeBackup(test *testing.T, path string, key testKey) {
	test.Helper()
	const hugeSize = 1 << 43
	manifest, encodeError := json.Marshal(backup.Manifest{
		FormatVersion: 1, HubVersion: testBackup.HubVersion, CreatedAt: testBackup.CreatedAt, MasterKeyID: key.vault.MasterKeyID(),
		Databases: []backup.Database{{Name: "elohim.db", Size: hugeSize, SchemaVersion: 1}, {Name: "audit.db", Size: 512, SchemaVersion: 1}},
	})
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	var content bytes.Buffer
	archive := tar.NewWriter(&content)
	headerError := archive.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "manifest.json", Size: int64(len(manifest)), Mode: 0o600, ModTime: testBackup.CreatedAt, Format: tar.FormatGNU})
	_, contentError := archive.Write(manifest)
	writeError := errors.Join(headerError, contentError, archive.Flush(), os.WriteFile(path, content.Bytes(), 0o600))
	// The two databases, the seal of 32 bytes with its padding, each with a header, and two
	// blocks at the end.
	const restSize = 512 + hugeSize + 512 + 512 + 512 + 512 + 2*512
	if growError := errors.Join(writeError, os.Truncate(path, int64(content.Len())+restSize)); growError != nil {
		test.Fatal(growError)
	}
}

// AC-9, AC-11: a master key file that is mounted itself, as a Docker secret is, can't be replaced.
// The restore is refused before anything changes, with the ID of the key that has to be put
// there. /proc is mounted on every Linux, and stands in for such a file.
func TestSwapRefusesToReplaceAMountedKeyFile(test *testing.T) {
	root, source := lockedHub(test)
	data := openTestData(test, root, false)
	defer closeTestData(test, data)
	data.config.MasterKeyFile = "/proc"

	swapError := data.Swap(test.Context(), source, Order{})

	if !errors.Is(swapError, ErrKeyFileMounted) || !strings.Contains(swapError.Error(), source.keyVault.MasterKeyID()) {
		test.Errorf("the error is %v, want ErrKeyFileMounted with the key's ID", swapError)
	}
	checkCurrentData(test, root)
	if unknownError := data.CheckKeyReplaceable(""); !errors.Is(unknownError, ErrKeyFileMounted) || !strings.HasSuffix(unknownError.Error(), "put the master key there that the data needs") {
		test.Errorf("without the key's ID, the error is %v", unknownError)
	}
}

// inNamespaceVariable is set for the test binary that isInNamespace starts in namespaces of its own.
const inNamespaceVariable = "ELOHIM_TEST_IN_NAMESPACE"

// isInNamespace reports whether the test runs as root of its own user namespace, whose mounts nobody
// else sees: only root can mount a file. If not, it runs the test again in one, and fails it if that
// fails. The test then has nothing left to do.
func isInNamespace(test *testing.T) bool {
	test.Helper()
	if os.Getenv(inNamespaceVariable) != "" {
		return true
	}
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	//nolint:gosec // G204: the program is this test binary, and the arguments are the test's own.
	command := exec.CommandContext(test.Context(), executable, "-test.run=^"+test.Name()+"$", "-test.v")
	command.Env = append(os.Environ(), inNamespaceVariable+"=1")
	command.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	if output, runError := command.CombinedOutput(); runError != nil || !bytes.Contains(output, []byte("--- PASS: "+test.Name())) {
		test.Errorf("in namespaces of its own (which have to be allowed without root) the test gives %v:\n%s", runError, output)
	}
	return false
}

// mountItself mounts the file at path onto itself until the test ends.
func mountItself(test *testing.T, path string) {
	test.Helper()
	if mountError := unix.Mount(path, path, "", unix.MS_BIND, ""); mountError != nil {
		test.Fatal(mountError)
	}
	test.Cleanup(func() {
		if unmountError := unix.Unmount(path, 0); unmountError != nil {
			test.Error(unmountError)
		}
	})
}

// AC-11: a database file that is mounted itself can't be renamed. The restore is refused before
// anything changes, not after its note is in place.
func TestSwapRefusesADatabaseThatIsMountedItself(test *testing.T) {
	if !isInNamespace(test) {
		return
	}
	root, source := lockedHub(test)
	mountItself(test, filepath.Join(root, dataFolder, "audit.db"))
	data := openTestData(test, root, false)
	defer closeTestData(test, data)

	swapError := data.Swap(test.Context(), source, Order{})

	if swapError == nil || errors.Is(swapError, ErrUnfinished) || !strings.Contains(swapError.Error(), "audit.db is mounted itself") {
		test.Errorf("the error is %v, want one before the restore counts", swapError)
	}
	checkCurrentData(test, root)
}

// Decision "Replaced data that the button can't restore": it shows beforehand that the data needs another
// master key than the hub's, whose file is mounted itself.
func TestReplacedDataThatNeedsAMountedKeyFileChanged(test *testing.T) {
	if !isInNamespace(test) {
		return
	}
	hubKey, currentKey := newTestKey(test, "KEY-OF-HUB"), newTestKey(test, "KEY-OF-BACKUP")
	files := confirmableHub(test, hubKey, currentKey, hubKey)
	delete(files, dataFolder+awaitedName)
	root := files.write(test)
	data := openTestData(test, root, false)
	defer closeTestData(test, data)
	if restorableError := data.CheckReplacedRestorable(test.Context()); restorableError != nil {
		test.Errorf("before the file is mounted, the data is refused: %v", restorableError)
	}
	mountItself(test, filepath.Join(root, keyFolder, "master.key"))

	restorableError := data.CheckReplacedRestorable(test.Context())
	if !errors.Is(restorableError, ErrKeyFileMounted) || !strings.Contains(restorableError.Error(), hubKey.vault.MasterKeyID()) {
		test.Errorf("the error is %v, want ErrKeyFileMounted with the key's ID", restorableError)
	}
}

// m2/upgrade, AC 4: what the swap would refuse because of a mounted file is refused before the copies
// for going back, which can take long.
func TestGoingBackWithAMountedKeyFileCopiesNothing(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	data := openTestData(test, updatedHub(test, hubKey).write(test), false)
	defer closeTestData(test, data)
	data.config.MasterKeyFile = "/proc"
	data.files.carryOut = func(operation fileOperation, change func() error) error {
		test.Errorf("%s %s", operation.kind, filepath.Base(operation.path))
		return change()
	}

	if _, restoreError := goBack(test, data, betaSnapshotName, hubKey.vault); !errors.Is(restoreError, ErrKeyFileMounted) {
		test.Errorf("the error is %v, want %v", restoreError, ErrKeyFileMounted)
	}
}
