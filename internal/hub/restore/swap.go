package restore

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"elohim/internal/hub/backup"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

var (
	// ErrUnfinished is for a restore that failed after its note was in place: it counts, and the
	// next start of the hub finishes it.
	ErrUnfinished = errors.New("the restore isn't finished yet; the next start of the hub finishes it")
	// ErrKeyFileMounted is for a restore that needs another master key than the hub's, while the
	// hub's master key file is mounted itself, as a Docker secret is, so that only the user can
	// replace it.
	ErrKeyFileMounted = errors.New("the hub can't replace its master key file, which is mounted from outside")
)

// plan is a swap: what is in the file with the note of it. The steps go by it and by what is
// there, so that they can be done again after any interruption.
type plan struct {
	Restore
	// MasterKeyID is the ID of the key that the restored data needs.
	MasterKeyID string `json:"masterKeyId"`
	// ChangesKey is whether that is another one than the hub had.
	ChangesKey bool `json:"changesKey"`
	// IsReplacedData is whether the restored data is the one in ReplacedDataName, and not in a
	// folder with restoredPrefix and the restore's ID.
	IsReplacedData bool `json:"isReplacedData"`
	// HasCurrentData is whether the hub had any data. Otherwise nothing is set aside.
	HasCurrentData bool `json:"hasCurrentData"`
	// IsCurrentLastWorking is whether the hub's data is the last that a start of the hub has
	// worked with. There is one such set at most, and no restore discards it.
	IsCurrentLastWorking bool `json:"isCurrentLastWorking"`
	// IsRestoredLastWorking is whether the restored data is that, from before it was replaced.
	// It matters until a start works with it.
	IsRestoredLastWorking bool `json:"isRestoredLastWorking"`
	// DiscardsCurrentData is whether the hub's data goes once the restore has worked, and the
	// replaced data stays what it is.
	DiscardsCurrentData bool `json:"discardsCurrentData"`
	// RestoredRecord is what the main database of an UpdateSnapshot says about versions, and empty for
	// other data. As long as the hub's says the same, no other version has changed it since.
	RestoredRecord database.VersionRecord `json:"restoredRecord"`
}

// idPattern matches what newID returns.
var idPattern = regexp.MustCompile(`^[a-z2-7]{26}$`)

// idAfter returns the ID that follows prefix in the name of something in the data folder. It's
// not found in a name that no restore has made: that isn't the hub's to delete, and doesn't
// become a part of another path.
func idAfter(prefix, name string) (id string, isFound bool) {
	id, hasPrefix := strings.CutPrefix(name, prefix)
	if !hasPrefix || !idPattern.MatchString(id) {
		return "", false
	}
	return id, true
}

// sourceName is the name of the folder with the restored data.
func (plan *plan) sourceName() string {
	if plan.IsReplacedData {
		return ReplacedDataName
	}
	return restoredPrefix + plan.ID
}

// Swap puts source in the place of the hub's data, and the hub's data into the folder
// ReplacedDataName. No database may be open, neither in this process nor in another: it waits
// for commands, and refuses if a hub without a lock runs. The hub's next start completes the
// restore.
//
// If its error doesn't wrap ErrUnfinished, nothing has changed. source is only good for one call:
// it's deleted if it was a backup. If the error wraps ErrUnfinished, the restore counts, and the
// next start finishes it. ctx is only heeded before that. If the hub's own master key isn't the
// one that source needs, its file is replaced: a file that can't be gives an error, which wraps
// ErrKeyFileMounted or says what failed.
func (data *HubData) Swap(ctx context.Context, source *Source, order Order) error {
	unlock, lockError := data.lockForMoving(ctx)
	if lockError != nil {
		return data.clearedAway(lockError)
	}
	defer unlock()
	return data.clearedAway(data.swapLocked(ctx, source, order))
}

// clearedAway returns restoreError, the error of a restore or nil. If the restore doesn't count, it
// deletes what that has prepared.
func (data *HubData) clearedAway(restoreError error) error {
	if restoreError == nil || errors.Is(restoreError, ErrUnfinished) {
		return restoreError
	}
	return errors.Join(fmt.Errorf("putting the restored data in place: %w", restoreError), data.ClearAway())
}

