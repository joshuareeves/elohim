package restore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"elohim/internal/hub/backup"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

// snapshotsName is the folder in the hub's data folder, and in every other set of data, with the
// snapshots that database.MigrateMain takes.
const snapshotsName = "snapshots"

const (
	// updateSnapshotPrefix is what the name of an UpdateSnapshot begins with. Its time and its
	// version follow, with a hyphen between them.
	updateSnapshotPrefix = "before-update-"
	// updateSnapshotTimeLayout is the time in that name, in UTC. The names of backups have the same.
	updateSnapshotTimeLayout = "20060102T150405Z"
)

// ErrUnknownUpdateSnapshot is for a name of which FindUpdateSnapshots returns no snapshot.
var ErrUnknownUpdateSnapshot = errors.New("there is no snapshot with this name that this version of the hub can use")

// UpdateSnapshot is a snapshot of the main database from before an update of the hub, with which an
// older version can start.
type UpdateSnapshot struct {
	// Name is what the user calls it by. Its file has another name.
	Name    string
	TakenAt time.Time
	// HubVersion is the version that worked with the database until then.
	HubVersion string
	// Size is the size of the file in bytes.
	Size int64
	// MasterKeyID is the ID of the master key that the snapshot needs.
	MasterKeyID string
	fileName    string
	record      database.VersionRecord
}

// UnreadableSnapshot is a snapshot that the hub can't read.
type UnreadableSnapshot struct {
	FileName string
	// ReadError is why. It names no path.
	ReadError error
}

// UpdateSnapshots are the snapshots that a hub has, the newest first, as database.ReadSnapshots has
// them. A slice without any is empty, not nil: begin with NoUpdateSnapshots.
type UpdateSnapshots struct {
	Usable     []UpdateSnapshot
	Unreadable []UnreadableSnapshot
}

// NoUpdateSnapshots returns the UpdateSnapshots of a hub that has none.
func NoUpdateSnapshots() UpdateSnapshots {
	return UpdateSnapshots{Usable: []UpdateSnapshot{}, Unreadable: []UnreadableSnapshot{}}
}

// IsUpdateSnapshotName reports whether text has the form of UpdateSnapshot.Name. There needs to be no
// such snapshot. The text is safe in a message and in the hub's log then.
func IsUpdateSnapshotName(text string) bool {
	nameParts, hasPrefix := strings.CutPrefix(text, updateSnapshotPrefix)
	takenAt, hubVersion, hasVersion := strings.Cut(nameParts, "-")
	_, timeError := time.Parse(updateSnapshotTimeLayout, takenAt)
	return hasPrefix && hasVersion && timeError == nil && backup.IsHubVersion(hubVersion)
}

// FindUpdateSnapshots returns the snapshots in dataDirectory that this version of the hub can be
// restored from, and those that it can't read. It leaves out those that aren't from before an update,
// but from the middle of one, and those from before the update of a newer version. It only reads, so
// it needs no HubData, and a hub may be running.
func FindUpdateSnapshots(ctx context.Context, dataDirectory string) (UpdateSnapshots, error) {
	newestVersion, versionError := database.NewestVersion(database.MainMigrations())
	if versionError != nil {
		return NoUpdateSnapshots(), versionError
	}
	folder := filepath.Join(dataDirectory, snapshotsName)
	snapshots, readError := database.ReadSnapshots(ctx, folder)
	if readError != nil {
		return NoUpdateSnapshots(), fmt.Errorf("looking for snapshots of the main database: %w", backup.WithoutPath(readError))
	}
	updateSnapshots := NoUpdateSnapshots()
	for _, snapshot := range snapshots {
		if snapshot.ReadError == nil && (!snapshot.Record.HasWorked() || snapshot.Record.SchemaVersion > newestVersion) {
			continue
		}
		updateSnapshot, snapshotError := newUpdateSnapshot(ctx, folder, snapshot)
		if snapshotError != nil {
			isThere, inspectError := exists(filepath.Join(folder, snapshot.Name))
			if lookError := errors.Join(ctx.Err(), inspectError); lookError != nil {
				return NoUpdateSnapshots(), fmt.Errorf("reading a snapshot of the main database: %w", lookError)
			}
			if !isThere {
				continue // a hub that is starting has deleted it meanwhile
			}
			updateSnapshots.Unreadable = append(updateSnapshots.Unreadable, UnreadableSnapshot{FileName: snapshot.Name, ReadError: snapshotError})
			continue
		}
		updateSnapshots.Usable = append(updateSnapshots.Usable, updateSnapshot)
	}
	return updateSnapshots, nil
}

