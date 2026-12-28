package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"elohim/internal/hub/mounts"
	"elohim/internal/hub/vault"
)

const (
	// lookLimit is the longest that anybody waits for a look at the folder.
	lookLimit = 3 * time.Second
	// answerLimit is how long the folder may take for one file operation before a look that
	// goes on after lookLimit counts as unanswered. A shorter pause means that the folder
	// answers, but has much to list.
	answerLimit = 2 * time.Second
)

// ErrUnusable is for a backup, or the reading of one, that is refused because of the state
// of the folder, wrapped with that.
var ErrUnusable = errors.New("the folder of the backups can't be used")

// FolderConfig is what NewFolder needs of the hub.
type FolderConfig struct {
	// Path is the absolute path of the folder with the backups, or empty if none is set up.
	Path string
	// DataDirectory is the hub's data folder.
	DataDirectory string
	// InContainer is whether the hub runs in the container of its image. There no folder is
	// set up, whatever Path says, as long as nothing of the machine is mounted for it.
	InContainer bool
	// MountTable is the file that says what is mounted: Linux's outside tests.
	MountTable string
	// BlockDevices is the folder in which Linux has a link for each disk and partition,
	// named after its device number: /sys/dev/block outside tests.
	BlockDevices string
	// BeforeOperation is for tests: it's called before each file operation on the folder, and
	// stands in for a share that hangs by not returning. It is nil in the hub.
	BeforeOperation func()
}

// Folder is the folder that the user has chosen for the backups, which can be on a share
// that hangs. All that the hub does there goes through it, so that nothing waits for such a
// share for long. It has to live as long as the hub's process, also when the hub starts
// again within it: it knows which file operations still hang.
//
// Its methods can be called at the same time.
type Folder struct {
	config FolderConfig

	// mutex guards the fields below, and look.view.
	mutex sync.Mutex
	// currentUse is the backup, or the reading or deleting of one, that is under way.
	currentUse *folderUse
	// isStuck is whether currentUse was given up.
	isStuck bool
	// currentLook is the look that is under way.
	currentLook *look
	// lastListing is what the last look that got to the end has found.
	lastListing Listing
}

// NewFolder returns the folder of the backups. It doesn't touch it. Call it once in the
// life of a process.
func NewFolder(config FolderConfig) *Folder {
	if config.BeforeOperation == nil {
		config.BeforeOperation = func() {}
	}
	return &Folder{config: config, lastListing: emptyListing()}
}

func emptyListing() Listing {
	return Listing{Backups: []File{}, Unreadable: []UnreadableFile{}}
}

// State is what the hub can do with the folder of the backups.
type State string

// The states. Backups can be read in StateReadOnly and StateUsable, and made in the latter.
const (
	// StateNotSetUp is without a setting for the folder and, in the hub's container, without
	// anything of the machine mounted for it.
	StateNotSetUp State = "not set up"
	// StateMissing is for a folder that isn't there. The hub never creates it: while a share
	// isn't mounted, that would be on the machine's own disk.
	StateMissing State = "missing"
	// StateUnanswered is for a folder on a share, or a disk, that doesn't answer in time.
	StateUnanswered State = "doesn't answer"
	// StateUnreadable is for a folder that is there, but that the hub can't look into.
	StateUnreadable State = "can't be read"
	// StateReadOnly is for a folder that the hub can only read.
	StateReadOnly State = "can only be read"
	// StateUsable is for a folder that the hub can also write to, as far as can be told
	// without writing a file.
	StateUsable State = "usable"
)

// View is what a look at the folder has found.
type View struct {
	State State
	// Reason is why State is StateUnreadable or StateReadOnly, and nil otherwise. It wraps
	// fs.ErrPermission if the folder doesn't let the hub's user in.
	Reason error

	// The fields up to Listing are only set in StateReadOnly and StateUsable.

	// FileSystem is Linux's name for the kind of the file system, such as ext4 or nfs4.
	FileSystem string
	// FreeSize is how many bytes the hub can still write there. HasFreeSize is false if the
	// file system doesn't say.
	FreeSize    int64
	HasFreeSize bool
	// IsOnDataDisk is whether the folder is certain to be on the file system of the hub's
	// data or on another partition of the same disk. If it's false, that can still be so.
	IsOnDataDisk bool
	// Listing has the backups. Others who asked at the same time have the same slices, so
	// nobody may change them.
	Listing Listing
	// IsListingOld is whether Listing is that of an earlier look, or empty if there was none,
	// because this one has much to read. A later one has the new list.
	IsListingOld bool

	// IsStuck is whether a backup, or the reading or deleting of one, was given up and its file
	// operation still hangs. As long as it does, Backup and Read return ErrInUse, whatever
	// State is.
	IsStuck bool
}