// swapLocked is Swap for a caller that has the lock from lockForMoving, and leaves what it has prepared
// if the restore doesn't count.
func (data *HubData) swapLocked(ctx context.Context, source *Source, order Order) error {
	if finishedError := data.requireFinished(); finishedError != nil {
		return finishedError
	}
	newPlan, planError := data.newPlan(source, order)
	if planError != nil {
		return planError
	}
	if prepareError := data.prepare(ctx, newPlan, source.keyVault); prepareError != nil {
		return prepareError
	}
	if contextError := ctx.Err(); contextError != nil {
		return contextError
	}
	// From here on, the restore counts.
	if renameError := data.files.rename(filepath.Join(data.dataPath(asidePrefix+newPlan.ID), unfinishedName), data.dataPath(unfinishedName)); renameError != nil {
		return renameError
	}
	if finishError := data.finish(newPlan); finishError != nil {
		return fmt.Errorf("%w: %w", ErrUnfinished, finishError)
	}
	return nil
}

// requireFinished returns an error if an earlier swap isn't finished. Which data is which can't be
// told by its place then.
func (data *HubData) requireFinished() error {
	isUnfinished, inspectError := IsUnfinished(data.config.DataDirectory)
	if inspectError == nil && isUnfinished {
		return errors.New("an earlier restore isn't finished yet; the next start of the hub finishes it")
	}
	return inspectError
}

// NewerDataError is CheckSwappable's refusal of data that this version of the hub can't use.
type NewerDataError struct {
	// HubVersion is the version that the data is from.
	HubVersion string
}

// Error implements error.
func (dataError *NewerDataError) Error() string {
	return fmt.Sprintf("the data is from version %s of the hub, which is newer, and this version can't use it", dataError.HubVersion)
}

// CheckSwappable returns an error if a restore of source from the page has to be refused: Swap would,
// because of what is mounted, or of the hub's master key file, which it may have to replace. Or this
// version of the hub, which would start with the data, couldn't use it (*NewerDataError). Swap doesn't
// refuse that: after the command, the newer version can start. It changes nothing, and the hub's
// databases may be open: call it before they are closed for Swap.
func (data *HubData) CheckSwappable(source *Source) error {
	newestVersion, versionError := database.NewestVersion(database.MainMigrations())
	if versionError != nil {
		return versionError
	}
	if source.schemaVersion > newestVersion {
		return &NewerDataError{HubVersion: source.content.HubVersion}
	}
	_, planError := data.newPlan(source, Order{})
	return planError
}

// CheckReplacedRestorable returns the error with which ReplacedSource without a typed key, or
// CheckSwappable after it, would refuse the replaced data, or nil. It changes nothing. While the data
// is being deleted, the error can be that of what is left of it: FindReplacedData returns
// ErrNoReplacedData then, so call that one afterwards.
func (data *HubData) CheckReplacedRestorable(ctx context.Context) error {
	source, sourceError := data.ReplacedSource(ctx, nil)
	if sourceError != nil {
		return sourceError
	}
	return data.CheckSwappable(source)
}

