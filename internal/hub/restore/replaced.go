package restore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"elohim/internal/hub/vault"
)

var (
	// ErrNoReplacedData is for restoring or deleting the replaced data if there is none.
	ErrNoReplacedData = errors.New("there is no data that a restore has replaced")
	// ErrKeyNeeded is for replaced data that needs another master key than the hub's, which
	// isn't in the folder of the hub's either.
	ErrKeyNeeded = errors.New("the replaced data needs another master key")
)

// KeyNeededError is ErrKeyNeeded with the ID of the key.
type KeyNeededError struct {
	// MasterKeyID is empty if the hub had no usable key when the data was replaced.
	MasterKeyID string
}

// Error implements error.
func (neededError *KeyNeededError) Error() string {
	if neededError.MasterKeyID == "" {
		return fmt.Sprintf("%v: the hub had none when the data was replaced, and has none now", ErrKeyNeeded)
	}
	return fmt.Sprintf("%v, the one with the ID %s", ErrKeyNeeded, neededError.MasterKeyID)
}

// Unwrap returns ErrKeyNeeded.
func (neededError *KeyNeededError) Unwrap() error { return ErrKeyNeeded }

// replacedNoteName is a file beside data that a restore has replaced, with a replacedNote.
const replacedNoteName = "replaced.json"

// replacedNote is what there is to know about replaced data without opening its databases, which
// may be damaged.
type replacedNote struct {
	ReplacedAt time.Time `json:"replacedAt"`
	// HubVersion is the version of the program that replaced it.
	HubVersion string `json:"hubVersion"`
	// MasterKeyID is the ID of the key that the hub had with this data, or "" if there was no
	// usable one. If it isn't the hub's any more, its file has the key's ID in its name
	// (replacedKeySuffix).
	MasterKeyID string `json:"masterKeyId"`
	// WasLastWorking is plan.IsCurrentLastWorking of the swap that replaced the data.
	WasLastWorking bool `json:"wasLastWorking"`
}

// ReplacedData is the data that the last restore has replaced.
type ReplacedData struct {
	ReplacedAt time.Time
	// HubVersion is the version of the program that replaced it.
	HubVersion string
	// Size is the size of all its files in bytes.
	Size int64
	// IsLastWorking is whether this is the last data that the hub has worked with, because no
	// start has worked with the restored data yet: it can be the only copy that works. Say so
	// before anybody deletes it.
	IsLastWorking bool
}

// FindReplacedData returns the replaced data in dataDirectory, or an error that wraps
// ErrNoReplacedData. Any other error says why the hub can't use the data, such as a damaged note. It
// only reads, so it needs no HubData, and a hub may be running.
func FindReplacedData(dataDirectory string) (ReplacedData, error) {
	folder := filepath.Join(dataDirectory, ReplacedDataName)
	note, noteError := readReplacedNote(folder)
	if errors.Is(noteError, fs.ErrNotExist) {
		return ReplacedData{}, ErrNoReplacedData
	}
	if noteError != nil {
		return ReplacedData{}, noteError
	}
	size, sizeError := folderSize(folder)
	if sizeError != nil {
		return ReplacedData{}, sizeError
	}
	isLastWorking, inspectError := isLastThatWorked(dataDirectory, note)
	if inspectError != nil {
		return ReplacedData{}, inspectError
	}
	return ReplacedData{ReplacedAt: note.ReplacedAt, HubVersion: note.HubVersion, Size: size, IsLastWorking: isLastWorking}, nil
}

// isLastThatWorked returns ReplacedData.IsLastWorking for the replaced data in dataDirectory with this
// note. The note alone doesn't tell: it's from when the data was replaced, and the hub may have
// worked with the restored data since.
func isLastThatWorked(dataDirectory string, note replacedNote) (bool, error) {
	if !note.WasLastWorking {
		return false, nil
	}
	return exists(filepath.Join(dataDirectory, awaitedName))
}

// readReplacedNote returns the note beside the replaced data in folder. The error wraps
// fs.ErrNotExist if there is none, and errDamaged if it's damaged. Then it tells the user to delete
// the folder: nothing else leads to the data's key, so the hub can neither restore nor delete it.
func readReplacedNote(folder string) (replacedNote, error) {
	var note replacedNote
	readError := readDocument(filepath.Join(folder, replacedNoteName), &note)
	if errors.Is(readError, errDamaged) {
		return replacedNote{}, fmt.Errorf(
			"the replaced data in the folder %s can be neither restored nor deleted by the hub; delete this folder in the data folder by hand: its file %s is %w",
			filepath.Base(folder), replacedNoteName, readError)
	}
	if readError != nil {
		return replacedNote{}, fmt.Errorf("reading %s: %w", replacedNoteName, readError)
	}
	return note, nil
}

