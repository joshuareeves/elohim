package hub

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/database"
	"elohim/internal/hub/restore"
	"elohim/internal/hub/vault"
	"elohim/internal/shared/version"
)

var (
	// ErrUnknownBackup is for a name that no backup in the folder has. It doesn't repeat the name.
	ErrUnknownBackup = errors.New("there is no backup with this name in the folder")
	// ErrReplacedDataChanged is returned by DeleteReplacedData if it had to finish an interrupted
	// restore first. That restore has replaced other data than the user may have had in mind, and
	// what is deleted is gone.
	ErrReplacedDataChanged = errors.New("the restore that is finished now has replaced other data than before, so nothing was deleted")
)

// slowListLimit is how long ListRestorable waits for the list of a folder that answers, but
// slowly.
const slowListLimit = time.Minute

// Restorable is what a hub can be restored from.
type Restorable struct {
	// Folder is what a look at the folder of the backups has found. If its IsListingOld is true,
	// the folder was too slow, and there is no list.
	Folder backup.View
	// MasterKeyID is the ID of the hub's master key, or empty if it has no usable one.
	MasterKeyID string
	// IsUnfinished is whether a restore is under way, or was interrupted: then neither the snapshots
	// nor the replaced data are told, since the end of that restore changes what they are.
	IsUnfinished bool
	// UpdateSnapshots are those from before updates of the hub.
	UpdateSnapshots restore.UpdateSnapshots
	// SnapshotsError is why the hub can't tell which there are.
	SnapshotsError error
	// ReplacedData is nil if there is none.
	ReplacedData *restore.ReplacedData
	// ReplacedError is why the hub can't tell anything about the replaced data.
	ReplacedError error
}

// RestoredData is what RestoreData has done.
type RestoredData struct {
	// Content is the data that the hub has now.
	Content restore.Content
	// ReplacedData is the data that can be restored in turn, or nil if there is none.
	ReplacedData *restore.ReplacedData
	// IsKeyFileMounted is whether the hub's master key file is mounted from outside. Then only the
	// user knows which key the replaced data needs.
	IsKeyFileMounted bool
}

// RestoreConsole is the user of the command, for RestoreData and DeleteReplacedData.
type RestoreConsole interface {
	// ReportFinishedRestore says that an earlier restore was interrupted and is finished now.
	ReportFinishedRestore()
	// AskForMasterKey returns a vault with the master key that the user gives. masterKeyID is the
	// ID of the one that is needed, or empty if it isn't known. Whether the key fits is checked
	// afterwards. An error ends the restore, and is returned as it is. It mustn't repeat what was
	// typed.
	AskForMasterKey(ctx context.Context, masterKeyID string) (*vault.Vault, error)
}

// ListRestorable is the command "restore" without a name. It changes nothing, and the hub may be
// running.
//
// A folder of the backups that is missing, hangs, or can't be read is no error, and neither are
// snapshots or replaced data that can't be used: Restorable.Folder, UpdateSnapshots, SnapshotsError and
// ReplacedError say so. The errors are for the hub itself: its data folder is missing, belongs to
// another user or isn't on a volume, its master key file or the state of an interrupted restore can't
// be read, or ctx has ended.
func ListRestorable(ctx context.Context, config RestoreConfig) (Restorable, error) {
	return listRestorable(ctx, config.Hub, newBackupFolder(config.Hub))
}

func listRestorable(ctx context.Context, config Config, folder *backup.Folder) (Restorable, error) {
	restorable := Restorable{UpdateSnapshots: restore.NoUpdateSnapshots()}
	if folderError := checkFoldersForRestore(config); folderError != nil {
		return restorable, folderError
	}
	ownKey, keyError := usableMasterKey(ctx, config.MasterKeyFile)
	if keyError != nil {
		return restorable, keyError
	}
	restorable.MasterKeyID = idOf(ownKey)
	isUnfinished, unfinishedError := restore.IsUnfinished(config.DataDirectory)
	if unfinishedError != nil {
		return restorable, unfinishedError
	}
	restorable.IsUnfinished = isUnfinished
	if !isUnfinished {
		restorable.UpdateSnapshots, restorable.SnapshotsError = restore.FindUpdateSnapshots(ctx, config.DataDirectory)
		restorable.ReplacedData, restorable.ReplacedError = findReplacedData(config.DataDirectory)
	}
	var lookError error
	restorable.Folder, lookError = lookUntilListed(ctx, folder)
	return restorable, lookError
}

