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

// Why Read refuses a backup, each wrapped with the details. Any other error of Read's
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

// fileNamePattern matches the names of backups (Manifest.fileName) and nothing with a
// separator, so that such a name is safe in a path.
var fileNamePattern = regexp.MustCompile(`^elohim-backup-[0-9]{8}T[0-9]{6}Z-` + versionCharacters + `\.tar$`)

// File is a backup in a folder.
type File struct {
	Name     string
	Manifest Manifest
	// IsIncomplete is whether the size of the file isn't what its manifest leads to. Read
	// refuses such a backup. It's false for a backup of a newer format, whose size this hub
	// can't tell.
	IsIncomplete bool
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

// withoutPath returns why an operation of package os failed, without the path that the
// error names. The path can have what somebody typed as the name of a backup, and what the
// hub logs repeats nothing of that. Use it on every such error of a file that a backup is
// read from or written to. For a file that is open already, pathlessFile does it.
func withoutPath(fileError error) error {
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

// pathlessFile is an open file whose errors don't name its path (withoutPath).
type pathlessFile struct {
	file *os.File
}

func (pathlessFile pathlessFile) Read(content []byte) (int, error) {
	size, readError := pathlessFile.file.Read(content)
	return size, withoutPath(readError)
}

func (pathlessFile pathlessFile) Write(content []byte) (int, error) {
	size, writeError := pathlessFile.file.Write(content)
	return size, withoutPath(writeError)
}

// Inspect is os.File's Stat.
func (pathlessFile pathlessFile) Inspect() (fs.FileInfo, error) {
	details, inspectError := pathlessFile.file.Stat()
	return details, withoutPath(inspectError)
}

func (pathlessFile pathlessFile) Sync() error {
	return withoutPath(pathlessFile.file.Sync())
}

// Close says in its error what failed, since that is often joined to another error.
func (pathlessFile pathlessFile) Close() error {
	if closeError := pathlessFile.file.Close(); closeError != nil {
		return fmt.Errorf("closing: %w", withoutPath(closeError))
	}
	return nil
}
