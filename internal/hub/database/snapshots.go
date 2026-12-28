package database

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"time"
)

// snapshotVersionsKept is of how many schema versions a snapshot that is a way back stays on disk, the
// newest of each.
const snapshotVersionsKept = 3

// snapshotTimeLayout is a fixed-width UTC timestamp, so snapshot file names
// sort in the order they were taken.
const snapshotTimeLayout = "20060102T150405Z"

// partialSnapshotSuffix is what a snapshot's name ends in until it's complete and on the disk.
const partialSnapshotSuffix = ".partial"

// snapshotNamePattern matches the files writeSnapshot creates and nothing
// else, so pruning never deletes a file an operator put in the snapshots
// directory. Its group is the time.
var snapshotNamePattern = regexp.MustCompile(`^elohim-(\d{8}T\d{6}Z)-v\d+\.db$`)

// partialSnapshotPattern matches what an interrupted writeSnapshot leaves, SQLite's own file included.
var partialSnapshotPattern = regexp.MustCompile(`^elohim-\d{8}T\d{6}Z-v\d+\.db\.partial(-journal)?$`)

// Snapshot is a copy of the main database that MigrateMain took before it migrated that.
type Snapshot struct {
	// Name is the name of its file.
	Name string
	// TakenAt is the time in its name, in whole seconds.
	TakenAt time.Time
	// Size is the size of the file in bytes.
	Size int64
	// Record says which version the snapshot is a way back to: StartedVersion, if HasWorked is true.
	// Otherwise it's from the middle of an update, or from version 0.1.0-alpha.1, which stored none.
	Record VersionRecord
	// ReadError is why the hub can't read the file, and nil if it can. Record is empty then. It names
	// no path.
	ReadError error
}

// ReadSnapshots returns the snapshots in directory, the newest first, and none if there is no such
// directory. The newest has the highest schema version. The time only decides between snapshots of the
// same schema, since the clock may have been wrong. Files that can't be read have a ReadError, and come
// last. It changes nothing there, and a hub may be running. The error is about the directory, or that of
// ctx.
func ReadSnapshots(ctx context.Context, directory string) ([]Snapshot, error) {
	entries, listError := os.ReadDir(directory)
	if listError != nil && !errors.Is(listError, fs.ErrNotExist) {
		return nil, fmt.Errorf("listing the snapshots: %w", listError)
	}
	snapshots := make([]Snapshot, 0, len(entries))
	// os.ReadDir sorts by name, and names start with a fixed-width timestamp, so the one with the latest
	// time comes last.
	for _, entry := range slices.Backward(entries) {
		nameParts := snapshotNamePattern.FindStringSubmatch(entry.Name())
		if nameParts == nil || !entry.Type().IsRegular() {
			continue
		}
		takenAt, timeError := time.Parse(snapshotTimeLayout, nameParts[1])
		if timeError != nil {
			continue // the hub gives no such name
		}
		record, readError := readSnapshotRecord(ctx, filepath.Join(directory, entry.Name()))
		if contextError := ctx.Err(); contextError != nil {
			return nil, fmt.Errorf("reading the snapshots: %w", contextError)
		}
		details, inspectError := entry.Info()
		if errors.Is(inspectError, fs.ErrNotExist) {
			continue // a hub that is starting has deleted it meanwhile
		}
		if inspectError != nil {
			return nil, fmt.Errorf("reading the size of a snapshot: %w", inspectError)
		}
		snapshots = append(snapshots, Snapshot{Name: entry.Name(), TakenAt: takenAt, Size: details.Size(), Record: record, ReadError: readError})
	}
	slices.SortStableFunc(snapshots, func(snapshot, otherSnapshot Snapshot) int {
		return cmp.Compare(otherSnapshot.Record.SchemaVersion, snapshot.Record.SchemaVersion)
	})
	return snapshots, nil
}

func readSnapshotRecord(ctx context.Context, path string) (record VersionRecord, readError error) {
	readError = ReadSnapshot(ctx, path, func(pool *sql.DB) (recordError error) {
		record, recordError = ReadVersionRecord(ctx, pool)
		return recordError
	})
	return record, readError
}

// ReadSnapshot opens the snapshot at path for read, and closes it again. It changes nothing in its
// folder. SQLite's errors come without the path.
func ReadSnapshot(ctx context.Context, path string, read func(pool *sql.DB) error) error {
	pool, openError := OpenForReading(ctx, path)
	if openError != nil {
		return WithoutPath(openError)
	}
	return WithoutPath(errors.Join(read(pool), pool.Close()))
}

