package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// checkFreeSpace returns an error if the disk with folder has too little space for
// contentSize bytes and spareSize more, which are to stay free. A file system that doesn't
// say how large it is, as some for remote storage don't, passes: writing to it shows
// whether there's enough.
func checkFreeSpace(folder string, contentSize, spareSize int64) error {
	var fileSystem unix.Statfs_t
	if measureError := unix.Statfs(folder, &fileSystem); measureError != nil {
		return fmt.Errorf("reading the free space: %w", measureError)
	}
	if fileSystem.Blocks == 0 || fileSystem.Frsize < 1 {
		return nil
	}
	// In blocks, since a remote file system may claim more bytes than fit a number.
	fragmentSize := uint64(fileSystem.Frsize)
	neededSize := contentSize + spareSize
	neededBlocks := uint64(max(neededSize, 0))/fragmentSize + 1
	if fileSystem.Bavail >= neededBlocks {
		return nil
	}
	sizes := fmt.Sprintf("%d MiB are free, and %d MiB are needed", fileSystem.Bavail*fragmentSize>>20, neededSize>>20+1)
	if spareSize > 0 {
		sizes = fmt.Sprintf("%s, which includes %d MiB that have to stay free", sizes, spareSize>>20)
	}
	return fmt.Errorf("%w: %s", unix.ENOSPC, sizes)
}

// errNotOrdinary is for a link, a folder, a pipe or the like with the name of a backup.
var errNotOrdinary = fmt.Errorf("%w: it isn't an ordinary file", ErrDamaged)

// openOrdinaryFile opens the file at path for reading. It doesn't follow a symbolic link
// and doesn't wait for the other end of a pipe, both of which somebody may have put
// there. The error wraps ErrDamaged for anything but an ordinary file, and doesn't name
// path.
func openOrdinaryFile(path string) (*pathlessFile, error) {
	openedFile, openError := os.OpenFile(filepath.Clean(path), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(openError, unix.ELOOP) || errors.Is(openError, unix.ENXIO) { // a link, or a socket
		return nil, errNotOrdinary
	}
	if openError != nil {
		return nil, withoutPath(openError)
	}
	file := &pathlessFile{file: openedFile}
	details, inspectError := file.Inspect()
	if inspectError != nil {
		return nil, errors.Join(inspectError, file.Close())
	}
	if !details.Mode().IsRegular() {
		return nil, errors.Join(errNotOrdinary, file.Close())
	}
	return file, nil
}
