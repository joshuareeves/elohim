package backup

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// measureFreeSpace returns how many bytes the hub's user can still write to the disk with
// folder. isKnown is false for a file system that doesn't say how large it is, as some for
// remote storage don't.
func measureFreeSpace(folder string) (freeSize int64, isKnown bool, measureError error) {
	var fileSystem unix.Statfs_t
	if fileSystemError := unix.Statfs(folder, &fileSystem); fileSystemError != nil {
		return 0, false, fileSystemError
	}
	if fileSystem.Blocks == 0 || fileSystem.Frsize < 1 {
		return 0, false, nil
	}
	fragmentSize := uint64(fileSystem.Frsize)
	// A remote file system may claim more bytes than fit a number.
	if fileSystem.Bavail > math.MaxInt64/fragmentSize {
		return math.MaxInt64, true, nil
	}
	return int64(fileSystem.Bavail * fragmentSize), true, nil //nolint:gosec // G115: checked above
}

// checkFreeSpace returns an error if the disk with folder has too little space for
// contentSize bytes and spareSize more, which are to stay free. A file system that doesn't
// say how large it is passes: writing to it shows whether there's enough.
func checkFreeSpace(folder string, contentSize, spareSize int64) error {
	freeSize, isKnown, measureError := measureFreeSpace(folder)
	if measureError != nil {
		return fmt.Errorf("reading the free space: %w", measureError)
	}
	neededSize := contentSize + spareSize
	if !isKnown || freeSize > neededSize {
		return nil
	}
	sizes := fmt.Sprintf("%d MiB are free, and %d MiB are needed", freeSize>>20, neededSize>>20+1)
	if spareSize > 0 {
		sizes = fmt.Sprintf("%s, which includes %d MiB that have to stay free", sizes, spareSize>>20)
	}
	return fmt.Errorf("%w: %s", unix.ENOSPC, sizes)
}

// checkWritable returns an error unless the hub may create files in folder. It writes
// nothing. A share may allow it here and refuse it later.
func checkWritable(folder string) error {
	return unix.Access(folder, unix.W_OK|unix.X_OK)
}

// errNotOrdinary is for a link, a folder, a pipe or the like with the name of a backup.
var errNotOrdinary = fmt.Errorf("%w: it isn't an ordinary file", ErrDamaged)

// openOrdinaryFile opens the file at path for reading. It doesn't follow a symbolic link
// and doesn't wait for the other end of a pipe, both of which somebody may have put
// there. The error wraps ErrDamaged for anything but an ordinary file, and doesn't name
// path.
func (use *folderUse) openOrdinaryFile(path string) (*pathlessFile, error) {
	file := &pathlessFile{use: use}
	openError := use.run(func() (operationError error) {
		file.file, operationError = os.OpenFile(filepath.Clean(path), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		return operationError
	})
	if errors.Is(openError, unix.ELOOP) || errors.Is(openError, unix.ENXIO) { // a link, or a socket
		return nil, errNotOrdinary
	}
	if openError != nil {
		return nil, openError
	}
	details, inspectError := file.Inspect()
	if inspectError != nil {
		return nil, errors.Join(inspectError, file.Close())
	}
	if !details.Mode().IsRegular() {
		return nil, errors.Join(errNotOrdinary, file.Close())
	}
	return file, nil
}