// look is one look at the folder. Everybody who asks while it goes on gets what it finds.
type look struct {
	use *folderUse
	// view is what it has found so far. Its State is empty until that is known.
	view View
	// ended is closed when it has ended.
	ended chan struct{}
}

// Look returns the state of the folder and the backups in it. It takes at most lookLimit,
// also on a share that hangs. Call it only when somebody wants to know: it can wake up the
// disk that the folder is on. It writes nothing. The only error is that of ctx.
func (folder *Folder) Look(ctx context.Context) (View, error) {
	if folder.config.Path == "" {
		return View{State: StateNotSetUp, Listing: emptyListing()}, nil
	}
	joinedLook := folder.joinLook(ctx)
	timer := time.NewTimer(lookLimit)
	defer timer.Stop()
	select {
	case <-joinedLook.ended:
	case <-timer.C:
	case <-ctx.Done():
		return View{}, fmt.Errorf("looking at the folder of the backups: %w", ctx.Err())
	}
	return folder.viewOf(joinedLook), nil
}

// joinLook returns the look that is under way, or a new one. There is never more than one, so
// that asking again and again doesn't pile up looks at a share that hangs.
//
// Its goroutine is one of those for which docs/specs/m2/backup.md makes an exception to
// docs/standards/quality.md §7 (runApart): nothing can end it while the share hangs, so nobody
// waits for it, the hub's stop neither. It isn't cancelled with ctx, since others may have
// joined it.
func (folder *Folder) joinLook(ctx context.Context) *look {
	folder.mutex.Lock()
	defer folder.mutex.Unlock()
	if folder.currentLook == nil {
		newLook := &look{use: newFolderUse(folder.config.Path, folder.config.BeforeOperation), ended: make(chan struct{})}
		folder.currentLook = newLook
		go folder.runLook(context.WithoutCancel(ctx), newLook)
	}
	return folder.currentLook
}

// viewOf returns what running, which has ended or gone on for lookLimit, has found.
func (folder *Folder) viewOf(running *look) View {
	folder.mutex.Lock()
	defer folder.mutex.Unlock()
	view := running.view
	if folder.currentLook == running {
		if view.State == "" || running.use.silence() >= answerLimit {
			view = View{State: StateUnanswered, Listing: emptyListing()}
		} else {
			view.Listing, view.IsListingOld = folder.lastListing, true
		}
	}
	view.IsStuck = folder.isStuck
	return view
}

// runLook looks at the folder: first at its state, so that whoever waits has that when there
// is much to list.
func (folder *Folder) runLook(ctx context.Context, running *look) {
	view := folder.inspect(running.use)
	if view.State == StateReadOnly || view.State == StateUsable {
		folder.mutex.Lock()
		running.view = view
		folder.mutex.Unlock()
		listing, listError := running.use.list(ctx)
		if listError != nil {
			view = View{State: StateUnreadable, Reason: listError}
		} else {
			view.Listing = listing
		}
	}
	if view.State != StateReadOnly && view.State != StateUsable {
		view.Listing = emptyListing()
	}

	folder.mutex.Lock()
	defer folder.mutex.Unlock()
	running.view, folder.lastListing, folder.currentLook = view, view.Listing, nil
	close(running.ended)
}

// inspect returns everything of a View but the backups.
func (folder *Folder) inspect(use *folderUse) View {
	// Before the mount table is read, since this has systemd mount a share that it only
	// mounts when somebody uses it.
	openedFolder, openError := use.openFile(use.folder)
	if openError == nil {
		openError = openedFolder.Close()
	}
	mountedFileSystems, tableError := folder.readMountTable()
	if tableError != nil {
		return View{State: StateUnreadable, Reason: tableError}
	}
	holder, holderError := use.findMount(mountedFileSystems)
	switch {
	case holderError == nil && folder.config.InContainer && holder.IsInContainer():
		return View{State: StateNotSetUp}
	case errors.Is(openError, fs.ErrNotExist):
		return View{State: StateMissing}
	case openError != nil:
		return View{State: StateUnreadable, Reason: fmt.Errorf("opening it: %w", openError)}
	case holderError != nil:
		return View{State: StateUnreadable, Reason: holderError}
	}

	view := View{State: StateUsable, FileSystem: holder.FileSystem, IsOnDataDisk: folder.isOnDataDisk(mountedFileSystems, holder)}
	measureError := use.run(func() (operationError error) {
		view.FreeSize, view.HasFreeSize, operationError = measureFreeSpace(use.folder)
		return operationError
	})
	if measureError != nil {
		return View{State: StateUnreadable, Reason: fmt.Errorf("reading its free space: %w", measureError)}
	}
	if accessError := use.run(func() error { return checkWritable(use.folder) }); accessError != nil {
		view.State, view.Reason = StateReadOnly, fmt.Errorf("asking whether the hub can write to it: %w", accessError)
	}
	return view
}

