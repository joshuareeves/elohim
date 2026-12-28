package restore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"elohim/internal/hub/backup"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

// operationKind is what a file operation does.
type operationKind string

const (
	renameOperation       operationKind = "rename"
	createFolderOperation operationKind = "create folder"
	createFileOperation   operationKind = "create file"
	// writeKeyFileOperation creates a master key file, writes it, syncs it and closes it.
	writeKeyFileOperation operationKind = "write key file"
	// copyDatabaseOperation creates a file and writes the copy of a database into it.
	copyDatabaseOperation operationKind = "copy database"
	writeFileOperation    operationKind = "write file"
	syncFileOperation     operationKind = "sync file"
	closeFileOperation    operationKind = "close file"
	syncFolderOperation   operationKind = "sync folder"
	removeOperation       operationKind = "remove"
	removeAllOperation    operationKind = "remove all"
)

// fileOperation is one change to the files, or the sync of one.
type fileOperation struct {
	kind operationKind
	path string
	// newPath is only set for a renameOperation.
	newPath string
}

// fileOperations are the changes that a restore makes to files, each through run, so that a test
// can interrupt or fail every single one. Their errors say what failed, without a path.
type fileOperations struct {
	// carryOut does each operation by calling change, and returns its error. That is all in the
	// hub. A test can fail the operation instead, or end before, after or in the middle of it.
	carryOut func(operation fileOperation, change func() error) error
}

func newFileOperations() fileOperations {
	return fileOperations{carryOut: func(_ fileOperation, change func() error) error { return change() }}
}

func (operations fileOperations) run(operation fileOperation, change func() error) error {
	return backup.WithoutPath(operations.carryOut(operation, change))
}

// rename moves what is at path to newPath, which has to be on the same file system. A file that
// is there already is replaced.
func (operations fileOperations) rename(path, newPath string) error {
	renameError := operations.run(fileOperation{kind: renameOperation, path: path, newPath: newPath}, func() error { return os.Rename(path, newPath) })
	if renameError != nil {
		return fmt.Errorf("moving %s: %w", filepath.Base(path), renameError)
	}
	return nil
}

// createFolder creates a folder for the hub's user only.
func (operations fileOperations) createFolder(path string) error {
	createError := operations.run(fileOperation{kind: createFolderOperation, path: path}, func() error { return os.Mkdir(path, 0o700) })
	if createError != nil {
		return fmt.Errorf("creating the folder %s: %w", filepath.Base(path), createError)
	}
	return nil
}