// newPlan looks at what is there, and changes nothing.
func (data *HubData) newPlan(source *Source, order Order) (*plan, error) {
	isReplacedData := source.restoredID == ""
	newPlan := &plan{
		Restore:     Restore{ID: source.restoredID, Content: source.content, RestoredAt: data.config.Now().UTC(), Order: order},
		MasterKeyID: source.keyVault.MasterKeyID(), IsReplacedData: isReplacedData, RestoredRecord: source.record,
	}
	if isReplacedData {
		newPlan.ID = newID()
	}
	for _, name := range movedNames {
		isThere, inspectError := exists(data.dataPath(name))
		if inspectError != nil {
			return nil, inspectError
		}
		if !isThere {
			continue
		}
		newPlan.HasCurrentData = true
		isMountPoint, mountError := isMounted(data.dataPath(name))
		if mountError != nil {
			return nil, mountError
		}
		if isMountPoint {
			return nil, fmt.Errorf("%s is mounted itself, so it can't be moved: mount the whole data folder instead", name)
		}
	}
	awaited, awaitedError := data.readPlan(awaitedName)
	hasReplacedData, replacedError := exists(data.dataPath(ReplacedDataName))
	if inspectError := errors.Join(awaitedError, replacedError); inspectError != nil {
		return nil, inspectError
	}
	newPlan.IsCurrentLastWorking = newPlan.HasCurrentData && (awaited == nil || awaited.IsRestoredLastWorking)
	// The note beside the replaced data is from when it was replaced. The hub may have worked
	// with its current data since.
	newPlan.IsRestoredLastWorking = source.wasLastWorking && !newPlan.IsCurrentLastWorking
	newPlan.DiscardsCurrentData = hasReplacedData && !isReplacedData && !newPlan.IsCurrentLastWorking

	if isSameKey(data.currentKeyID(), newPlan.MasterKeyID) {
		return newPlan, nil
	}
	newPlan.ChangesKey = true
	if replaceError := data.CheckKeyReplaceable(newPlan.MasterKeyID); replaceError != nil {
		return nil, replaceError
	}
	return newPlan, nil
}

// CheckKeyReplaceable returns an error that wraps ErrKeyFileMounted if Swap can't give the hub
// another master key than its own. The error says that the user has to put the key with the ID
// neededID there, or one that isn't known if that is empty. Call it before asking somebody to type
// that key.
func (data *HubData) CheckKeyReplaceable(neededID string) error {
	isKeyMountPoint, mountError := isMounted(data.config.MasterKeyFile)
	switch {
	case mountError != nil || !isKeyMountPoint:
		return mountError
	case neededID == "":
		return fmt.Errorf("%w: put the master key there that the data needs", ErrKeyFileMounted)
	}
	return fmt.Errorf("%w: put the master key with the ID %s there", ErrKeyFileMounted, neededID)
}

// currentKeyID returns the ID of the hub's master key, or "" if there is no usable one: restoring
// is also for a hub that has lost its key.
func (data *HubData) currentKeyID() string {
	keyID, readError := vault.MasterKeyFileID(data.config.MasterKeyFile)
	if readError != nil {
		return ""
	}
	return keyID
}

// isSameKey reports whether two IDs are those of the same master key. As everywhere in the hub, the
// time that it takes doesn't say how much of them is the same.
func isSameKey(keyID, otherKeyID string) bool {
	return subtle.ConstantTimeCompare([]byte(keyID), []byte(otherKeyID)) == 1
}

// prepare writes everything that the swap needs under other names, and waits until it's on the
// disk. All that needs space is written here, so that the steps after the note only rename and
// delete.
func (data *HubData) prepare(ctx context.Context, newPlan *plan, keyVault *vault.Vault) error {
	asidePath := data.dataPath(asidePrefix + newPlan.ID)
	if createError := data.files.createFolder(asidePath); createError != nil {
		return createError
	}
	// Before the new master key: ClearAway goes by the name of this folder to find that.
	if syncError := data.files.syncFolder(data.config.DataDirectory); syncError != nil {
		return syncError
	}
	if newPlan.ChangesKey {
		if keyError := data.files.writeKeyFile(data.keyPath(newKeySuffix+newPlan.ID), keyVault); keyError != nil {
			return keyError
		}
		if syncError := data.files.syncFolder(filepath.Dir(data.config.MasterKeyFile)); syncError != nil {
			return syncError
		}
	}
	hubVersion, schemaVersion := data.currentVersions(ctx)
	replaced := &replacedNote{
		ReplacedAt: newPlan.RestoredAt, HubVersion: hubVersion, SchemaVersion: schemaVersion, MasterKeyID: data.currentKeyID(), WasLastWorking: newPlan.IsCurrentLastWorking,
	}
	if noteError := data.writeDocument(filepath.Join(asidePath, replacedNoteName), replaced); noteError != nil {
		return noteError
	}
	if planError := data.writeDocument(filepath.Join(asidePath, unfinishedName), newPlan); planError != nil {
		return planError
	}
	if syncError := data.files.syncFolder(asidePath); syncError != nil {
		return syncError
	}
	// The restored databases were synced as they were written, but their folder wasn't.
	return data.files.syncFolder(data.dataPath(newPlan.sourceName()))
}

