// Package restore puts other data in the place of the hub's: that of a backup, or the data
// that an earlier restore replaced (docs/specs/m2/backup.md).
//
// The databases are moved as files, and so is the file with the master key if that changes. A
// swap can be interrupted at any point, by a power loss too: the next start has either all of
// the old data or all of the restored data, with the key that opens it.
//
//   - Everything is prepared under other names first, in the folder that it belongs into.
//   - Then a note of the swap gets its name (unfinishedName). From then on it counts: whoever
//     opens the hub's data next finishes it (HubData.FinishSwap). Without that note, what was
//     prepared is only cleared away (HubData.ClearAway).
//   - Each step after the note can be done again, and tells by what is there whether it still
//     has to be. A folder is synced wherever a later step relies on an earlier one: otherwise
//     a power loss could leave the later one on the disk without the earlier one.
//   - The restored hub's next start has a part of its own to do, and confirms the restore once
//     it has worked (HubData.AwaitedRestore, HubData.Confirm).
package restore

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

// The names of the hub's databases in its data folder. Every set of data has the main database.
const (
	mainDatabaseName    = "elohim.db"
	auditDatabaseName   = "audit.db"
	metricsDatabaseName = "metrics.db"
)

// databaseNames are all of them.
var databaseNames = []string{mainDatabaseName, auditDatabaseName, metricsDatabaseName}

// movedNames is all that a restore moves: the databases, the files that SQLite keeps beside
// them, without which changes would be lost, and the snapshots from before migrations. A
// history that was set aside isn't among them.
var movedNames = []string{
	mainDatabaseName, "elohim.db-wal", "elohim.db-shm", "elohim.db-journal",
	"audit.db", "audit.db-wal", "audit.db-shm", "audit.db-journal",
	"metrics.db", "metrics.db-wal", "metrics.db-shm", "metrics.db-journal",
	snapshotsName,
}

// The names in the hub's data folder that belong to restores. Those that end in a hyphen are
// followed by the ID of a restore.
const (
	// ReplacedDataName is the folder with the data that the last restore replaced, and what the
	// user calls that data by. It has a replacedNote.
	ReplacedDataName = "replaced-data"
	// unfinishedName is the file with the plan of a swap that counts and isn't finished.
	unfinishedName = "unfinished-restore.json"
	// awaitedName is what the same file is called once the swap is finished, until a start of
	// the hub has worked with the restored data.
	awaitedName = "restore-awaiting-start.json"
	// restoredPrefix is for a folder with the databases of a backup that is read, or with the copies
	// for going back to a snapshot.
	restoredPrefix = "restored-data-"
	// asidePrefix is for the folder that a swap moves the hub's current data into.
	asidePrefix = "set-aside-data-"
	// outdatedPrefix is for data that is deleted once the restore has worked.
	outdatedPrefix = "outdated-data-"
	// deletedPrefix is for data that is being deleted.
	deletedPrefix = "deleted-data-"
)

// The names in the folder of the master key, after the name of its file.
const (
	// newKeySuffix is for the master key that a swap brings, with the ID of the restore.
	newKeySuffix = ".new-"
	// replacedKeySuffix is for a master key that a swap has replaced, with the ID of the key.
	replacedKeySuffix = ".replaced-"
	// unusableKeySuffix is for a file in the place of the master key that the hub can't read
	// one from, with the ID of the restore that replaced it.
	unusableKeySuffix = ".unusable-"
)

// Config is what Open needs of the hub.
type Config struct {
	// DataDirectory is the hub's data folder, which must exist.
	DataDirectory string
	// MasterKeyFile is the hub's master key file, which can be on another file system.
	MasterKeyFile string
	// HubVersion is the version of this program: version.String().
	HubVersion string
	// Now is time.Now outside tests.
	Now func() time.Time
}

// HubData is the hub's data folder and its master key file, as long as nobody else works with
// them but the commands that LockForCommand is for. A hub keeps it for as long as it runs, also
// when it starts again within its process.
//
// Call FinishSwap and then ClearAway before anything else, at each start: until then, the data can
// be that of an interrupted swap.
//
// Only one of its methods may be called at a time, but for ReadBackup, during which
// DeleteReplacedData may be called, and CheckReplacedRestorable, which only reads.
type HubData struct {
	config Config
	files  fileOperations
	// lockFile is the open file that has the lock.
	lockFile *os.File
}