// writeSnapshot writes a snapshot of source to snapshotDirectory, which it creates if
// it's missing, and returns its path. Once it returns, the snapshot is on the disk: a power loss after
// the migrations would otherwise leave the new schema without the way back. An interruption leaves
// nothing that looks like a snapshot.
func writeSnapshot(ctx context.Context, source *sql.DB, snapshotDirectory string, schemaVersion int64) (string, error) {
	if createDirectoryError := os.MkdirAll(snapshotDirectory, 0o700); createDirectoryError != nil {
		return "", fmt.Errorf("creating %s: %w", snapshotDirectory, createDirectoryError)
	}
	// Before the new one, which may need the space.
	if removeError := removePartialSnapshots(snapshotDirectory); removeError != nil {
		return "", removeError
	}
	name := fmt.Sprintf("elohim-%s-v%d.db", time.Now().UTC().Format(snapshotTimeLayout), schemaVersion)
	path := filepath.Join(snapshotDirectory, name)
	// A rename would replace it.
	if _, inspectError := os.Lstat(path); !errors.Is(inspectError, fs.ErrNotExist) {
		return "", fmt.Errorf("creating %s: %w", path, errors.Join(fs.ErrExist, inspectError))
	}
	if copyError := WriteCopy(ctx, source, snapshotDirectory, name+partialSnapshotSuffix); copyError != nil {
		return "", copyError
	}
	partialPath := path + partialSnapshotSuffix
	storeError := SyncPath(partialPath)
	if storeError == nil {
		storeError = os.Rename(partialPath, path)
	}
	if storeError != nil {
		return "", errors.Join(fmt.Errorf("storing %s: %w", path, storeError), removePartialSnapshots(snapshotDirectory))
	}
	if syncError := SyncPath(snapshotDirectory); syncError != nil {
		return "", fmt.Errorf("storing the name of %s: %w", path, syncError)
	}
	// The first snapshot has created the directory.
	if syncError := SyncPath(filepath.Dir(snapshotDirectory)); syncError != nil {
		return "", fmt.Errorf("storing the name of %s: %w", snapshotDirectory, syncError)
	}
	return path, nil
}

// removePartialSnapshots deletes what an interrupted writeSnapshot has left.
func removePartialSnapshots(snapshotDirectory string) error {
	entries, listError := os.ReadDir(snapshotDirectory)
	if listError != nil {
		return fmt.Errorf("listing %s: %w", snapshotDirectory, listError)
	}
	for _, entry := range entries {
		if !partialSnapshotPattern.MatchString(entry.Name()) || !entry.Type().IsRegular() {
			continue
		}
		if removeError := os.Remove(filepath.Join(snapshotDirectory, entry.Name())); removeError != nil {
			return fmt.Errorf("deleting an incomplete snapshot: %w", removeError)
		}
	}
	return nil
}

// SyncPath waits until the disk has the content of the file at path, or which names are in the folder
// there.
func SyncPath(path string) error {
	file, openError := os.Open(filepath.Clean(path))
	if openError != nil {
		return openError
	}
	syncError := file.Sync()
	if errors.Is(syncError, syscall.EINVAL) {
		syncError = nil // some file systems can't do it for a folder
	}
	return errors.Join(syncError, file.Close())
}

// pruneSnapshots deletes the snapshots that nobody needs any more. It keeps the newest one of each of
// the last snapshotVersionsKept schema versions that a hub has worked with. Of the others, which are from
// the middle of updates, it keeps only the newest, and doesn't count them: otherwise a few failed updates
// would push out the only way back. A file that it can't read stays, since it can't tell what that is.
//
// newName is the name of the snapshot that was just taken. That one is always kept, and counts as the
// newest of all, whatever the clock said: it's the way back from the migrations that come next. So it's an
// error if it isn't there. Deleting stops if ctx is cancelled.
func pruneSnapshots(ctx context.Context, snapshotDirectory, newName string) error {
	snapshots, readError := ReadSnapshots(ctx, snapshotDirectory)
	if readError != nil {
		return readError
	}
	newIndex := slices.IndexFunc(snapshots, func(snapshot Snapshot) bool { return snapshot.Name == newName })
	if newIndex < 0 {
		return fmt.Errorf("looking for the new snapshot %s: %w", newName, fs.ErrNotExist)
	}
	snapshots = slices.Concat(snapshots[newIndex:newIndex+1], snapshots[:newIndex], snapshots[newIndex+1:])
	keptVersions, hasUnfinished := make(map[int64]struct{}, snapshotVersionsKept), false
	for _, snapshot := range snapshots {
		schemaVersion := snapshot.Record.SchemaVersion
		_, hasNewer := keptVersions[schemaVersion]
		switch {
		case snapshot.ReadError != nil:
			continue
		case !snapshot.Record.HasWorked() && !hasUnfinished:
			hasUnfinished = true
			continue
		case snapshot.Record.HasWorked() && !hasNewer && len(keptVersions) < snapshotVersionsKept:
			keptVersions[schemaVersion] = struct{}{}
			continue
		}
		if contextError := ctx.Err(); contextError != nil {
			return fmt.Errorf("deleting old snapshots: %w", contextError)
		}
		snapshotPath := filepath.Join(snapshotDirectory, snapshot.Name)
		if removeError := os.Remove(snapshotPath); removeError != nil {
			return fmt.Errorf("deleting %s: %w", snapshotPath, removeError)
		}
	}
	return nil
}
