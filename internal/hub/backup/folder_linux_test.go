package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"elohim/internal/hub/vault/vaulttest"
)

// folderFixture is a folder for backups and what the hub learns about it from Linux. None of
// that depends on the machine that the test runs on.
type folderFixture struct {
	config FolderConfig
	// mountLines are the lines of the mount table.
	mountLines []string
}

// newFolderFixture returns a fixture with an empty folder for the backups, on another disk
// than the hub's empty data folder.
func newFolderFixture(test *testing.T) *folderFixture {
	test.Helper()
	fixture := &folderFixture{config: FolderConfig{
		Path: test.TempDir(), DataDirectory: test.TempDir(), MountTable: filepath.Join(test.TempDir(), "mountinfo"), BlockDevices: test.TempDir(),
	}}
	fixture.addMount("8:1", "/", "ext4")
	fixture.addMount("8:1", fixture.config.DataDirectory, "ext4")
	fixture.addMount("8:17", fixture.config.Path, "ext4")
	fixture.addDisk(test, "sda", "8:0", "8:1", "8:2")
	fixture.addDisk(test, "sdb", "8:16", "8:17")
	return fixture
}

// addMount adds a file system, on the device with this number, to the mount table.
func (fixture *folderFixture) addMount(device, point, fileSystem string) {
	fixture.mountLines = append(fixture.mountLines, fmt.Sprintf("36 35 %s / %s rw,relatime shared:1 - %s source rw", device, point, fileSystem))
}

// addDisk adds a disk, with its number and those of its partitions, as Linux has it in
// /sys/dev/block.
func (fixture *folderFixture) addDisk(test *testing.T, name, diskDevice string, partitionDevices ...string) {
	test.Helper()
	diskFolder := filepath.Join(fixture.config.BlockDevices, "devices", name)
	folderByDevice := map[string]string{diskDevice: diskFolder}
	for partitionIndex, device := range partitionDevices {
		folderByDevice[device] = filepath.Join(diskFolder, fmt.Sprintf("%s%d", name, partitionIndex+1))
	}
	for device, deviceFolder := range folderByDevice {
		linkError := errors.Join(os.MkdirAll(deviceFolder, 0o700), os.Symlink(deviceFolder, filepath.Join(fixture.config.BlockDevices, device)))
		if linkError != nil {
			test.Fatal(linkError)
		}
		if device != diskDevice {
			writeTestFile(test, filepath.Join(deviceFolder, "partition"), []byte("1\n"))
		}
	}
}

// open returns the folder of the fixture as a hub that starts now sees it.
func (fixture *folderFixture) open(test *testing.T) *Folder {
	test.Helper()
	writeTestFile(test, fixture.config.MountTable, []byte(strings.Join(fixture.mountLines, "\n")+"\n"))
	return NewFolder(fixture.config)
}

// lookAt returns what a look at the folder finds.
func lookAt(test *testing.T, folder *Folder) View {
	test.Helper()
	view, lookError := folder.Look(context.Background())
	if lookError != nil {
		test.Fatal(lookError)
	}
	return view
}

// AC-2: a look has the kind of the file system, and warns if the folder is on the file system
// of the hub's data or on another partition of the same disk, and in no other case.
func TestLookWarnsOnlyOfTheDataDisk(test *testing.T) {
	for _, testCase := range []struct {
		name string
		// dataDevice and backupDevice are the numbers of the devices.
		dataDevice, backupDevice string
		fileSystem               string
		// addDisks adds disks to sda (8:0 to 8:2) and sdb (8:16 and 8:17).
		addDisks  func(test *testing.T, fixture *folderFixture)
		wantsWarn bool
	}{
		{"the same file system", "8:1", "8:1", "ext4", nil, true},
		{"another partition of the same disk", "8:1", "8:2", "xfs", nil, true},
		{"the whole disk that has the partition", "8:1", "8:0", "ext4", nil, true},
		{"another disk", "8:1", "8:17", "vfat", nil, false},
		{"a partition of the same NVMe disk", "259:1", "259:2", "ext4", func(test *testing.T, fixture *folderFixture) {
			fixture.addDisk(test, "nvme0n1", "259:0", "259:1", "259:2")
		}, true},
		{"the same file system without a device", "0:45", "0:45", "btrfs", nil, true},
		{"another file system of Btrfs", "0:45", "0:46", "btrfs", nil, false},
		{"Btrfs beside a partition", "8:1", "0:46", "btrfs", nil, false},
		{"another volume of LVM", "254:0", "254:1", "ext4", func(test *testing.T, fixture *folderFixture) {
			fixture.addDisk(test, "dm-0", "254:0")
			fixture.addDisk(test, "dm-1", "254:1")
		}, false},
		{"NFS", "8:1", "0:50", "nfs4", nil, false},
		{"SMB", "8:1", "0:51", "cifs", nil, false},
		{"an unknown file system", "8:1", "0:52", "newfs", nil, false},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			fixture := newFolderFixture(test)
			fixture.addMount(testCase.dataDevice, fixture.config.DataDirectory, "ext4")
			fixture.addMount(testCase.backupDevice, fixture.config.Path, testCase.fileSystem)
			if testCase.addDisks != nil {
				testCase.addDisks(test, fixture)
			}
			view := lookAt(test, fixture.open(test))
			if view.State != StateUsable || view.FileSystem != testCase.fileSystem || view.IsOnDataDisk != testCase.wantsWarn {
				test.Errorf("the folder %s (%v), is on %q, and on the disk of the data: %t; want it usable, %q and %t",
					view.State, view.Reason, view.FileSystem, view.IsOnDataDisk, testCase.fileSystem, testCase.wantsWarn)
			}
		})
	}
}