// isSetUp reports whether there is a folder at all: in the hub's container, something of the
// machine has to be mounted for it (StateNotSetUp).
func (folder *Folder) isSetUp(use *folderUse) (bool, error) {
	if !folder.config.InContainer {
		return true, nil
	}
	mountedFileSystems, tableError := folder.readMountTable()
	if tableError != nil {
		return false, tableError
	}
	holder, holderError := use.findMount(mountedFileSystems)
	return holderError == nil && !holder.IsInContainer(), holderError
}

// findMount returns the mount that use's folder lies on. Its error names no path.
func (use *folderUse) findMount(mountedFileSystems []mounts.Mount) (holder mounts.Mount, holderError error) {
	holderError = use.run(func() (operationError error) {
		holder, _, operationError = mounts.Holding(mountedFileSystems, use.folder)
		return operationError
	})
	if holderError != nil {
		// Without holderError, which names the path.
		return mounts.Mount{}, errors.New("couldn't find out from Linux's mount table what is mounted for the folder of the backups")
	}
	return holder, nil
}

func (folder *Folder) readMountTable() ([]mounts.Mount, error) {
	mountTable, readError := os.ReadFile(folder.config.MountTable)
	if readError != nil {
		return nil, fmt.Errorf("reading what is mounted on the hub's machine: %w", WithoutPath(readError))
	}
	mountedFileSystems, parseError := mounts.Parse(string(mountTable))
	if parseError != nil {
		// Without parseError, which has a line of the table, with paths in it.
		return nil, errors.New("reading what is mounted on the hub's machine: Linux's mount table has a form that the hub doesn't know")
	}
	return mountedFileSystems, nil
}

// isOnDataDisk reports whether backupMount is certain to be on the file system that the hub's
// data is on, or on another partition of the same disk.
func (folder *Folder) isOnDataDisk(mountedFileSystems []mounts.Mount, backupMount mounts.Mount) bool {
	dataMount, _, holderError := mounts.Holding(mountedFileSystems, folder.config.DataDirectory)
	if holderError != nil {
		return false // it isn't certain
	}
	if dataMount.Device == backupMount.Device {
		return true
	}
	dataDisk, isDataDiskKnown := folder.diskOf(dataMount.Device)
	backupDisk, isBackupDiskKnown := folder.diskOf(backupMount.Device)
	return isDataDiskKnown && isBackupDiskKnown && dataDisk == backupDisk
}

// diskOf returns the folder in which Linux describes the disk with this device number, or
// the disk that the partition with this number is a part of. isKnown is false for what is
// neither, such as a share, a pool of ZFS or a file system of Btrfs. A volume of LVM and an
// array of RAID count as disks of their own.
func (folder *Folder) diskOf(device string) (disk string, isKnown bool) {
	devicePath, resolveError := filepath.EvalSymlinks(filepath.Join(folder.config.BlockDevices, device))
	if resolveError != nil {
		return "", false
	}
	// Only a partition has this file, and its folder is in that of its disk.
	if _, inspectError := os.Stat(filepath.Join(devicePath, "partition")); inspectError == nil {
		return filepath.Dir(devicePath), true
	}
	return devicePath, true
}

// checkUsable looks at the folder and returns an error that wraps ErrUnusable unless backups
// can be read there or, with needsWriting, made.
func (folder *Folder) checkUsable(ctx context.Context, needsWriting bool) error {
	view, lookError := folder.Look(ctx)
	if lookError != nil {
		return lookError
	}
	switch {
	case view.State == StateUsable, view.State == StateReadOnly && !needsWriting:
		return nil
	case view.Reason != nil:
		return fmt.Errorf("%w: it %s: %w", ErrUnusable, view.State, view.Reason)
	case view.State == StateNotSetUp || view.State == StateMissing:
		return fmt.Errorf("%w: it is %s", ErrUnusable, view.State)
	}
	return fmt.Errorf("%w: it %s", ErrUnusable, view.State)
}