// currentVersions returns the version of the hub that the current data is from, and the schema version
// of its main database. If the database is missing or doesn't tell, because it's damaged, for example,
// they are this program's version and 0: restoring is also for a hub in that state, so no error ends
// it here.
func (data *HubData) currentVersions(ctx context.Context) (hubVersion string, schemaVersion int64) {
	record, readError := data.currentRecord(ctx)
	if readError != nil {
		return data.config.HubVersion, 0
	}
	hubVersion = record.DataVersion()
	if !backup.IsHubVersion(hubVersion) {
		hubVersion = data.config.HubVersion
	}
	return hubVersion, record.SchemaVersion
}

// currentRecord returns what the hub's main database says about versions.
func (data *HubData) currentRecord(ctx context.Context) (database.VersionRecord, error) {
	pool, openError := database.OpenForReading(ctx, data.dataPath(mainDatabaseName))
	if openError != nil {
		return database.VersionRecord{}, openError
	}
	record, readError := database.ReadVersionRecord(ctx, pool)
	return record, errors.Join(readError, pool.Close())
}

// finish does the steps after the note, or what is left of them.
func (data *HubData) finish(unfinished *plan) error {
	asidePath := data.dataPath(asidePrefix + unfinished.ID)
	// The folder for the hub's old data gets another name, or is deleted, last of all that
	// happens to the data. Without it, all of that is done. The check matters if the replaced
	// data is restored: ReplacedDataName is what the old data is called at the end.
	isMoving, inspectError := exists(asidePath)
	if inspectError != nil {
		return inspectError
	}
	if isMoving {
		// The note came out of that folder. Until the disk has it, a power loss could leave
		// moved files without it.
		if syncError := data.files.syncMove(asidePath, data.config.DataDirectory); syncError != nil {
			return syncError
		}
		if moveError := data.moveData(unfinished, asidePath); moveError != nil {
			return moveError
		}
		if nameError := data.nameOldData(unfinished, asidePath); nameError != nil {
			return nameError
		}
	}
	if unfinished.ChangesKey {
		if keyError := data.changeKey(unfinished); keyError != nil {
			return keyError
		}
	}
	keyID, keyError := vault.MasterKeyFileID(data.config.MasterKeyFile)
	if keyError != nil {
		return fmt.Errorf("the restored data needs the master key with the ID %s: %w", unfinished.MasterKeyID, keyError)
	}
	if !isSameKey(keyID, unfinished.MasterKeyID) {
		return fmt.Errorf("the restored data needs the master key with the ID %s, and the hub's is %s: put the right one into the hub's master key file", unfinished.MasterKeyID, keyID)
	}
	// Before the note that the steps are to be done goes.
	if syncError := data.files.syncFolder(data.config.DataDirectory); syncError != nil {
		return syncError
	}
	if renameError := data.files.rename(data.dataPath(unfinishedName), data.dataPath(awaitedName)); renameError != nil {
		return renameError
	}
	return data.files.syncFolder(data.config.DataDirectory)
}