// newUpdateSnapshot returns the snapshot in folder as an UpdateSnapshot, or why it can't be read.
func newUpdateSnapshot(ctx context.Context, folder string, snapshot database.Snapshot) (UpdateSnapshot, error) {
	if snapshot.ReadError != nil {
		return UpdateSnapshot{}, snapshot.ReadError
	}
	hubVersion := snapshot.Record.StartedVersion
	if !backup.IsHubVersion(hubVersion) {
		return UpdateSnapshot{}, errors.New("it has no valid version of a hub")
	}
	var keyIDs []string
	readError := database.ReadSnapshot(ctx, filepath.Join(folder, snapshot.Name), func(pool *sql.DB) (keyError error) {
		keyIDs, keyError = vault.StoredMasterKeyIDs(ctx, pool)
		return keyError
	})
	if readError != nil {
		return UpdateSnapshot{}, readError
	}
	// Every hub that has worked has secrets, all of them under one key.
	if len(keyIDs) != 1 || !vault.IsMasterKeyID(keyIDs[0]) {
		return UpdateSnapshot{}, errors.New("it doesn't say which master key it needs")
	}
	return UpdateSnapshot{
		Name:    fmt.Sprintf("%s%s-%s", updateSnapshotPrefix, snapshot.TakenAt.Format(updateSnapshotTimeLayout), hubVersion),
		TakenAt: snapshot.TakenAt, HubVersion: hubVersion, Size: snapshot.Size, MasterKeyID: keyIDs[0], fileName: snapshot.Name, record: snapshot.Record,
	}, nil
}

// RestoredUpdateSnapshot returns what a restore of the snapshot called name has brought, if that restore
// still waits for a start of the hub, and the main database is as it left it. If another version has begun
// to work with the database or to update it since, isRestored is false. It's also false if the database
// can't be read: then nothing confirms that it's the restored one, and the caller goes on as without that
// restore. planError is why the note of the restore can't be read.
func (data *HubData) RestoredUpdateSnapshot(ctx context.Context, name string) (content Content, isRestored bool, planError error) {
	awaited, planError := data.readPlan(awaitedName)
	if planError != nil || awaited == nil || awaited.Content.BackupName != name {
		return Content{}, false, planError
	}
	record, readError := data.currentRecord(ctx)
	// readError is no error here: a database that can't be read just isn't confirmed as the restored one.
	if readError != nil || record != awaited.RestoredRecord {
		return Content{}, false, nil
	}
	return awaited.Content, true, nil
}

// RestoreUpdateSnapshot puts the main database from before an update in the place of the hub's, with
// copies of the hub's audit log and metric history, and the hub's data into the folder
// ReplacedDataName, complete. name is that of an UpdateSnapshot. The older snapshots are copied too, so
// that a user can go back once more. The hub's own main database needn't be readable.
//
// As for Swap, no database may be open, and ErrUnfinished says whether the restore counts. The hub's
// next start completes it. The master key is the hub's, one that is kept beside that, or typedKey,
// which is nil if the user hasn't given one: without the right one it returns a *KeyNeededError. The
// other errors are ErrUnknownUpdateSnapshot, a *NoSpaceError, database.IsUnreadable ones for a
// damaged snapshot or audit log, and those of Swap. Whatever else is missing or damaged is left out,
// with a warning to logger.
func (data *HubData) RestoreUpdateSnapshot(ctx context.Context, name string, typedKey *vault.Vault, logger *slog.Logger) (Content, error) {
	snapshots, findError := FindUpdateSnapshots(ctx, data.config.DataDirectory)
	if findError != nil {
		return Content{}, findError
	}
	for snapshotIndex, snapshot := range snapshots.Usable {
		if snapshot.Name != name {
			continue
		}
		keyVault, keyError := data.findKey(ctx, snapshot.MasterKeyID, typedKey)
		if keyError != nil {
			return Content{}, keyError
		}
		source := &Source{
			content:    Content{BackupName: name, CreatedAt: snapshot.TakenAt, HubVersion: snapshot.HubVersion},
			restoredID: newID(), keyVault: keyVault, record: snapshot.record,
		}
		copying := &snapshotCopying{data: data, folder: data.dataPath(restoredPrefix + source.restoredID), logger: logger}
		// The newest is first.
		return source.content, data.copyAndSwap(ctx, source, copying, snapshot, snapshots.Usable[snapshotIndex+1:])
	}
	return Content{}, ErrUnknownUpdateSnapshot
}

// copyAndSwap prepares source with copying, and swaps. It holds the lock from before the copies to
// the end, so that nothing gets into the audit log in between that the copy doesn't have.
func (data *HubData) copyAndSwap(ctx context.Context, source *Source, copying *snapshotCopying, snapshot UpdateSnapshot, olderSnapshots []UpdateSnapshot) error {
	unlock, lockError := data.lockForMoving(ctx)
	if lockError != nil {
		return lockError
	}
	defer unlock()
	// Whatever the swap would refuse is refused before the copies, which can take long.
	if _, planError := data.newPlan(source, Order{}); planError != nil {
		return planError
	}
	if copyError := copying.copyAll(ctx, snapshot, olderSnapshots); copyError != nil {
		if errors.Is(copyError, syscall.ENOSPC) || database.IsFull(copyError) {
			copyError = data.explainNoSpace(copyError)
		}
		return errors.Join(copyError, data.ClearAway())
	}
	return data.clearedAway(data.swapLocked(ctx, source, Order{}))
}