// lookUntilListed looks at the folder until it has the list of the backups. If the folder is slow,
// it gives up after slowListLimit, and the view's IsListingOld is true.
func lookUntilListed(ctx context.Context, folder *backup.Folder) (backup.View, error) {
	deadline := time.Now().Add(slowListLimit)
	for {
		view, lookError := folder.Look(ctx)
		if lookError != nil {
			return backup.View{}, lookError
		}
		// A list that isn't empty is that of the look before, which ended a moment ago.
		if len(view.Listing.Backups) > 0 || len(view.Listing.Unreadable) > 0 {
			view.IsListingOld = false
		}
		if !view.IsListingOld || !time.Now().Before(deadline) {
			return view, nil
		}
	}
}

// findReplacedData is restore.FindReplacedData with nil for no replaced data.
func findReplacedData(dataDirectory string) (*restore.ReplacedData, error) {
	replacedData, findError := restore.FindReplacedData(dataDirectory)
	if errors.Is(findError, restore.ErrNoReplacedData) {
		return nil, nil
	}
	if findError != nil {
		return nil, findError
	}
	return &replacedData, nil
}

// RestoreData is the command "restore" with config.Name: it puts that backup, the data from before an
// update (restore.UpdateSnapshot), or the replaced data (restore.ReplacedDataName), in the place of the
// hub's data. No hub may be running. The next start of the hub completes the restore. If that is
// still to come for a restore of the same snapshot, there is nothing left to do, and it says so by
// returning that one: the user may have run the command again after an interruption, and the hub's data
// doesn't have this snapshot any more. Once another version has begun to update the restored data, the
// name is unknown (restore.HubData.RestoredUpdateSnapshot).
//
// It asks console for the master key if the hub's own isn't the one that the data needs. An error
// that wraps restore.ErrUnfinished means that a restore counts, but isn't finished. After any other,
// the hub's data is as it was, or as an earlier restore has left it that was finished first. The
// other errors are ErrUnknownBackup, restore.ErrUnknownUpdateSnapshot, restore.ErrInUse,
// restore.ErrKeyFileMounted, the ones of console, those of backup.Folder.Read,
// restore.HubData.ReadBackup, RestoreUpdateSnapshot, ReplacedSource and Swap, and ones about folders
// that the hub can't use, as from ListRestorable. Warnings go to logger.
//
// If the folder of the backups hangs, a file operation can still wait for it afterwards, so the
// process should end.
func RestoreData(ctx context.Context, config RestoreConfig, console RestoreConsole, logger *slog.Logger) (RestoredData, error) {
	return restoreData(ctx, config, newBackupFolder(config.Hub), console, logger)
}

func restoreData(
	ctx context.Context, config RestoreConfig, folder *backup.Folder, console RestoreConsole, logger *slog.Logger,
) (RestoredData, error) {
	data, _, openError := openForRestore(ctx, config.Hub, console, logger)
	if openError != nil {
		return RestoredData{}, openError
	}
	defer closeRestoredData(data, logger)
	ownKey, keyError := usableMasterKey(ctx, config.Hub.MasterKeyFile)
	if keyError != nil {
		return RestoredData{}, keyError
	}
	keyFileError := data.CheckKeyReplaceable("")
	isKeyFileMounted := errors.Is(keyFileError, restore.ErrKeyFileMounted)
	if keyFileError != nil && !isKeyFileMounted {
		return RestoredData{}, keyFileError
	}

	var content restore.Content
	var restoreError error
	if restore.IsUpdateSnapshotName(config.Name) {
		content, restoreError = restoreUpdateSnapshot(ctx, data, config.Name, console, logger)
	} else {
		content, restoreError = swapData(ctx, data, folder, config.Name, ownKey, console)
	}
	if restoreError != nil {
		return RestoredData{}, restoreError
	}
	restored := RestoredData{Content: content, IsKeyFileMounted: isKeyFileMounted}
	var findError error
	if restored.ReplacedData, findError = findReplacedData(config.Hub.DataDirectory); findError != nil {
		logger.Warn("couldn't find out what is left of the data from before", "error", findError)
	}
	return restored, nil
}

