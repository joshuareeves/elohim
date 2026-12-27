package restore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"elohim/internal/hub/backup"
)

// tryLock locks file without waiting, or returns errLocked. The lock belongs to the open file:
// it ends when that is closed, also by the end of the process, and it holds against another open
// file of the same process too.
func tryLock(file *os.File, isShared bool) error {
	lockType := unix.LOCK_EX
	if isShared {
		lockType = unix.LOCK_SH
	}
	for {
		lockError := unix.Flock(int(file.Fd()), lockType|unix.LOCK_NB) //nolint:gosec // G115: a file descriptor fits
		switch {
		case errors.Is(lockError, unix.EINTR):
			// A signal came in between, which says nothing about the lock: ask again.
		case errors.Is(lockError, unix.EWOULDBLOCK):
			return errLocked
		default:
			return lockError
		}
	}
}

// isOpenInSQLite reports whether any program has the database at path open. It goes by the lock
// that SQLite holds on a database with a write-ahead log for as long as it's open, and doesn't
// read the file, which may be damaged. No lock that is taken with flock shows here, and neither
// does the reverse.
func isOpenInSQLite(path string) (isOpen bool, checkError error) {
	file, openError := os.Open(filepath.Clean(path))
	if errors.Is(openError, fs.ErrNotExist) {
		return false, nil
	}
	if openError != nil {
		return false, fmt.Errorf("checking whether a program has %s open: %w", filepath.Base(path), backup.WithoutPath(openError))
	}
	defer func() { _ = file.Close() }() // it was only looked at
	// Whether a lock on the whole file could be had. The answer is the first one in its way.
	lock := unix.Flock_t{Type: unix.F_WRLCK}
	if lockError := unix.FcntlFlock(file.Fd(), unix.F_OFD_GETLK, &lock); lockError != nil {
		return false, fmt.Errorf("checking whether a program has %s open: %w", filepath.Base(path), lockError)
	}
	return lock.Type != unix.F_UNLCK, nil
}

// isMounted reports whether path is itself what something is mounted on, as a Docker secret is.
// Such a file or folder can't be renamed. It's false if Linux doesn't say, which it does since
// version 5.8.
func isMounted(path string) (bool, error) {
	var details unix.Statx_t
	inspectError := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, 0, &details)
	if inspectError != nil && !errors.Is(inspectError, unix.ENOENT) {
		return false, fmt.Errorf("checking whether %s is mounted: %w", filepath.Base(path), inspectError)
	}
	return details.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0, nil
}