// snapshotCopying makes the copies that become the hub's data, in folder.
type snapshotCopying struct {
	data   *HubData
	folder string
	logger *slog.Logger
}

// copyAll makes all of the copies. It fails if the snapshot or the audit log is damaged: going back
// mustn't lose the audit log silently.
func (copying *snapshotCopying) copyAll(ctx context.Context, snapshot UpdateSnapshot, olderSnapshots []UpdateSnapshot) error {
	if spaceError := copying.checkSpace(snapshot, olderSnapshots); spaceError != nil {
		return spaceError
	}
	data := copying.data
	if createError := data.files.createFolder(copying.folder); createError != nil {
		return createError
	}
	snapshotPath := data.dataPath(filepath.Join(snapshotsName, snapshot.fileName))
	if copyError := copying.copyDatabase(ctx, snapshotPath, filepath.Join(copying.folder, mainDatabaseName)); copyError != nil {
		return fmt.Errorf("copying the snapshot: %w", copyError)
	}
	if auditError := copying.copyAuditLog(ctx); auditError != nil {
		return auditError
	}
	if historyError := copying.copyHistory(ctx); historyError != nil {
		return historyError
	}
	return copying.copyOlderSnapshots(ctx, olderSnapshots)
}

// checkSpace returns an error if the disk has too little space for the copies.
func (copying *snapshotCopying) checkSpace(snapshot UpdateSnapshot, olderSnapshots []UpdateSnapshot) error {
	copiesSize := snapshot.Size
	for _, olderSnapshot := range olderSnapshots {
		copiesSize += olderSnapshot.Size
	}
	// A copy also has what is only in the WAL so far.
	for _, name := range []string{auditDatabaseName, auditDatabaseName + "-wal", metricsDatabaseName, metricsDatabaseName + "-wal"} {
		size, sizeError := folderSize(copying.data.dataPath(name))
		if sizeError != nil {
			return sizeError
		}
		copiesSize += size
	}
	if spaceError := backup.CheckSpaceForData(copying.data.config.DataDirectory, copiesSize); spaceError != nil {
		return fmt.Errorf("checking the space on the hub's disk for the copies of the databases: %w", spaceError)
	}
	return nil
}

func (copying *snapshotCopying) copyAuditLog(ctx context.Context) error {
	isThere, copyError := copying.copyIfThere(ctx, auditDatabaseName)
	if database.IsUnreadable(copyError) {
		return fmt.Errorf("the hub's audit log is damaged, and would be lost: restore a backup instead: %w", copyError)
	}
	if copyError != nil {
		return fmt.Errorf("copying the audit log: %w", copyError)
	}
	if !isThere {
		copying.logger.Warn("the hub has no audit log that could be kept; its next start begins a new one")
	}
	return nil
}

func (copying *snapshotCopying) copyHistory(ctx context.Context) error {
	isThere, copyError := copying.copyIfThere(ctx, metricsDatabaseName)
	if database.IsUnreadable(copyError) {
		copying.logger.Warn("the metric history is damaged and is left out; the hub's next start begins a new one", "error", copyError)
		return nil
	}
	if copyError != nil {
		return fmt.Errorf("copying the metric history: %w", copyError)
	}
	if !isThere {
		copying.logger.Warn("the hub has no metric history that could be kept; its next start begins a new one")
	}
	return nil
}

// copyIfThere copies the hub's database called name, if there is one.
func (copying *snapshotCopying) copyIfThere(ctx context.Context, name string) (isThere bool, copyError error) {
	path := copying.data.dataPath(name)
	isThere, inspectError := exists(path)
	if inspectError != nil || !isThere {
		return false, inspectError
	}
	return true, copying.copyDatabase(ctx, path, filepath.Join(copying.folder, name))
}

// copyDatabase writes a copy of the database at path to a new file at newPath.
func (copying *snapshotCopying) copyDatabase(ctx context.Context, path, newPath string) error {
	return copying.data.files.copyDatabase(ctx, path, newPath, copying.data.config.DataDirectory)
}

// copyOlderSnapshots copies the snapshots that the restored data keeps. One that is damaged is left out.
func (copying *snapshotCopying) copyOlderSnapshots(ctx context.Context, olderSnapshots []UpdateSnapshot) error {
	if len(olderSnapshots) == 0 {
		return nil
	}
	data, folder := copying.data, filepath.Join(copying.folder, snapshotsName)
	if createError := data.files.createFolder(folder); createError != nil {
		return createError
	}
	for _, snapshot := range olderSnapshots {
		copyError := copying.copyDatabase(ctx, data.dataPath(filepath.Join(snapshotsName, snapshot.fileName)), filepath.Join(folder, snapshot.fileName))
		if database.IsUnreadable(copyError) {
			copying.logger.Warn("an older snapshot is damaged and is left out", "snapshot", snapshot.Name, "error", copyError)
			continue
		}
		if copyError != nil {
			return fmt.Errorf("copying an older snapshot: %w", copyError)
		}
	}
	return data.files.syncFolder(folder)
}