// writeFile creates a file at path with content, for the hub's user only, and waits until it's on
// the disk. There may be no file yet. After an error there can be one.
func (operations fileOperations) writeFile(path string, content []byte) error {
	var file *os.File
	createError := operations.run(fileOperation{kind: createFileOperation, path: path}, func() (openError error) {
		file, openError = os.OpenFile(filepath.Clean(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		return openError
	})
	if createError != nil {
		return fmt.Errorf("creating %s: %w", filepath.Base(path), createError)
	}
	fillError := operations.run(fileOperation{kind: writeFileOperation, path: path}, func() error {
		_, writeError := file.Write(content)
		return writeError
	})
	if fillError == nil {
		fillError = operations.run(fileOperation{kind: syncFileOperation, path: path}, file.Sync)
	}
	closeError := operations.run(fileOperation{kind: closeFileOperation, path: path}, file.Close)
	if storeError := errors.Join(fillError, closeError); storeError != nil {
		return fmt.Errorf("writing %s: %w", filepath.Base(path), storeError)
	}
	return nil
}

// writeKeyFile is writeFile for a file with keyVault's master key. It's one operation, since the
// vault, which doesn't hand out the key, does all of its steps. An interruption can come between
// them too.
func (operations fileOperations) writeKeyFile(path string, keyVault *vault.Vault) error {
	writeError := operations.run(fileOperation{kind: writeKeyFileOperation, path: path}, func() error { return keyVault.WriteMasterKeyFile(path) })
	if writeError != nil {
		return fmt.Errorf("writing %s: %w", filepath.Base(path), writeError)
	}
	return nil
}

// copyDatabase writes a copy of the database at path, which nobody may be writing to, to a new file at
// newPath, for the hub's user only, and waits until it's on the disk. It doesn't change the original.
// database.IsUnreadable is true for the error if that is damaged. There is no new file then. SQLite
// keeps its temporary files in temporaryFolder (database.KeepTemporaryFilesIn).
func (operations fileOperations) copyDatabase(ctx context.Context, path, newPath, temporaryFolder string) error {
	copyError := operations.run(fileOperation{kind: copyDatabaseOperation, path: newPath}, func() error { return writeDatabaseCopy(ctx, path, newPath, temporaryFolder) })
	if copyError != nil {
		return database.WithoutPath(copyError)
	}
	syncError := operations.run(fileOperation{kind: syncFileOperation, path: newPath}, func() error { return database.SyncPath(newPath) })
	if syncError != nil {
		return fmt.Errorf("storing %s: %w", filepath.Base(newPath), syncError)
	}
	return nil
}

func writeDatabaseCopy(ctx context.Context, path, newPath, temporaryFolder string) (copyError error) {
	pool, openError := database.OpenForReading(ctx, path)
	if openError != nil {
		return openError
	}
	defer func() { copyError = errors.Join(copyError, pool.Close()) }()
	if temporaryFilesError := database.KeepTemporaryFilesIn(ctx, pool, temporaryFolder); temporaryFilesError != nil {
		return temporaryFilesError
	}
	return database.WriteCopy(ctx, pool, filepath.Dir(newPath), filepath.Base(newPath))
}

// syncFolder waits until the disk has which names are in the folder at path.
func (operations fileOperations) syncFolder(path string) error {
	syncError := operations.run(fileOperation{kind: syncFolderOperation, path: path}, func() error { return database.SyncPath(path) })
	if syncError != nil {
		return fmt.Errorf("storing what is in the folder %s: %w", filepath.Base(path), syncError)
	}
	return nil
}

// remove deletes the file or the empty folder at path, if there is one.
func (operations fileOperations) remove(path string) error {
	removeError := operations.run(fileOperation{kind: removeOperation, path: path}, func() error { return os.Remove(path) })
	if removeError != nil && !errors.Is(removeError, fs.ErrNotExist) {
		return fmt.Errorf("deleting %s: %w", filepath.Base(path), removeError)
	}
	return nil
}

// removeAll deletes what is at path, if there is anything, with all that is in it.
func (operations fileOperations) removeAll(path string) error {
	removeError := operations.run(fileOperation{kind: removeAllOperation, path: path}, func() error { return os.RemoveAll(path) })
	if removeError != nil {
		return fmt.Errorf("deleting %s: %w", filepath.Base(path), removeError)
	}
	return nil
}

// moveAll moves what is there of movedNames from one folder to another, and waits until that is
// on the disk.
func (operations fileOperations) moveAll(folder, newFolder string) error {
	for _, name := range movedNames {
		path := filepath.Join(folder, name)
		isThere, inspectError := exists(path)
		if inspectError != nil {
			return inspectError
		}
		if !isThere {
			continue
		}
		if renameError := operations.rename(path, filepath.Join(newFolder, name)); renameError != nil {
			return renameError
		}
	}
	return operations.syncMove(folder, newFolder)
}

// syncMove waits until the disk has what was moved from one folder to another. The new folder
// goes first: a file system that doesn't store both names in one step could otherwise lose the
// file in a power loss.
func (operations fileOperations) syncMove(folder, newFolder string) error {
	if syncError := operations.syncFolder(newFolder); syncError != nil {
		return syncError
	}
	return operations.syncFolder(folder)
}

// exists reports whether there is anything at path, also a link that leads nowhere.
func exists(path string) (bool, error) {
	_, inspectError := os.Lstat(path)
	if errors.Is(inspectError, fs.ErrNotExist) {
		return false, nil
	}
	if inspectError != nil {
		return false, fmt.Errorf("looking for %s: %w", filepath.Base(path), backup.WithoutPath(inspectError))
	}
	return true, nil
}

// folderSize returns the size of all files in the folder at path, or 0 if there is none.
func folderSize(path string) (size int64, sizeError error) {
	walkError := filepath.WalkDir(path, func(_ string, entry fs.DirEntry, entryError error) error {
		if entryError != nil || entry.IsDir() {
			return entryError
		}
		details, inspectError := entry.Info()
		if inspectError == nil {
			size += details.Size()
		}
		return inspectError
	})
	if walkError != nil && !errors.Is(walkError, fs.ErrNotExist) {
		return 0, fmt.Errorf("reading the size of %s: %w", filepath.Base(path), backup.WithoutPath(walkError))
	}
	return size, nil
}
