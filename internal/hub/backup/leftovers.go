package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

// copiesFolderPattern matches the names of the folders that makeCopies creates. The part in
// brackets is the name of the backup without its .tar.
var copiesFolderPattern = regexp.MustCompile(`^(` + baseNamePattern + `)\.copies$`)

// partialRecordName is the name of an empty file beside the copies of the databases. It's
// there once this hub has created the partial file of the backup, which nothing in the
// folder of the backups tells: another hub that shares the folder can be writing one of the
// same name.
const partialRecordName = "partial-file-created"

// recordPartial notes that the partial file of the backup is this hub's.
func (copies *databaseCopies) recordPartial(use *folderUse) error {
	record, createError := use.createFile(filepath.Join(copies.folder, partialRecordName))
	if createError == nil {
		createError = errors.Join(record.Sync(), record.Close())
	}
	if createError != nil {
		return fmt.Errorf("noting in the data folder that the file of the backup is this hub's: %w", createError)
	}
	return nil
}

// interruptedBackup is what is left of a backup in the hub's data folder.
type interruptedBackup struct {
	// copiesFolder is the folder that the copies of the databases were in.
	copiesFolder string
	// partialName is the name of the file that the backup was written to.
	partialName string
	// hasPartial is whether this hub created that file.
	hasPartial bool
}

// interruptedBackups returns what is left of backups in dataDirectory.
func interruptedBackups(dataDirectory string) ([]interruptedBackup, error) {
	entries, listError := os.ReadDir(dataDirectory)
	if listError != nil {
		return nil, fmt.Errorf("looking in the data folder for what interrupted backups left: %w", withoutPath(listError))
	}
	var interrupted []interruptedBackup
	for _, entry := range entries {
		nameParts := copiesFolderPattern.FindStringSubmatch(entry.Name())
		if nameParts == nil {
			continue
		}
		folder := filepath.Join(dataDirectory, entry.Name())
		_, inspectError := os.Lstat(filepath.Join(folder, partialRecordName))
		if inspectError != nil && !errors.Is(inspectError, fs.ErrNotExist) {
			return nil, fmt.Errorf("looking in the data folder for what an interrupted backup left: %w", withoutPath(inspectError))
		}
		interrupted = append(interrupted, interruptedBackup{
			copiesFolder: folder, partialName: nameParts[1] + fileNameEnding + partialSuffix, hasPartial: inspectError == nil,
		})
	}
	return interrupted, nil
}

// DeleteLeftoverCopies deletes the copies of databases that interrupted backups left in the
// hub's data folder. Call it at each start of the hub, before anything there needs the
// space, and DeletePartialFiles after it.
func (folder *Folder) DeleteLeftoverCopies() error {
	interrupted, findError := interruptedBackups(folder.config.DataDirectory)
	if findError != nil {
		return findError
	}
	deleteErrors := make([]error, 0, len(interrupted))
	for _, backup := range interrupted {
		if backup.hasPartial {
			deleteErrors = append(deleteErrors, deleteDatabases(backup.copiesFolder))
		} else {
			deleteErrors = append(deleteErrors, removeCopies(backup.copiesFolder))
		}
	}
	return errors.Join(deleteErrors...)
}

// deleteDatabases deletes everything in the folder of a backup's copies but the record of its
// partial file.
func deleteDatabases(copiesFolder string) error {
	entries, listError := os.ReadDir(copiesFolder)
	if listError != nil && !errors.Is(listError, fs.ErrNotExist) {
		return fmt.Errorf("deleting the copies of the databases: %w", withoutPath(listError))
	}
	for _, entry := range entries {
		if entry.Name() == partialRecordName {
			continue
		}
		if removeError := removeCopies(filepath.Join(copiesFolder, entry.Name())); removeError != nil {
			return removeError
		}
	}
	return nil
}

// DeletePartialFiles deletes the files in the folder of the backups that interrupted backups
// of this hub left there, and never one of another hub. Call it once at each start of the
// hub, in the background: the folder can be on a share that is slow. If the share hangs, it
// gives up like Backup, and it ends soon after ctx.
//
// It touches the folder only if there is something to delete. What it can't delete, for
// example because the share isn't mounted, the next start tries again. If no folder is set up
// (StateNotSetUp), that isn't an error: the files are deleted once it is again.
//
// Its file operations run apart (runApart), so nothing waits for a share that hangs.
func (folder *Folder) DeletePartialFiles(ctx context.Context) error {
	interrupted, findError := interruptedBackups(folder.config.DataDirectory)
	if findError != nil {
		return findError
	}
	recorded := make([]interruptedBackup, 0, len(interrupted))
	for _, backup := range interrupted {
		if backup.hasPartial {
			recorded = append(recorded, backup)
		}
	}
	if len(recorded) == 0 || folder.config.Path == "" {
		return nil
	}
	use, useError := folder.beginUse()
	if useError != nil {
		return useError
	}
	return folder.runApart(ctx, use, func(workContext context.Context) error {
		isSetUp, setUpError := folder.isSetUp(use)
		if setUpError != nil || !isSetUp {
			return setUpError
		}
		// In place of a share that isn't mounted there is a folder that the hub can't write
		// to. The files aren't in it, and aren't gone.
		if accessError := use.run(func() error { return checkWritable(use.folder) }); accessError != nil {
			return fmt.Errorf("asking whether the hub can write to the folder of the backups: %w", accessError)
		}
		for _, backup := range recorded {
			if contextError := workContext.Err(); contextError != nil {
				return fmt.Errorf("deleting the files that interrupted backups left in the folder of the backups: %w", contextError)
			}
			if removeError := removeWritten(use, filepath.Join(use.folder, backup.partialName)); removeError != nil && !errors.Is(removeError, fs.ErrNotExist) {
				return removeError
			}
			if recordError := use.run(func() error { return removeCopies(backup.copiesFolder) }); recordError != nil {
				return recordError
			}
		}
		return nil
	})
}