// CheckWritable returns the error with which Backup would refuse at once: one that wraps ErrInUse or
// ErrUnusable, or that of ctx. It takes as long as Look. Call it before a backup is begun in the
// background, so that whoever has asked for it learns why there will be none.
func (folder *Folder) CheckWritable(ctx context.Context) error {
	folder.mutex.Lock()
	isInUse := folder.currentUse != nil
	folder.mutex.Unlock()
	if isInUse {
		return ErrInUse
	}
	return folder.checkUsable(ctx, true)
}

// Backup makes a backup of the hub in the folder and returns it. config is about the hub that
// runs at the moment, and has the data folder of FolderConfig. The hub can be in use.
//
// It can take minutes, so call it in the background, and wait for it before the hub closes
// its databases: it ends soon after ctx, on a share that hangs too. It returns an error that
// wraps ErrInUse or ErrUnusable before it does anything, and ErrUnanswered once the folder
// hasn't answered for progressLimit. No error names a path or a backup. After any error there
// is nothing in the folder that looks like a backup, but a partial file can be left, which
// the next start deletes (DeletePartialFiles). The one exception is a share that hangs right
// when the complete backup gets its name: it can have that name until the share answers and
// Backup's work, which goes on, deletes it. It stays, whole, if the hub's process ends before.
func (folder *Folder) Backup(ctx context.Context, config Config, includesHistory bool) (File, error) {
	use, useError := folder.beginUse()
	if useError != nil {
		return File{}, useError
	}
	copies, copyError := folder.prepareCopies(ctx, config, includesHistory)
	if copyError != nil {
		folder.endUse()
		return File{}, copyError
	}
	var file File
	writeError := folder.runApart(ctx, use, func(workContext context.Context) (workError error) {
		file, workError = copies.write(workContext, use)
		return workError
	})
	if writeError != nil {
		// Not with file, which work that was given up may still write to.
		return File{}, fmt.Errorf("writing the backup: %w", writeError)
	}
	return file, nil
}

// prepareCopies makes the copies for a backup if the folder can take it.
func (folder *Folder) prepareCopies(ctx context.Context, config Config, includesHistory bool) (*databaseCopies, error) {
	if stateError := folder.checkUsable(ctx, true); stateError != nil {
		return nil, stateError
	}
	return makeCopies(ctx, config, includesHistory)
}

// Inspect returns the backup called name as Look lists it, and also one that is older than those
// that Look goes into. It says nothing about the seal, which Read checks. Call it to find out which
// master key a backup needs. The errors are those of Read, but for ErrOtherKey and ErrNewer:
// File.CheckRestorable returns these.
func (folder *Folder) Inspect(ctx context.Context, name string) (File, error) {
	if !IsFileName(name) {
		return File{}, errNoFileName
	}
	use, useError := folder.beginUse()
	if useError != nil {
		return File{}, useError
	}
	if stateError := folder.checkUsable(ctx, false); stateError != nil {
		folder.endUse()
		return File{}, stateError
	}
	var file File
	inspectError := folder.runApart(ctx, use, func(context.Context) (workError error) {
		file, workError = use.inspectFile(name)
		return workError
	})
	if inspectError != nil {
		// Not with file, which work that was given up may still write to.
		return File{}, inspectError
	}
	return file, nil
}

// Read reads the backup called name, writes its databases into destination under their own
// names, and returns its manifest. The databases are only to be used once Read has returned
// them: until then they may be anybody's. destination is a folder on the hub's own disk that
// nobody but the hub can write to, without files of these names.
//
// It refuses a backup with an error that wraps ErrDamaged, ErrOtherKey or ErrNewer, and
// returns one that wraps fs.ErrNotExist if there is none of this name. It returns ErrInUse,
// ErrUnusable and ErrUnanswered as Backup does. No error repeats the name or a path. Before it
// writes anything it checks that destination's disk has the space. After any error, also one
// from ctx, nothing that it wrote is left, but after ErrUnanswered or the end of ctx only as
// soon as the folder answers again. What it wrote is deleted by name then, so use another
// destination for whatever comes next.
func (folder *Folder) Read(ctx context.Context, name, destination string, keyVault *vault.Vault) (Manifest, error) {
	use, useError := folder.beginUse()
	if useError != nil {
		return Manifest{}, useError
	}
	if stateError := folder.checkUsable(ctx, false); stateError != nil {
		folder.endUse()
		return Manifest{}, stateError
	}
	var manifest Manifest
	readError := folder.runApart(ctx, use, func(workContext context.Context) (workError error) {
		manifest, workError = use.read(workContext, name, destination, keyVault)
		return workError
	})
	if readError != nil {
		// Not with manifest, which work that was given up may still write to.
		return Manifest{}, readError
	}
	return manifest, nil
}