// moveData moves the hub's data into the folder at asidePath, and the restored data into its
// place.
//
// The first of the restored files to be moved is the main database, and only once the disk has
// that all of the old ones are gone. So as long as that one is still in its folder, whatever is
// in the hub's place is old, and after that, it's restored.
func (data *HubData) moveData(unfinished *plan, asidePath string) error {
	sourcePath, dataDirectory := data.dataPath(unfinished.sourceName()), data.config.DataDirectory
	hasSource, inspectError := exists(sourcePath)
	if inspectError != nil || !hasSource {
		return inspectError
	}
	restoredMainPath := filepath.Join(sourcePath, mainDatabaseName)
	isOldInPlace, inspectError := exists(restoredMainPath)
	if inspectError != nil {
		return inspectError
	}
	if isOldInPlace {
		if moveError := data.files.moveAll(dataDirectory, asidePath); moveError != nil {
			return moveError
		}
		if renameError := data.files.rename(restoredMainPath, data.dataPath(mainDatabaseName)); renameError != nil {
			return renameError
		}
	}
	// Also if it was moved before: the interruption may have come before this.
	if syncError := data.files.syncMove(sourcePath, dataDirectory); syncError != nil {
		return syncError
	}
	if moveError := data.files.moveAll(sourcePath, dataDirectory); moveError != nil {
		return moveError
	}
	if removeError := data.files.remove(filepath.Join(sourcePath, replacedNoteName)); removeError != nil {
		return removeError
	}
	if removeError := data.files.remove(sourcePath); removeError != nil {
		return removeError
	}
	// Otherwise a power loss could bring this folder back when the folder at asidePath, which
	// says that there is something to do about it, is gone.
	return data.files.syncFolder(dataDirectory)
}

// nameOldData gives the folder at asidePath, with the data that the hub had, the name that says
// what it is from now on. It's the last step of all that happens to the data.
func (data *HubData) nameOldData(unfinished *plan, asidePath string) error {
	switch {
	case !unfinished.HasCurrentData:
		if removeError := data.files.remove(filepath.Join(asidePath, replacedNoteName)); removeError != nil {
			return removeError
		}
		return data.files.remove(asidePath)
	case unfinished.DiscardsCurrentData:
		return data.files.rename(asidePath, data.dataPath(outdatedPrefix+unfinished.ID))
	}
	hasReplacedData, inspectError := exists(data.dataPath(ReplacedDataName))
	if inspectError != nil {
		return inspectError
	}
	if hasReplacedData {
		// Not deleted yet: if the restored data doesn't work, somebody may need it.
		if renameError := data.files.rename(data.dataPath(ReplacedDataName), data.dataPath(outdatedPrefix+unfinished.ID)); renameError != nil {
			return renameError
		}
	}
	return data.files.rename(asidePath, data.dataPath(ReplacedDataName))
}

// changeKey puts the prepared master key in the place of the hub's, which is kept under another
// name.
func (data *HubData) changeKey(unfinished *plan) error {
	keyFolder, newKeyPath := filepath.Dir(data.config.MasterKeyFile), data.keyPath(newKeySuffix+unfinished.ID)
	hasNewKey, inspectError := exists(newKeyPath)
	if inspectError != nil {
		return inspectError
	}
	if hasNewKey {
		if keepError := data.keepOldKey(unfinished.ID); keepError != nil {
			return keepError
		}
		// Otherwise a power loss could leave the new key in the place of the old one, and the
		// old one nowhere.
		if syncError := data.files.syncFolder(keyFolder); syncError != nil {
			return syncError
		}
		if renameError := data.files.rename(newKeyPath, data.config.MasterKeyFile); renameError != nil {
			return renameError
		}
	}
	// There is one if the hub had this key before. It's the hub's again.
	if removeError := data.files.remove(data.keyPath(replacedKeySuffix + unfinished.MasterKeyID)); removeError != nil {
		return removeError
	}
	// Before the note of the restore goes, which has these steps done again. It's in the data
	// folder, which can be on another disk.
	return data.files.syncFolder(keyFolder)
}

// keepOldKey renames the hub's master key file, if there is one. The replaced data finds it by
// the ID of the key.
func (data *HubData) keepOldKey(restoreID string) error {
	hasOldKey, inspectError := exists(data.config.MasterKeyFile)
	if inspectError != nil || !hasOldKey {
		return inspectError
	}
	oldKeyPath := data.keyPath(unusableKeySuffix + restoreID)
	if oldKeyID := data.currentKeyID(); oldKeyID != "" {
		oldKeyPath = data.keyPath(replacedKeySuffix + oldKeyID)
	}
	return data.files.rename(data.config.MasterKeyFile, oldKeyPath)
}

// IsUnfinished reports whether a swap in dataDirectory was interrupted after its note was in
// place: until FinishSwap has finished it, the databases there can be a mixture. It's false if
// the folder is missing. A hub in its container asks before it says that its data is missing.
func IsUnfinished(dataDirectory string) (bool, error) {
	return exists(filepath.Join(dataDirectory, unfinishedName))
}