// Open takes the lock that says that a hub, or a restore, works with the data folder. Call it
// before anything there is changed, and Close at the very end. If another process has the lock,
// it waits for a few seconds, and then returns an error that wraps ErrInUse. A hub of version
// 0.1.0-alpha.1 takes no lock: Swap and FinishSwap notice that one.
func Open(ctx context.Context, config Config) (*HubData, error) {
	lockFile, lockError := lockHubData(ctx, config.DataDirectory)
	if lockError != nil {
		return nil, lockError
	}
	return &HubData{config: config, files: newFileOperations(), lockFile: lockFile}, nil
}

// Close gives the lock back.
func (data *HubData) Close() error {
	if closeError := data.lockFile.Close(); closeError != nil {
		return fmt.Errorf("giving the lock on the data folder back: %w", backup.WithoutPath(closeError))
	}
	return nil
}

// dataPath returns the path of name in the data folder.
func (data *HubData) dataPath(name string) string {
	return filepath.Join(data.config.DataDirectory, name)
}

// keyPath returns the path of the file whose name is that of the master key file with suffix.
func (data *HubData) keyPath(suffix string) string {
	return data.config.MasterKeyFile + suffix
}

// newID returns an ID for a restore. It's safe in the name of a file.
func newID() string {
	return strings.ToLower(rand.Text())
}

// Content says which data a restore brings.
type Content struct {
	// BackupName is the name of the backup, ReplacedDataName, or UpdateSnapshot.Name.
	BackupName string `json:"backupName"`
	// CreatedAt is the time of the data: that of the backup or the snapshot, or when it was replaced.
	CreatedAt time.Time `json:"createdAt"`
	// HubVersion is the version of the hub that the data is from. For replaced data, it's
	// ReplacedData.HubVersion.
	HubVersion string `json:"hubVersion"`
}

// Order says who has ordered a restore. The zero Order is for the command.
type Order struct {
	// Caller is the user who has ordered it on the page, or nil for the command.
	Caller *audit.Caller `json:"caller"`
	// CodeStep is the time step of the authenticator's code that they gave for it. The restored
	// data doesn't know that the code is used up.
	CodeStep int64 `json:"codeStep"`
}

// restoredAction is the action of the audit entries about restores.
const restoredAction = "backup.restored"

// Restore is a restore whose swap is finished.
type Restore struct {
	// ID is another one for each restore.
	ID         string    `json:"id"`
	Content    Content   `json:"content"`
	RestoredAt time.Time `json:"restoredAt"`
	Order      Order     `json:"order"`
}

// AuditEntry returns the entry about the restore for the log that it has brought.
func (restore Restore) AuditEntry() audit.Entry {
	return auditEntry(restore.Content, restore.Order)
}

func auditEntry(content Content, order Order) audit.Entry {
	return byCallerOrSystem(audit.Entry{
		Action: restoredAction, TargetType: "backup", TargetName: content.BackupName, Result: audit.ResultSuccess,
		Details: map[string]any{"createdAt": content.CreatedAt.UTC().Format(time.RFC3339), "hubVersion": content.HubVersion},
	}, order.Caller)
}

// byCallerOrSystem returns entry with the user who has used the page as its actor, or the hub
// itself if caller is nil, for the command.
func byCallerOrSystem(entry audit.Entry, caller *audit.Caller) audit.Entry {
	if caller != nil {
		return entry.By(*caller)
	}
	entry.ActorType = audit.ActorSystem
	return entry
}

// FailureEntry returns the entry about a restore from the page that failed because of cause, for the
// log that the hub goes on with. dataName is the name of the backup, or ReplacedDataName.
func FailureEntry(dataName string, order Order, cause error) audit.Entry {
	return byCallerOrSystem(audit.Entry{
		Action: restoredAction, TargetType: "backup", TargetName: dataName, Result: audit.ResultFailure,
		Details: map[string]any{"reason": cause.Error()},
	}, order.Caller)
}

// Source is data that is ready to take the place of the hub's: ReadBackup and ReplacedSource
// return one, for Swap.
type Source struct {
	content Content
	// restoredID is the ID in the name of the folder with the databases of a backup, or with the
	// copies for going back to a snapshot, or empty for the replaced data.
	restoredID string
	// keyVault has the master key that the data needs.
	keyVault *vault.Vault
	// wasLastWorking is replacedNote.WasLastWorking, and false for other data.
	wasLastWorking bool
	// schemaVersion is replacedNote.SchemaVersion, and 0 for other data.
	schemaVersion int64
	// record is plan.RestoredRecord.
	record database.VersionRecord
}