// ReplacedSource returns the replaced data for Swap, which puts it back in the place of the hub's
// data. It takes the master key that the hub had with it: the hub's current one, the one that is
// kept beside that, or typedKey, the vault with a key that the user has typed, which is nil if
// there is none. Without the right one it returns a *KeyNeededError, and without any replaced
// data ErrNoReplacedData.
//
// If it isn't known which key the hub had, because it had lost it, it takes typedKey or the hub's
// current one. The hub's next start then checks whether that one fits.
func (data *HubData) ReplacedSource(ctx context.Context, typedKey *vault.Vault) (*Source, error) {
	folder := data.dataPath(ReplacedDataName)
	note, noteError := readReplacedNote(folder)
	if errors.Is(noteError, fs.ErrNotExist) {
		return nil, ErrNoReplacedData
	}
	if noteError != nil {
		return nil, noteError
	}
	hasMainDatabase, inspectError := exists(filepath.Join(folder, mainDatabaseName))
	if inspectError != nil {
		return nil, inspectError
	}
	if !hasMainDatabase {
		return nil, fmt.Errorf("the replaced data has no %s, so a hub couldn't start with it", mainDatabaseName)
	}
	keyVault, keyError := data.findKey(ctx, note.MasterKeyID, typedKey)
	if keyError != nil {
		return nil, keyError
	}
	return &Source{
		content:  Content{BackupName: ReplacedDataName, CreatedAt: note.ReplacedAt, HubVersion: note.HubVersion},
		keyVault: keyVault, wasLastWorking: note.WasLastWorking,
	}, nil
}

// findKey returns a vault with the master key that has this ID, or with any if wantedID is empty:
// typedKey, the hub's own, or one that a restore has replaced.
func (data *HubData) findKey(ctx context.Context, wantedID string, typedKey *vault.Vault) (*vault.Vault, error) {
	if typedKey != nil && (wantedID == "" || isSameKey(typedKey.MasterKeyID(), wantedID)) {
		return typedKey, nil
	}
	keyFile := data.config.MasterKeyFile
	if wantedID != "" && !isSameKey(data.currentKeyID(), wantedID) {
		keyFile = data.keyPath(replacedKeySuffix + wantedID)
	}
	keyVault, openError := vault.OpenExisting(ctx, nil, keyFile)
	if errors.Is(openError, vault.ErrMasterKeyMissing) {
		return nil, &KeyNeededError{MasterKeyID: wantedID}
	}
	return keyVault, openError
}

// DeleteReplacedData deletes the replaced data, with its master key if that isn't the hub's. If a
// restore hasn't been confirmed yet, it also deletes the data that would go then. It returns
// ErrNoReplacedData if there is none. The data can't be restored any more once this has begun. If
// it's interrupted, or fails, the next ClearAway goes on with it. Nothing is deleted if the note
// beside the data is damaged.
func (data *HubData) DeleteReplacedData() error {
	names, checkError := data.replacedNames()
	if checkError != nil {
		return checkError
	}
	deletedPaths := make([]string, 0, len(names))
	for _, name := range names {
		deletedPath := data.dataPath(deletedPrefix + newID())
		if renameError := data.files.rename(data.dataPath(name), deletedPath); renameError != nil {
			return renameError
		}
		deletedPaths = append(deletedPaths, deletedPath)
	}
	// Otherwise a power loss could bring back a part of the data under its old name.
	if syncError := data.files.syncFolder(data.config.DataDirectory); syncError != nil {
		return syncError
	}
	for _, deletedPath := range deletedPaths {
		if deleteError := data.deleteSet(deletedPath); deleteError != nil {
			return deleteError
		}
	}
	return nil
}

// CheckReplacedDeletable returns the error with which DeleteReplacedData would refuse before it
// deletes anything, or nil. Call it before saying that the data is about to be deleted, or how.
func (data *HubData) CheckReplacedDeletable() error {
	_, checkError := data.replacedNames()
	return checkError
}