// FinishSwap finishes a swap that was interrupted, if there is one, and reports whether there
// was. Call it at each start, before anything else looks at the hub's data or its master key,
// with no database open. After an error, the data can be a mixture and mustn't be used. The next
// call goes on from there.
func (data *HubData) FinishSwap(ctx context.Context) (wasUnfinished bool, finishError error) {
	unfinished, readError := data.readPlan(unfinishedName)
	if readError != nil || unfinished == nil {
		return false, readError
	}
	unlock, lockError := data.lockForMoving(ctx)
	if lockError != nil {
		return true, fmt.Errorf("finishing a restore that was interrupted: %w", lockError)
	}
	defer unlock()
	if stepError := data.finish(unfinished); stepError != nil {
		return true, fmt.Errorf("finishing a restore that was interrupted: %w", stepError)
	}
	return true, nil
}

// readPlan returns the plan in the file called name in the data folder, or nil if there is no
// such file.
func (data *HubData) readPlan(name string) (*plan, error) {
	var stored plan
	readError := readDocument(data.dataPath(name), &stored)
	if errors.Is(readError, fs.ErrNotExist) {
		return nil, nil
	}
	if errors.Is(readError, errDamaged) {
		// It was on the disk before it got its name, so only a failing disk leaves this.
		return nil, fmt.Errorf("the file %s in the data folder is %w. So the hub can't tell how far a restore got. Nothing was changed. To get the hub back, restore a backup into an empty data folder", name, readError)
	}
	if readError != nil {
		return nil, fmt.Errorf("reading %s in the data folder: %w", name, readError)
	}
	return &stored, nil
}

// ClearAway deletes what interrupted restores left that never counted, and goes on with deleting
// data where that was interrupted. Call it at each start, after FinishSwap. After an error, all
// that is left takes up space, but does no harm, and the next call tries again.
func (data *HubData) ClearAway() error {
	isUnfinished, inspectError := IsUnfinished(data.config.DataDirectory)
	if inspectError != nil || isUnfinished {
		return inspectError
	}
	entries, listError := os.ReadDir(data.config.DataDirectory)
	if listError != nil {
		return fmt.Errorf("looking in the data folder for what interrupted restores left: %w", backup.WithoutPath(listError))
	}
	var clearErrors []error
	for _, entry := range entries {
		path := data.dataPath(entry.Name())
		if _, isRestored := idAfter(restoredPrefix, entry.Name()); isRestored {
			clearErrors = append(clearErrors, data.files.removeAll(path))
		}
		if restoreID, isAside := idAfter(asidePrefix, entry.Name()); isAside {
			clearErrors = append(clearErrors, data.removePrepared(path, restoreID))
		}
		if _, isDeleted := idAfter(deletedPrefix, entry.Name()); isDeleted {
			clearErrors = append(clearErrors, data.deleteSet(path))
		}
	}
	return errors.Join(clearErrors...)
}

// removePrepared deletes what prepare has written. The folder at asidePath goes last, since it
// leads to the rest. It has none of the hub's data as long as the swap didn't count, so it's
// deleted only if it's empty by then.
func (data *HubData) removePrepared(asidePath, restoreID string) error {
	newKeyPath := data.keyPath(newKeySuffix + restoreID)
	hasNewKey, inspectError := exists(newKeyPath)
	if inspectError != nil {
		return inspectError
	}
	if hasNewKey {
		if removeError := data.files.remove(newKeyPath); removeError != nil {
			return removeError
		}
		// Otherwise a power loss could leave a master key that nothing leads to any more.
		if syncError := data.files.syncFolder(filepath.Dir(newKeyPath)); syncError != nil {
			return syncError
		}
	}
	for _, name := range []string{unfinishedName, replacedNoteName} {
		if removeError := data.files.remove(filepath.Join(asidePath, name)); removeError != nil {
			return removeError
		}
	}
	return data.files.remove(asidePath)
}
