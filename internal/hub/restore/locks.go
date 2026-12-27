package restore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"elohim/internal/hub/backup"
)

// There are two locks, both of the kind that Linux gives back when a process ends, however it
// does:
//
//   - The one on lockName tells that a hub, or a restore, works with the data folder. It's held
//     for as long as that does (HubData).
//   - The one on the data folder itself is for the short time in which the databases are opened
//     and changed by a command beside the hub, or moved by a swap. Any number of commands can
//     have it together (LockForCommand), a swap has it alone. It needs no file, so that a command
//     which root runs leaves none that the hub can't open.

// lockName is the file in the data folder that a running hub has locked. It's empty and stays
// there: deleting it would let two hubs lock a file each.
const lockName = "hub.lock"

const (
	// lockLimit is how long somebody waits for a lock: long enough for a hub that is just
	// stopping, or for a command.
	lockLimit = 5 * time.Second
	// lockInterval is how often they try in that time.
	lockInterval = 100 * time.Millisecond
)

var (
	// ErrInUse is for a data folder that a hub or a restore is working with.
	ErrInUse = errors.New("a hub is running with this data folder, or a restore is under way in it")
	// errLocked is returned by tryLock for a lock that somebody else has.
	errLocked = errors.New("somebody else has the lock")
)

// lockHubData locks lockName in dataDirectory, and returns the open file that has the lock. It
// creates the file if it's missing.
func lockHubData(ctx context.Context, dataDirectory string) (*os.File, error) {
	lockFile, openError := os.OpenFile(filepath.Join(filepath.Clean(dataDirectory), lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if openError != nil {
		return nil, fmt.Errorf("opening %s in the data folder: %w", lockName, backup.WithoutPath(openError))
	}
	if lockError := waitForLock(ctx, lockFile, false, ErrInUse); lockError != nil {
		return nil, errors.Join(lockError, lockFile.Close())
	}
	return lockFile, nil
}

// lockDatabases locks the data folder itself, alone or shared with others. It waits for a few
// seconds, and then returns an error that wraps inUseError.
func lockDatabases(ctx context.Context, dataDirectory string, isShared bool, inUseError error) (unlock func(), lockError error) {
	folder, openError := os.Open(filepath.Clean(dataDirectory))
	if openError != nil {
		return nil, fmt.Errorf("opening the data folder: %w", backup.WithoutPath(openError))
	}
	if waitError := waitForLock(ctx, folder, isShared, inUseError); waitError != nil {
		return nil, errors.Join(waitError, folder.Close())
	}
	// Closing it gives the lock back. Nothing was written to it that a failure could lose.
	return func() { _ = folder.Close() }, nil
}

// waitForLock locks file. Once lockLimit is over, it returns inUseError.
func waitForLock(ctx context.Context, file *os.File, isShared bool, inUseError error) error {
	deadline := time.Now().Add(lockLimit)
	for {
		lockError := tryLock(file, isShared)
		if lockError == nil {
			return nil
		}
		if !errors.Is(lockError, errLocked) {
			return fmt.Errorf("locking the data folder: %w", lockError)
		}
		if !time.Now().Before(deadline) {
			return inUseError
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for the lock on the data folder: %w", ctx.Err())
		case <-time.After(lockInterval):
		}
	}
}

// LockForCommand lets a command work with the hub's databases, also while the hub runs. Call it
// before opening one, and unlock after closing the last: until then no restore moves them. It
// returns an error if a restore is moving them, or was interrupted while it did.
func LockForCommand(ctx context.Context, dataDirectory string) (unlock func(), lockError error) {
	unlock, lockError = lockDatabases(ctx, dataDirectory, true, errors.New("a restore is under way in the hub's data folder; try again when it has ended"))
	if lockError != nil {
		return nil, lockError
	}
	isUnfinished, inspectError := IsUnfinished(dataDirectory)
	if inspectError == nil && isUnfinished {
		inspectError = errors.New("a restore of the hub's data was interrupted; start the hub, which finishes it, and try again")
	}
	if inspectError != nil {
		unlock()
		return nil, inspectError
	}
	return unlock, nil
}

// lockForMoving locks the databases for a swap, and returns an error if any program has one of
// them open. That can only be one that takes no lock, such as a hub of version 0.1.0-alpha.1:
// moving its databases away would have it go on writing to them.
//
// This process may not have any of them open either. The check would end the locks that SQLite
// holds on them, as closing any file does for the same file.
func (data *HubData) lockForMoving(ctx context.Context) (unlock func(), lockError error) {
	unlock, lockError = lockDatabases(ctx, data.config.DataDirectory, false, errors.New("another elohim-hub command is working with the hub's databases; try again when it has ended"))
	if lockError != nil {
		return nil, lockError
	}
	for _, name := range databaseNames {
		isOpen, inspectError := isOpenInSQLite(data.dataPath(name))
		if inspectError == nil && isOpen {
			inspectError = fmt.Errorf("%w: a program has %s open", ErrInUse, name)
		}
		if inspectError != nil {
			unlock()
			return nil, inspectError
		}
	}
	return unlock, nil
}