// replacedNames returns the names of the folders that DeleteReplacedData deletes, or the error with
// which it refuses.
func (data *HubData) replacedNames() ([]string, error) {
	if finishedError := data.requireFinished(); finishedError != nil {
		return nil, finishedError
	}
	outdatedNames, listError := data.namesWith(outdatedPrefix)
	if listError != nil {
		return nil, listError
	}
	hasReplacedData, inspectError := exists(data.dataPath(ReplacedDataName))
	if inspectError != nil {
		return nil, inspectError
	}
	if !hasReplacedData {
		return nil, ErrNoReplacedData
	}
	names := make([]string, 0, len(outdatedNames)+1)
	names = append(append(names, outdatedNames...), ReplacedDataName)
	// deleteSet needs the notes to find the keys. With a damaged one, it couldn't come to an end,
	// and by then the data would have lost the name that the user can find it by.
	for _, name := range names {
		if _, noteError := readReplacedNote(data.dataPath(name)); noteError != nil && !errors.Is(noteError, fs.ErrNotExist) {
			return nil, noteError
		}
	}
	return names, nil
}

// deleteSet deletes the data in folder, then the master key that only this data needed, and last
// the note that leads to that key. So the key is never gone before the data.
func (data *HubData) deleteSet(folder string) error {
	note, noteError := readReplacedNote(folder)
	if noteError != nil && !errors.Is(noteError, fs.ErrNotExist) {
		return noteError
	}
	for _, name := range movedNames {
		if removeError := data.files.removeAll(filepath.Join(folder, name)); removeError != nil {
			return removeError
		}
	}
	if note.MasterKeyID != "" {
		if keyError := data.deleteReplacedKey(folder, note.MasterKeyID); keyError != nil {
			return keyError
		}
	}
	return data.files.removeAll(folder)
}

// deleteReplacedKey deletes the master key with this ID from beside the hub's, unless it isn't
// there or the replaced data needs it. folder is where the data was that needed it so far.
func (data *HubData) deleteReplacedKey(folder, keyID string) error {
	keyPath := data.keyPath(replacedKeySuffix + keyID)
	hasKey, inspectError := exists(keyPath)
	if inspectError != nil || !hasKey {
		return inspectError
	}
	remainingNote, noteError := readReplacedNote(data.dataPath(ReplacedDataName))
	if noteError != nil && !errors.Is(noteError, fs.ErrNotExist) {
		return noteError
	}
	if isSameKey(remainingNote.MasterKeyID, keyID) {
		return nil
	}
	if syncError := data.files.syncFolder(folder); syncError != nil {
		return syncError
	}
	if removeError := data.files.remove(keyPath); removeError != nil {
		return removeError
	}
	return data.files.syncFolder(filepath.Dir(keyPath))
}

// AwaitedRestore returns the restore that no start of the hub has worked with yet, or nil if there
// is none. The hub's start does its part of it then, and calls Confirm.
func (data *HubData) AwaitedRestore() (*Restore, error) {
	awaited, readError := data.readPlan(awaitedName)
	if readError != nil || awaited == nil {
		return nil, readError
	}
	return &awaited.Restore, nil
}

// Confirm says that the hub works with the restored data. Only now is the data deleted that an
// earlier restore had replaced: what the last one has replaced stays, until the next. Without a
// restore to confirm, it only deletes what an earlier call has left.
//
// Call it as late in the hub's start as anything can still fail. After an error the hub can go
// on: the next start tries again, which doesn't help if the note beside the data is damaged.
func (data *HubData) Confirm() error {
	isAwaited, inspectError := exists(data.dataPath(awaitedName))
	if inspectError != nil {
		return inspectError
	}
	if isAwaited {
		// First, and on the disk: if the rest fails, a restore from the running hub still has to
		// find that its data has worked, or would discard it.
		if removeError := data.files.remove(data.dataPath(awaitedName)); removeError != nil {
			return removeError
		}
		if syncError := data.files.syncFolder(data.config.DataDirectory); syncError != nil {
			return syncError
		}
	}
	outdatedNames, listError := data.namesWith(outdatedPrefix)
	if listError != nil {
		return listError
	}
	for _, name := range outdatedNames {
		if deleteError := data.deleteSet(data.dataPath(name)); deleteError != nil {
			return deleteError
		}
	}
	return nil
}
