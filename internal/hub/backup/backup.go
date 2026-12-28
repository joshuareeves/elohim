// Package backup makes the hub's backups, lists them and reads them
// (docs/specs/m2/backup.md).
//
// A backup is one file, a tar without compression: manifest.json, then the databases,
// and last a seal over everything before it, which takes the master key to make. The
// folder of the backups may be open to others, so nothing in a file counts before its
// seal fits.
package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
)

// The names of the databases, in the hub's data folder and in a backup.
const (
	mainDatabaseName    = "elohim.db"
	auditDatabaseName   = "audit.db"
	metricsDatabaseName = "metrics.db"
)

// spareSpace is how much of the data folder's disk a backup or the reading of one
// leaves free, in bytes: the hub writes to it meanwhile, and SQLite can't shorten a
// write-ahead log while the database is copied.
const spareSpace = 64 << 20

// CheckSpaceForData returns an error that wraps syscall.ENOSPC if the disk with folder, the hub's data
// folder, has too little space for contentSize bytes beside what has to stay free. Call it before
// writing databases there.
func CheckSpaceForData(folder string, contentSize int64) error {
	return checkFreeSpace(folder, contentSize, spareSpace)
}

// Why Folder.Read refuses a backup, each wrapped with the details. Any other error of its
// says nothing about the backup, such as one of a disk that is full.
var (
	// ErrDamaged is for a file that isn't a whole and unchanged backup under the name
	// that it was made with. It also stands for a seal that was made with another
	// master key while the backup says that it was this one.
	ErrDamaged = errors.New("the backup is incomplete or was changed")
	// ErrOtherKey is for a backup that says it was made with another master key than
	// the hub's. With that key it may be usable.
	ErrOtherKey = errors.New("the backup was made with another master key")
	// ErrNewer is for a backup of a newer hub, whose data this one can't use.
	ErrNewer = errors.New("the backup comes from a newer version of the hub")
)

// baseNamePattern is the pattern of what Manifest.baseName returns. It matches nothing with
// a separator, so that such a name is safe in a path.
const baseNamePattern = `elohim-backup-[0-9]{8}T[0-9]{6}Z-` + versionCharacters

// fileNamePattern matches the names of backups (Manifest.fileName).
var fileNamePattern = regexp.MustCompile(`^` + baseNamePattern + regexp.QuoteMeta(fileNameEnding) + `$`)

// IsFileName reports whether text has the form of a backup's name. Check with it every name that
// comes from outside before it's used, stored or logged. There needs to be no such backup.
func IsFileName(text string) bool {
	return fileNamePattern.MatchString(text)
}

// File is a backup in a folder.
type File struct {
	Name     string
	Manifest Manifest
	// Size is the size of the file in bytes.
	Size int64
	// IsIncomplete is whether the size of the file isn't what its manifest leads to.
	// Folder.Read refuses such a backup. It's false for a backup of a newer format, whose
	// size this hub can't tell.
	IsIncomplete bool
}

// CheckRestorable returns why Folder.Read would refuse the backup with the master key that has
// this ID, or with none if that is empty, as far as the beginning and the size of the file tell.
// The error wraps ErrNewer, ErrDamaged or, only if the backup has neither fault, ErrOtherKey. Use
// it for a list, and before asking somebody for a key: nil doesn't mean that the backup is whole
// or genuine.
func (file File) CheckRestorable(masterKeyID string) error {
	if versionError := file.Manifest.checkVersions(); versionError != nil {
		return versionError
	}
	if file.IsIncomplete {
		return fmt.Errorf("%w: it doesn't have the size that its manifest says", ErrDamaged)
	}
	return file.Manifest.checkKey(masterKeyID)
}

// copyChunkSize is how much copyExactly holds in memory. Between two chunks it checks
// whether it is to stop.
const copyChunkSize = 256 << 10

// copyExactly copies size bytes from source to destination. If source has fewer, the
// error wraps io.ErrUnexpectedEOF; if it has more, the rest is left there.
func copyExactly(ctx context.Context, destination io.Writer, source io.Reader, size int64) error {
	buffer := make([]byte, min(size, copyChunkSize))
	for remaining := size; remaining > 0; {
		if contextError := ctx.Err(); contextError != nil {
			return contextError
		}
		chunk := buffer[:min(remaining, copyChunkSize)]
		if _, readError := io.ReadFull(source, chunk); readError != nil {
			if errors.Is(readError, io.EOF) {
				readError = io.ErrUnexpectedEOF
			}
			return fmt.Errorf("reading: %w", readError)
		}
		if _, writeError := destination.Write(chunk); writeError != nil {
			return fmt.Errorf("writing: %w", writeError)
		}
		remaining -= int64(len(chunk))
	}
	return nil
}

// WithoutPath returns why an operation of package os failed, without the path that the
// error names. The path can have what somebody typed as the name of a backup, and what the
// hub logs repeats nothing of that. Use it on every such error of a file that a backup is
// read from or written to, unless folderUse.run does it already, and on those of a restore.
func WithoutPath(fileError error) error {
	var pathError *fs.PathError
	if errors.As(fileError, &pathError) {
		return pathError.Err
	}
	var linkError *os.LinkError
	if errors.As(fileError, &linkError) {
		return linkError.Err
	}
	return fileError
}

// syncDistance is how much is written to a file before it's stored on its disk. Otherwise
// Linux would keep up to all of a backup in memory, and storing that on a slow disk at the
// end could take longer than progressLimit.
const syncDistance = 16 << 20

// pathlessFile is an open file whose operations go through use, so that their errors don't
// name its path.
type pathlessFile struct {
	file *os.File
	use  *folderUse
	// unsyncedSize is how much was written since the last Sync.
	unsyncedSize int
}

func (pathlessFile *pathlessFile) Read(content []byte) (size int, readError error) {
	readError = pathlessFile.use.run(func() (operationError error) {
		size, operationError = pathlessFile.file.Read(content)
		return operationError
	})
	return size, readError
}

// Write also stores what was written, after each syncDistance.
func (pathlessFile *pathlessFile) Write(content []byte) (size int, writeError error) {
	writeError = pathlessFile.use.run(func() (operationError error) {
		size, operationError = pathlessFile.file.Write(content)
		return operationError
	})
	pathlessFile.unsyncedSize += size
	if writeError == nil && pathlessFile.unsyncedSize >= syncDistance {
		writeError = pathlessFile.Sync()
	}
	return size, writeError
}

// Inspect is os.File's Stat.
func (pathlessFile *pathlessFile) Inspect() (details fs.FileInfo, inspectError error) {
	inspectError = pathlessFile.use.run(func() (operationError error) {
		details, operationError = pathlessFile.file.Stat()
		return operationError
	})
	return details, inspectError
}

func (pathlessFile *pathlessFile) Sync() error {
	pathlessFile.unsyncedSize = 0
	return pathlessFile.use.run(pathlessFile.file.Sync)
}

// Close says in its error what failed, since that is often joined to another error.
func (pathlessFile *pathlessFile) Close() error {
	if closeError := pathlessFile.use.run(pathlessFile.file.Close); closeError != nil {
		return fmt.Errorf("closing: %w", closeError)
	}
	return nil
}