// AC-2: a share that systemd mounts only when somebody uses it is seen as what it is, and not
// as the autofs in its place: the hub uses the folder before it reads the mount table.
func TestLookSeesAShareThatIsMountedOnUse(test *testing.T) {
	fixture := newFolderFixture(test)
	fixture.addMount("0:60", fixture.config.Path, "autofs")
	operationCount := 0
	fixture.config.BeforeOperation = func() {
		operationCount++
		if operationCount == 2 { // the first one has ended
			fixture.addMount("0:61", fixture.config.Path, "nfs4")
			writeTestFile(test, fixture.config.MountTable, []byte(strings.Join(fixture.mountLines, "\n")+"\n"))
		}
	}
	if view := lookAt(test, fixture.open(test)); view.State != StateUsable || view.FileSystem != "nfs4" {
		test.Errorf("the folder %s, and is on %q, want it usable and on nfs4", view.State, view.FileSystem)
	}
}

// AC-1: each state of a folder that can't be used is told apart, with a reason that names no
// path, and refuses a backup before it copies anything. The hub never creates the folder. AC-2:
// a folder that can only be read still has its free space and its backups.
func TestLookTellsTheStates(test *testing.T) {
	if os.Geteuid() == 0 {
		test.Skip("root can write everywhere")
	}
	changeMode := func(mode fs.FileMode) func(test *testing.T, fixture *folderFixture) {
		return func(test *testing.T, fixture *folderFixture) {
			if modeError := os.Chmod(fixture.config.Path, mode); modeError != nil {
				test.Fatal(modeError)
			}
			test.Cleanup(func() {
				if modeError := os.Chmod(fixture.config.Path, 0o700); modeError != nil { //nolint:gosec // G302: a folder
					test.Error(modeError)
				}
			})
		}
	}
	for _, testCase := range []struct {
		name       string
		change     func(test *testing.T, fixture *folderFixture)
		wantState  State
		wantReason error
	}{
		{"no setting", func(_ *testing.T, fixture *folderFixture) { fixture.config.Path = "" }, StateNotSetUp, nil},
		{"missing", func(_ *testing.T, fixture *folderFixture) {
			fixture.config.Path = filepath.Join(fixture.config.Path, "backups")
		}, StateMissing, nil},
		{"no right to write", changeMode(0o500), StateReadOnly, fs.ErrPermission},
		{"no right at all", changeMode(0), StateUnreadable, fs.ErrPermission},
		{"a file in its place", func(test *testing.T, fixture *folderFixture) {
			fixture.config.Path = filepath.Join(fixture.config.Path, "backups")
			writeTestFile(test, fixture.config.Path, nil)
		}, StateUnreadable, nil},
		{"a mount table of an unknown form", func(_ *testing.T, fixture *folderFixture) {
			fixture.mountLines = append(fixture.mountLines, "36 "+fixture.config.Path)
		}, StateUnreadable, nil},
		{"a mount table without the folder", func(_ *testing.T, fixture *folderFixture) {
			fixture.mountLines = fixture.mountLines[1:2]
		}, StateUnreadable, nil},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			fixture := newFolderFixture(test)
			name := addForgery(test, fixture.config.Path, newForgery(vaulttest.Open(test, nil)), testTime)
			testCase.change(test, fixture)
			folder := fixture.open(test)
			view := lookAt(test, folder)
			if view.State != testCase.wantState || !errors.Is(view.Reason, testCase.wantReason) && testCase.wantReason != nil {
				test.Errorf("the folder %s because of %v, want %s and %v", view.State, view.Reason, testCase.wantState, testCase.wantReason)
			}
			checkNoPath(test, view.Reason)
			if canRead := view.State == StateReadOnly; len(view.Listing.Backups) == 1 != canRead || view.HasFreeSize != canRead || view.FileSystem == "ext4" != canRead {
				test.Errorf("the look has %+v, want its backup, free space and file system: %t", view, canRead)
			}
			if view.Listing.Backups == nil || view.Listing.Unreadable == nil {
				test.Error("the list has nil in it, which JSON would show as null")
			}

			// Without a vault, which copying would need.
			_, backupError := folder.Backup(context.Background(), Config{DataDirectory: fixture.config.DataDirectory}, false)
			if !errors.Is(backupError, ErrUnusable) || !strings.Contains(fmt.Sprint(backupError), string(testCase.wantState)) {
				test.Errorf("the error of a backup is %v, want one of a folder that %s", backupError, testCase.wantState)
			}
			checkNoPath(test, backupError)
			_, readError := folder.Read(context.Background(), name, test.TempDir(), vaulttest.Open(test, nil))
			if testCase.wantState == StateReadOnly && !errors.Is(readError, ErrOtherKey) || testCase.wantState != StateReadOnly && !errors.Is(readError, ErrUnusable) {
				test.Errorf("the error of reading a backup is %v, want it to be read only if the folder can be", readError)
			}
			if _, inspectError := os.Stat(fixture.config.Path); testCase.wantState == StateMissing && !errors.Is(inspectError, fs.ErrNotExist) {
				test.Errorf("the hub has created the missing folder (%v)", inspectError)
			}
		})
	}
}

