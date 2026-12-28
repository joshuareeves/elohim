package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
)

// MaximumListedFiles is how many files a look goes into: with a backup each day, those of
// almost three years. Without a limit, somebody who fills the folder with small files
// could keep it busy for hours.
const MaximumListedFiles = 1000

// listChunkSize is how many names list reads from the folder at once.
const listChunkSize = 1000

// Listing is what a look found in a folder.
type Listing struct {
	// Backups are the backups, the newest first.
	Backups []File
	// Unreadable are the files with the name of a backup that couldn't be opened or read,
	// such as one that belongs to another user, with the newest first.
	Unreadable []UnreadableFile
	// HasMore is whether there are more files with the name of a backup than a look goes
	// into. The ones left out have the oldest times in their names.
	HasMore bool
}

// UnreadableFile is a file that may be a backup.
type UnreadableFile struct {
	Name string
	// ReadError is why it can't be read. It's never one of the package's own.
	ReadError error
}

// list returns the backups in use's folder. It goes by the name of each file and the manifest at
// its beginning, and checks no seal, so whatever it returns is what somebody claims: only
// Folder.Read tells whether a backup is whole and genuine. A backup of a newer hub, and one whose
// size is wrong (File.IsIncomplete), are listed too, though Read refuses them. A file is
// left out if its name isn't the one that its manifest gives it, also when somebody renamed
// a good backup, or if it has no manifest.
//
// If the folder is on a share that hangs, so does list, whatever happens to ctx.
func (use *folderUse) list(ctx context.Context) (Listing, error) {
	names, hasMore, namesError := use.newestNames(ctx)
	if namesError != nil {
		return Listing{}, fmt.Errorf("listing the folder of the backups: %w", namesError)
	}
	listing := Listing{Backups: make([]File, 0, len(names)), Unreadable: []UnreadableFile{}, HasMore: hasMore}
	for _, name := range names {
		if contextError := ctx.Err(); contextError != nil {
			return Listing{}, fmt.Errorf("listing the backups: %w", contextError)
		}
		file, inspectError := use.inspectFile(name)
		switch {
		case inspectError == nil:
			listing.Backups = append(listing.Backups, file)
		case errors.Is(inspectError, ErrDamaged) || errors.Is(inspectError, fs.ErrNotExist):
			// Not a backup, or deleted a moment ago.
		default:
			listing.Unreadable = append(listing.Unreadable, UnreadableFile{Name: name, ReadError: inspectError})
		}
	}
	return listing, nil
}

// newestNames returns those names in use's folder that a backup can have, at most
// MaximumListedFiles, with the latest times in them and the latest first. hasMore is
// whether there are others.
func (use *folderUse) newestNames(ctx context.Context) (names []string, hasMore bool, listError error) {
	directory, openError := use.openFile(use.folder)
	if openError != nil {
		return nil, false, openError
	}
	defer func() { listError = errors.Join(listError, directory.Close()) }()
	for {
		if contextError := ctx.Err(); contextError != nil {
			return nil, false, contextError
		}
		var chunk []string
		chunkError := use.run(func() (operationError error) {
			chunk, operationError = directory.file.Readdirnames(listChunkSize)
			return operationError
		})
		if errors.Is(chunkError, io.EOF) {
			slices.Reverse(names)
			return names, hasMore, nil
		}
		if chunkError != nil {
			return nil, false, chunkError
		}
		countBefore := len(names)
		for _, name := range chunk {
			if fileNamePattern.MatchString(name) {
				names = append(names, name)
			}
		}
		if len(names) == countBefore {
			continue
		}
		// After each chunk, so that a folder with millions of names doesn't fill the
		// memory. The time comes first in what differs between the names.
		slices.Sort(names)
		if len(names) > MaximumListedFiles {
			names, hasMore = names[len(names)-MaximumListedFiles:], true
		}
	}
}

// inspectFile returns the backup called name in use's folder, by its manifest and its size. Its
// error wraps ErrDamaged if the file isn't a backup, or not one of this name.
func (use *folderUse) inspectFile(name string) (_ File, inspectError error) {
	file, openError := use.openOrdinaryFile(filepath.Join(use.folder, name))
	if openError != nil {
		return File{}, fmt.Errorf("opening the backup: %w", openError)
	}
	defer func() { inspectError = errors.Join(inspectError, file.Close()) }()
	manifest, manifestSize, manifestError := readManifest(file, name)
	if manifestError != nil {
		return File{}, manifestError
	}
	details, sizeError := file.Inspect()
	if sizeError != nil {
		return File{}, fmt.Errorf("reading the size of the backup: %w", sizeError)
	}
	isIncomplete := manifest.FormatVersion <= formatVersion && details.Size() != manifest.archiveSize(manifestSize)
	return File{Name: name, Manifest: manifest, Size: details.Size(), IsIncomplete: isIncomplete}, nil
}