// swapData puts the backup called name, or the replaced data, in the place of the hub's data.
func swapData(
	ctx context.Context, data *restore.HubData, folder *backup.Folder, name string, ownKey *vault.Vault, console RestoreConsole,
) (restore.Content, error) {
	var source *restore.Source
	var sourceError error
	if name == restore.ReplacedDataName {
		source, sourceError = replacedSource(ctx, data, console)
	} else {
		source, sourceError = backupSource(ctx, data, folder, name, ownKey, console)
	}
	if sourceError != nil {
		return restore.Content{}, sourceError
	}
	return source.Content(), data.Swap(ctx, source, restore.Order{})
}

// restoreUpdateSnapshot goes back to the snapshot called name, unless that is done already and only
// waits for the hub's start.
func restoreUpdateSnapshot(ctx context.Context, data *restore.HubData, name string, console RestoreConsole, logger *slog.Logger) (restore.Content, error) {
	restoredContent, isRestored, awaitedError := data.RestoredUpdateSnapshot(ctx, name)
	if awaitedError != nil || isRestored {
		return restoredContent, awaitedError
	}
	content, restoreError := data.RestoreUpdateSnapshot(ctx, name, nil, logger)
	neededError, isKeyNeeded := errors.AsType[*restore.KeyNeededError](restoreError)
	if !isKeyNeeded {
		return content, restoreError
	}
	typedKey, askError := askForKey(ctx, data, neededError.MasterKeyID, console)
	if askError != nil {
		return restore.Content{}, askError
	}
	return data.RestoreUpdateSnapshot(ctx, name, typedKey, logger)
}

// backupSource reads the backup called name.
func backupSource(
	ctx context.Context, data *restore.HubData, folder *backup.Folder, name string, ownKey *vault.Vault, console RestoreConsole,
) (*restore.Source, error) {
	file, inspectError := folder.Inspect(ctx, name)
	if errors.Is(inspectError, fs.ErrNotExist) {
		return nil, ErrUnknownBackup
	}
	if inspectError != nil {
		return nil, inspectError
	}
	neededKey, checkError := ownKey, file.CheckRestorable(idOf(ownKey))
	if errors.Is(checkError, backup.ErrOtherKey) {
		neededKey, checkError = askForKey(ctx, data, file.Manifest.MasterKeyID, console)
	}
	if checkError != nil {
		return nil, checkError
	}
	return data.ReadBackup(ctx, folder, name, neededKey)
}

// replacedSource returns the replaced data.
func replacedSource(ctx context.Context, data *restore.HubData, console RestoreConsole) (*restore.Source, error) {
	source, sourceError := data.ReplacedSource(ctx, nil)
	neededError, isKeyNeeded := errors.AsType[*restore.KeyNeededError](sourceError)
	if !isKeyNeeded {
		return source, sourceError
	}
	typedKey, askError := askForKey(ctx, data, neededError.MasterKeyID, console)
	if askError != nil {
		return nil, askError
	}
	return data.ReplacedSource(ctx, typedKey)
}

// askForKey asks for the master key with this ID, unless only the user can put it in its place.
func askForKey(ctx context.Context, data *restore.HubData, masterKeyID string, console RestoreConsole) (*vault.Vault, error) {
	if replaceError := data.CheckKeyReplaceable(masterKeyID); replaceError != nil {
		return nil, replaceError
	}
	return console.AskForMasterKey(ctx, masterKeyID)
}

// DeleteReplacedData is the command "restore --delete-replaced". No hub may be running. The errors
// are those of restore.HubData.DeleteReplacedData, ErrReplacedDataChanged, restore.ErrInUse, and ones
// about folders that the hub can't use, as from ListRestorable. If it refuses to delete the data, the
// audit log gets no entry. Warnings go to logger, also if the hub's audit log can't take the entry:
// the hub may not work.
func DeleteReplacedData(ctx context.Context, config RestoreConfig, console RestoreConsole, logger *slog.Logger) error {
	data, wasUnfinished, openError := openForRestore(ctx, config.Hub, console, logger)
	if openError != nil {
		return openError
	}
	defer closeRestoredData(data, logger)
	if wasUnfinished {
		return ErrReplacedDataChanged
	}
	// Before the entry in the audit log, which would say that the data is deleted.
	if checkError := data.CheckReplacedDeletable(); checkError != nil {
		return checkError
	}
	replacedData, findError := restore.FindReplacedData(config.Hub.DataDirectory)
	if findError != nil {
		return findError
	}
	if auditError := auditDeletion(ctx, config.Hub.DataDirectory, replacedData, logger); auditError != nil {
		logger.Warn("couldn't write into the hub's audit log that the replaced data is deleted", "error", auditError)
	}
	return data.DeleteReplacedData()
}