// AC-1: in the hub's container, a folder is only set up if something of the machine is mounted
// for it. Outside, the setting is enough.
func TestLookInTheContainerNeedsAMount(test *testing.T) {
	fixture := newFolderFixture(test)
	mountPoint := filepath.Join(fixture.config.Path, "mounted")
	if createError := os.Mkdir(mountPoint, 0o700); createError != nil {
		test.Fatal(createError)
	}
	fixture.config.Path = filepath.Join(mountPoint, "backups")
	for _, testCase := range []struct {
		isInContainer bool
		hasMount      bool
		hasFolder     bool
		wantState     State
	}{
		{true, false, false, StateNotSetUp},
		{true, true, false, StateMissing},
		{true, true, true, StateUsable},
		{true, false, true, StateNotSetUp},
		{false, false, true, StateUsable},
	} {
		fixture.config.InContainer = testCase.isInContainer
		fixture.mountLines = nil
		fixture.addMount("0:80", "/", "overlay")
		if testCase.hasMount {
			fixture.addMount("8:17", mountPoint, "ext4")
		}
		folderError := os.RemoveAll(fixture.config.Path)
		if testCase.hasFolder {
			folderError = os.MkdirAll(fixture.config.Path, 0o700)
		}
		if folderError != nil {
			test.Fatal(folderError)
		}
		if view := lookAt(test, fixture.open(test)); view.State != testCase.wantState {
			test.Errorf("%+v: the folder is %q (%v)", testCase, view.State, view.Reason)
		}
	}
}

// AC-2: the free space is what the file system says. Some don't say how large they are: /proc
// is one that every machine has.
func TestFreeSpaceOfAFileSystem(test *testing.T) {
	fixture := newFolderFixture(test)
	output, listError := exec.CommandContext(test.Context(), "df", "--output=avail", "--block-size=1", fixture.config.Path).Output() //nolint:gosec // G204: the path is the test's own.
	if listError != nil {
		test.Fatal(listError)
	}
	_, line, _ := strings.Cut(string(output), "\n")
	wantSize, parseError := strconv.ParseInt(strings.TrimSpace(line), 10, 64)
	if parseError != nil {
		test.Fatal(parseError)
	}
	// Others write to the disk meanwhile.
	if view := lookAt(test, fixture.open(test)); !view.HasFreeSize || view.FreeSize < wantSize/2 || view.FreeSize > wantSize*2 {
		test.Errorf("the free space is %d, and known: %t, want about %d", view.FreeSize, view.HasFreeSize, wantSize)
	}
	freeSize, isKnown, measureError := measureFreeSpace("/proc")
	if measureError != nil || isKnown || freeSize != 0 {
		test.Errorf("the free space of /proc is %d, and known: %t (%v), want it unknown", freeSize, isKnown, measureError)
	}
	if spaceError := checkFreeSpace("/proc", 1, spareSpace); spaceError != nil {
		test.Errorf("a file system that doesn't say its size refuses a backup: %v", spaceError)
	}
}