// Content says which data it is.
func (source *Source) Content() Content { return source.content }

// AuditEntry returns the entry about the restore for the log that it is about to replace, which
// a restore from the page has to add before the hub closes its databases for Swap. The command
// adds none: the hub may not work.
func (source *Source) AuditEntry(order Order) audit.Entry {
	return auditEntry(source.content, order)
}

// NoSpaceError is returned by ReadBackup and RestoreUpdateSnapshot if the hub's disk has too little
// space for the restored databases beside the hub's own and the ones that an earlier restore
// replaced.
type NoSpaceError struct {
	// ReplacedSize is how many bytes the replaced data takes up, which deleting it frees. It's 0
	// if there is none.
	ReplacedSize int64
	// IsReplacedLastWorking is ReplacedData.IsLastWorking. It's also true if the note can't be
	// read, which leaves that open.
	IsReplacedLastWorking bool
	// DeletionError is why DeleteReplacedData would refuse to delete the replaced data, such as a
	// damaged note, with what the user can do about it. It's nil if it wouldn't.
	DeletionError error
	cause         error
}

// Error implements error. It says how much space is free, and how much is needed. What the fields say
// about the replaced data is for the caller to tell.
func (spaceError *NoSpaceError) Error() string { return spaceError.cause.Error() }

// Unwrap returns the error about the disk.
func (spaceError *NoSpaceError) Unwrap() error { return spaceError.cause }

// ReadBackup reads the backup called name from folder into the data folder, where nothing uses
// it yet, and returns it for Swap. If there is no Swap after all, ClearAway deletes it. The hub
// may go on working meanwhile. keyVault has the master
// key that the backup was made with: the hub's own, or the one that Swap is to make the hub's.
//
// The errors are those of backup.Folder.Read, which refuses a backup that can't be restored,
// and a *NoSpaceError. Nothing is left then, or only until the next ClearAway.
func (data *HubData) ReadBackup(ctx context.Context, folder *backup.Folder, name string, keyVault *vault.Vault) (*Source, error) {
	// A folder of its own each time: an earlier reading that was given up may still delete
	// what it wrote, by name.
	restoredID := newID()
	destination := data.dataPath(restoredPrefix + restoredID)
	if createError := data.files.createFolder(destination); createError != nil {
		return nil, createError
	}
	manifest, readError := folder.Read(ctx, name, destination, keyVault)
	if readError != nil {
		if errors.Is(readError, syscall.ENOSPC) {
			readError = data.explainNoSpace(readError)
		}
		return nil, errors.Join(readError, data.files.removeAll(destination))
	}
	return &Source{
		content:    Content{BackupName: name, CreatedAt: manifest.CreatedAt, HubVersion: manifest.HubVersion},
		restoredID: restoredID, keyVault: keyVault,
	}, nil
}

// explainNoSpace returns cause as a *NoSpaceError.
func (data *HubData) explainNoSpace(cause error) error {
	spaceError := &NoSpaceError{cause: cause}
	deletionError := data.CheckReplacedDeletable()
	if errors.Is(deletionError, ErrNoReplacedData) {
		return spaceError
	}
	spaceError.DeletionError = deletionError
	names, listError := data.namesWith(outdatedPrefix)
	if listError != nil {
		return errors.Join(cause, listError)
	}
	for _, name := range append(names, ReplacedDataName) {
		size, sizeError := folderSize(data.dataPath(name))
		if sizeError != nil {
			return errors.Join(cause, sizeError)
		}
		spaceError.ReplacedSize += size
	}
	note, noteError := readReplacedNote(data.dataPath(ReplacedDataName))
	if noteError != nil {
		note.WasLastWorking = true // it may have been
	}
	var inspectError error
	if spaceError.IsReplacedLastWorking, inspectError = isLastThatWorked(data.config.DataDirectory, note); inspectError != nil {
		return errors.Join(cause, inspectError)
	}
	return spaceError
}

// namesWith returns the names in the data folder that are prefix with an ID.
func (data *HubData) namesWith(prefix string) ([]string, error) {
	entries, listError := os.ReadDir(data.config.DataDirectory)
	if listError != nil {
		return nil, fmt.Errorf("looking in the data folder: %w", backup.WithoutPath(listError))
	}
	var names []string
	for _, entry := range entries {
		if _, isFound := idAfter(prefix, entry.Name()); isFound {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}