// auditDeletion adds the entry about deleting the replaced data to the hub's audit log.
func auditDeletion(ctx context.Context, dataDirectory string, replacedData restore.ReplacedData, logger *slog.Logger) error {
	auditDatabase, openError := openForCommand(ctx, auditDatabasePath(dataDirectory), database.AuditMigrations(), true, logger)
	if openError != nil {
		return openError
	}
	defer closeAfterCommand(auditDatabase, logger)
	return audit.New(auditDatabase).Append(ctx, replacedData.DeletionEntry(nil))
}

// openForRestore checks the hub's folders, locks its data and, as the hub's start does, finishes a
// restore that was interrupted, or deletes what is left of one that never counted. The caller
// closes the data with closeRestoredData.
func openForRestore(ctx context.Context, config Config, console RestoreConsole, logger *slog.Logger) (data *restore.HubData, wasUnfinished bool, openError error) {
	if folderError := checkFoldersForRestore(config); folderError != nil {
		return nil, false, folderError
	}
	data, openError = restore.Open(ctx, restore.Config{
		DataDirectory: config.DataDirectory, MasterKeyFile: config.MasterKeyFile, HubVersion: version.String(), Now: time.Now,
	})
	if openError != nil {
		return nil, false, openError
	}
	wasUnfinished, finishError := data.FinishSwap(ctx)
	if finishError != nil {
		closeRestoredData(data, logger)
		if wasUnfinished {
			finishError = fmt.Errorf("%w: %w", restore.ErrUnfinished, finishError)
		}
		return nil, false, finishError
	}
	if wasUnfinished {
		console.ReportFinishedRestore()
	}
	if clearError := data.ClearAway(); clearError != nil {
		logger.Warn("couldn't delete what an interrupted restore left", "error", clearError)
	}
	return data, wasUnfinished, nil
}

// closeRestoredData gives the lock on the hub's data back. A failure is only a warning: the lock
// ends with the process too.
func closeRestoredData(data *restore.HubData, logger *slog.Logger) {
	if closeError := data.Close(); closeError != nil {
		logger.Warn("closing the hub's data failed", "error", closeError)
	}
}

// checkFoldersForRestore returns an error, before anything is changed, unless the data folder is
// one that a hub can use, and this is its user: the hub couldn't open what another one creates
// there. In the container, both the data and the master key have to be on volumes, as at the hub's
// start. A master key without a main database is no reason to refuse, as it is there: that's what
// is left of a hub that has lost its data.
func checkFoldersForRestore(config Config) error {
	if config.InContainer {
		if _, volumesError := findContainerVolumes(config); volumesError != nil {
			return volumesError
		}
	}
	details, inspectError := os.Stat(config.DataDirectory)
	switch {
	case errors.Is(inspectError, fs.ErrNotExist):
		return fmt.Errorf("ELOHIM_DATA_DIR (--data-dir) %s doesn't exist; for a new hub, create it for the user that the hub is to run as, with the mode 0700", config.DataDirectory)
	case inspectError != nil:
		return fmt.Errorf("checking ELOHIM_DATA_DIR %s: %w; run this as the user that the hub runs as", config.DataDirectory, inspectError)
	}
	if ownerID, isKnown := ownerOf(details); isKnown && ownerID != os.Geteuid() {
		return fmt.Errorf("ELOHIM_DATA_DIR %s belongs to the user with the number %d, and this runs as the one with the number %d; run it as the user that the hub runs as, to whom the folder has to belong",
			config.DataDirectory, ownerID, os.Geteuid())
	}
	return checkDataDirectory(config.DataDirectory)
}

// usableMasterKey returns a vault with the hub's master key and no database, or nil if there is
// none, or a file that no key can be read from: a restore can bring another. Any other error is for
// the user to correct.
func usableMasterKey(ctx context.Context, masterKeyFile string) (*vault.Vault, error) {
	ownKey, openError := vault.OpenExisting(ctx, nil, masterKeyFile)
	if errors.Is(openError, vault.ErrMasterKeyMissing) || errors.Is(openError, vault.ErrMasterKeyFormat) || errors.Is(openError, vault.ErrMasterKeyVersion) {
		return nil, nil
	}
	return ownKey, openError
}

// idOf returns the ID of the key in what usableMasterKey returns, or "" for nil.
func idOf(ownKey *vault.Vault) string {
	if ownKey == nil {
		return ""
	}
	return ownKey.MasterKeyID()
}