// AC-1: a folder that comes back, in whatever way it was gone, is used again without a restart.
func TestLookSeesAFolderThatComesBack(test *testing.T) {
	fixture := newFolderFixture(test)
	folder := fixture.open(test)
	addForgery(test, fixture.config.Path, newForgery(vaulttest.Open(test, nil)), testTime)
	otherPath := filepath.Join(test.TempDir(), "elsewhere")
	moves := [][2]string{{fixture.config.Path, otherPath}, {otherPath, fixture.config.Path}}
	states := make([]State, 0, 1+len(moves))
	states = append(states, lookAt(test, folder).State)
	for _, move := range moves {
		if renameError := os.Rename(move[0], move[1]); renameError != nil {
			test.Fatal(renameError)
		}
		states = append(states, lookAt(test, folder).State)
	}
	if want := []State{StateUsable, StateMissing, StateUsable}; !slices.Equal(states, want) || len(lookAt(test, folder).Listing.Backups) != 1 {
		test.Errorf("the states are %q, want %q with the backup", states, want)
	}
}

// CheckRestorable takes any manifest, also one that no backup can have: the main database decides
// wherever it is, and without databases there is nothing newer.
func TestCheckRestorableOfAnyManifest(test *testing.T) {
	keyID := vaulttest.Open(test, nil).MasterKeyID()
	newerMain, newerHistory := Database{Name: mainDatabaseName, SchemaVersion: 1000}, Database{Name: metricsDatabaseName, SchemaVersion: 1000}
	for _, testCase := range []struct {
		name      string
		databases []Database
		wantError error
	}{
		{"no databases", nil, nil},
		{"no main database", []Database{newerHistory}, nil},
		{"the main database last", []Database{newerHistory, newerMain}, ErrNewer},
	} {
		file := File{Manifest: Manifest{FormatVersion: 1, HubVersion: "v0.1.0", MasterKeyID: keyID, Databases: testCase.databases}}
		if checkError := file.CheckRestorable(keyID); !errors.Is(checkError, testCase.wantError) {
			test.Errorf("%s: the error is %v, want %v", testCase.name, checkError, testCase.wantError)
		}
	}
}

// AC-8, spec decision "Backups that can't be restored here": what the list and Inspect tell of a
// backup says whether it can be restored with a key, in the words of Read. It has its size, and
// whether the history is in it, which can't be told of a newer format.
func TestCheckRestorable(test *testing.T) {
	keyVault := vaulttest.Open(test, nil)
	ownKeyID, otherKeyID := keyVault.MasterKeyID(), vaulttest.Open(test, nil).MasterKeyID()
	for _, testCase := range []struct {
		name        string
		change      func(forged *forgery)
		keyID       string
		wantHistory bool
		wantError   error
	}{
		{"the hub's own", nil, ownKeyID, true, nil},
		{"without the history", func(forged *forgery) {
			forged.manifest.Databases, forged.databases = forged.manifest.Databases[:2], forged.databases[:2]
		}, ownKeyID, false, nil},
		{"another key", nil, otherKeyID, true, ErrOtherKey},
		{"no key", nil, "", true, ErrOtherKey},
		{"incomplete, whatever the key", func(forged *forgery) {
			forged.changeWhole = func(content []byte) []byte { return content[:len(content)-1] }
		}, otherKeyID, true, ErrDamaged},
		{"a newer format, whatever else", func(forged *forgery) { forged.manifest.FormatVersion = 2 }, otherKeyID, false, ErrNewer},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			fixture, forged := newFolderFixture(test), newForgery(keyVault)
			if testCase.change != nil {
				testCase.change(forged)
			}
			content := forged.content(test)
			writeTestFile(test, filepath.Join(fixture.config.Path, testName), content)
			folder := fixture.open(test)
			inspectedFile, inspectError := folder.Inspect(context.Background(), testName)
			if inspectError != nil {
				test.Fatal(inspectError)
			}
			for _, file := range append(lookAt(test, folder).Listing.Backups, inspectedFile) {
				if checkError := file.CheckRestorable(testCase.keyID); !errors.Is(checkError, testCase.wantError) {
					test.Errorf("the error is %v, want %v", checkError, testCase.wantError)
				}
				if file.Name != testName || file.Size != int64(len(content)) || file.Manifest.HasHistory() != testCase.wantHistory {
					test.Errorf("the backup is %s with %d bytes and the history: %t, want %s, %d and %t",
						file.Name, file.Size, file.Manifest.HasHistory(), testName, len(content), testCase.wantHistory)
				}
			}
		})
	}
	folder := newFolderFixture(test).open(test)
	for _, name := range []string{testName, "../" + testName, "", "elohim-master-key-v1:pasted"} {
		if _, inspectError := folder.Inspect(context.Background(), name); !errors.Is(inspectError, fs.ErrNotExist) || strings.Contains(inspectError.Error(), "pasted") {
			test.Errorf("a missing backup gives %v, want fs.ErrNotExist without the name", inspectError)
		}
	}
}
