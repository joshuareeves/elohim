package backup

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

// Config is what makeCopies needs of the hub.
type Config struct {
	// DataDirectory is the hub's data folder, which also gets the copies.
	DataDirectory string
	// KeyVault makes the seal.
	KeyVault *vault.Vault
	// HubVersion is the version that the backup is named after: version.String().
	HubVersion string
	// Now is time.Now outside tests.
	Now func() time.Time
}

// databaseCopies are the databases of a backup that isn't written yet, in a folder of their own
// in the hub's data folder. Whoever has them calls write, which also deletes them.
type databaseCopies struct {
	// folder has the name of the backup, with .copies at the end instead of .tar
	// (copiesFolderPattern).
	folder   string
	manifest Manifest
	// manifestDocument is the content of manifest.json.
	manifestDocument []byte
	keyVault         *vault.Vault
}

// partialSuffix is what the name of a backup has at its end as long as it's written.
const partialSuffix = ".partial"

// makeCopies is the first half of a backup: it copies the databases of a hub into its
// data folder, each as it is at one moment. The hub can be in use: it goes on reading and
// writing. Call write on the result for the second half, which needs none of the
// databases any more. Only one backup may be under way at a time.
//
// The audit log is copied after the main database. Since the hub audits a change before
// it commits it, every change in the one copy has its entry in the other.
//
// It returns an error, before it copies anything, if the data folder's disk has too little
// space. After any error, also one from ctx, none of the copies is left.
func makeCopies(ctx context.Context, config Config, includesHistory bool) (_ *databaseCopies, copyError error) {
	sources := []copySource{
		{name: mainDatabaseName, migrations: database.MainMigrations()},
		{name: auditDatabaseName, migrations: database.AuditMigrations()},
	}
	if includesHistory {
		sources = append(sources, copySource{name: metricsDatabaseName, migrations: database.MetricsMigrations()})
	}
	manifest := Manifest{
		FormatVersion: formatVersion, HubVersion: config.HubVersion, CreatedAt: config.Now().UTC().Truncate(time.Second),
		MasterKeyID: config.KeyVault.MasterKeyID(), Databases: make([]Database, 0, len(sources)),
	}
	if spaceError := checkSpaceForCopies(ctx, config.DataDirectory, sources); spaceError != nil {
		return nil, spaceError
	}

	folder := filepath.Join(config.DataDirectory, manifest.baseName()+".copies")
	if createError := os.Mkdir(folder, 0o700); createError != nil {
		return nil, fmt.Errorf("creating the folder for the copies of the databases: %w", WithoutPath(createError))
	}
	defer func() {
		if copyError != nil {
			copyError = errors.Join(copyError, removeCopies(folder))
		}
	}()
	for _, source := range sources {
		copiedDatabase, databaseError := source.copyInto(ctx, config.DataDirectory, folder)
		if databaseError != nil {
			return nil, fmt.Errorf("copying %s: %w", source.name, databaseError)
		}
		manifest.Databases = append(manifest.Databases, copiedDatabase)
	}
	manifestDocument, encodeError := manifest.encode()
	if encodeError != nil {
		return nil, encodeError
	}
	return &databaseCopies{folder: folder, manifest: manifest, manifestDocument: manifestDocument, keyVault: config.KeyVault}, nil
}

// copySource is a database that makeCopies copies.
type copySource struct {
	name string
	// migrations are those of its schema.
	migrations fs.FS
}

// checkSpaceForCopies returns an error if there is too little space in dataDirectory for
// copies of sources, which are there.
func checkSpaceForCopies(ctx context.Context, dataDirectory string, sources []copySource) error {
	var copiesSize int64
	for _, source := range sources {
		size, sizeError := source.size(ctx, dataDirectory)
		if sizeError != nil {
			return fmt.Errorf("reading the size of %s: %w", source.name, sizeError)
		}
		copiesSize += size
	}
	if spaceError := checkFreeSpace(dataDirectory, copiesSize, spareSpace); spaceError != nil {
		return fmt.Errorf("checking the space in the data folder for copies of the databases: %w", spaceError)
	}
	return nil
}

// size returns the most that a copy of the database can take up. It asks SQLite, since a
// part of the database may still be in the file beside it. Never open the file itself
// here: closing it would end the locks that SQLite holds on it for the whole program.
func (source copySource) size(ctx context.Context, dataDirectory string) (size int64, sizeError error) {
	pool, openError := database.OpenExisting(ctx, filepath.Join(dataDirectory, source.name))
	if openError != nil {
		return 0, openError
	}
	defer func() { sizeError = errors.Join(sizeError, pool.Close()) }()
	scanError := pool.QueryRowContext(ctx, "SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()").Scan(&size)
	return size, scanError
}

// copyInto copies the database from dataDirectory into folder. It opens the database for
// itself: the hub's own connections, one of which does all the writing of the history,
// stay free.
func (source copySource) copyInto(ctx context.Context, dataDirectory, folder string) (_ Database, copyError error) {
	pool, openError := database.OpenExisting(ctx, filepath.Join(dataDirectory, source.name))
	if openError != nil {
		return Database{}, openError
	}
	defer func() { copyError = errors.Join(copyError, pool.Close()) }()
	if writeError := database.WriteCopy(ctx, pool, folder, source.name); writeError != nil {
		return Database{}, writeError
	}
	copyPath := filepath.Join(folder, source.name)
	schemaVersion, versionError := source.copiedVersion(ctx, copyPath)
	if versionError != nil {
		return Database{}, versionError
	}
	copyDetails, inspectError := os.Stat(copyPath)
	if inspectError != nil {
		return Database{}, fmt.Errorf("reading the size of the copy: %w", WithoutPath(inspectError))
	}
	return Database{Name: source.name, Size: copyDetails.Size(), SchemaVersion: schemaVersion}, nil
}

// copiedVersion returns the schema version of the copy at copyPath.
func (source copySource) copiedVersion(ctx context.Context, copyPath string) (schemaVersion int64, versionError error) {
	pool, openError := database.OpenExisting(ctx, copyPath)
	if openError != nil {
		return 0, openError
	}
	defer func() { versionError = errors.Join(versionError, pool.Close()) }()
	schemaVersion, _, versionError = database.SchemaVersions(ctx, pool, source.migrations)
	return schemaVersion, versionError
}

// write is the second half of a backup: it writes the backup into use's folder and returns
// it. Until the backup is complete, and safely on the disk, its name ends in .partial. It
// never replaces a file.
//
// The copies are deleted in any case, so call it only once, and also if the backup isn't
// wanted any more, with a ctx that has ended. After an error it leaves nothing of the backup
// either, unless the error says that this failed too. Then the record of the partial file
// stays, so that the next start of the hub tries again (Folder.DeletePartialFiles). It
// returns an error, before it writes anything, if the folder's disk says that it has too
// little space.
//
// If the folder is on a share that hangs, so does write, whatever happens to ctx. Use
// Folder.Backup, which doesn't wait for it.
func (copies *databaseCopies) write(ctx context.Context, use *folderUse) (File, error) {
	name := copies.manifest.fileName()
	writtenPath, writeError := copies.writeFile(ctx, use, filepath.Join(use.folder, name))
	if writeError == nil {
		writeError = copies.remove(use)
	}
	if writeError == nil {
		writeError = use.finish()
	}
	if writeError == nil {
		return File{Name: name, Manifest: copies.manifest, Size: copies.manifest.archiveSize(int64(len(copies.manifestDocument)))}, nil
	}
	if writtenPath != "" {
		if removeError := removeWritten(use, writtenPath); removeError != nil {
			copiesError := use.run(func() error { return deleteDatabases(copies.folder) })
			return File{}, errors.Join(writeError, removeError, copiesError)
		}
	}
	return File{}, errors.Join(writeError, copies.remove(use))
}

// writeFile writes the backup to path. It returns where there is something of the backup,
// also after an error, or "" if there is nothing.
func (copies *databaseCopies) writeFile(ctx context.Context, use *folderUse, path string) (writtenPath string, writeError error) {
	partialPath := path + partialSuffix
	isCreated, partialError := copies.writePartial(ctx, use, partialPath)
	if partialError != nil && !isCreated {
		return "", partialError
	}
	if partialError != nil {
		return partialPath, partialError
	}
	if nameError := giveName(ctx, use, partialPath, path); nameError != nil {
		return partialPath, nameError
	}
	// So that a backup that was given up during the rename is deleted at once.
	if contextError := ctx.Err(); contextError != nil {
		return path, fmt.Errorf("finishing the backup: %w", contextError)
	}
	return path, syncFolder(use)
}

// writePartial writes the whole backup to a new file at partialPath. isCreated is whether
// there is one now that this backup has created, also after an error.
func (copies *databaseCopies) writePartial(ctx context.Context, use *folderUse, partialPath string) (isCreated bool, writeError error) {
	spaceError := use.run(func() error {
		return checkFreeSpace(use.folder, copies.manifest.archiveSize(int64(len(copies.manifestDocument))), 0)
	})
	if spaceError != nil {
		return false, fmt.Errorf("checking the space in the folder of the backup: %w", spaceError)
	}
	if contextError := ctx.Err(); contextError != nil {
		return false, fmt.Errorf("creating the file of the backup: %w", contextError)
	}
	// Of two hubs that write a backup of the same name, one fails here, or in giveName if
	// the other has just finished: that one had this file until its own had the name.
	partialFile, createError := use.createFile(partialPath)
	if createError != nil {
		return false, fmt.Errorf("creating the file of the backup: %w", createError)
	}
	if recordError := copies.recordPartial(use); recordError != nil {
		return true, errors.Join(recordError, partialFile.Close())
	}
	if fillError := copies.fill(ctx, partialFile); fillError != nil {
		// Not "writing": it can also be a copy that couldn't be read.
		return true, fmt.Errorf("making the file of the backup: %w", fillError)
	}
	return true, nil
}

// createFile creates a file at path, readable and writable by its owner only, and returns
// an error if there is anything at path.
func (use *folderUse) createFile(path string) (*pathlessFile, error) {
	file := &pathlessFile{use: use}
	createError := use.run(func() (operationError error) {
		file.file, operationError = os.OpenFile(filepath.Clean(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		return operationError
	})
	if createError != nil {
		return nil, createError
	}
	return file, nil
}

// openFile opens the file or the folder at path for reading.
func (use *folderUse) openFile(path string) (*pathlessFile, error) {
	file := &pathlessFile{use: use}
	openError := use.run(func() (operationError error) {
		file.file, operationError = os.Open(filepath.Clean(path))
		return operationError
	})
	if openError != nil {
		return nil, openError
	}
	return file, nil
}

// fill writes the backup to file, waits until it's on the disk, and closes file, also
// after an error.
func (copies *databaseCopies) fill(ctx context.Context, file *pathlessFile) error {
	if archiveError := copies.writeArchive(ctx, file); archiveError != nil {
		return errors.Join(archiveError, file.Close())
	}
	return errors.Join(file.Sync(), file.Close())
}

// writeArchive writes the content of the backup to destination.
func (copies *databaseCopies) writeArchive(ctx context.Context, destination *pathlessFile) error {
	if contextError := ctx.Err(); contextError != nil {
		return contextError
	}
	seal, sealError := copies.keyVault.NewBackupSeal()
	if sealError != nil {
		return sealError
	}
	archive := tar.NewWriter(io.MultiWriter(destination, seal))
	if headerError := archive.WriteHeader(copies.manifest.entryHeader(manifestName, int64(len(copies.manifestDocument)))); headerError != nil {
		return headerError
	}
	if _, writeError := archive.Write(copies.manifestDocument); writeError != nil {
		return writeError
	}
	for _, copiedDatabase := range copies.manifest.Databases {
		if databaseError := copies.addDatabase(ctx, destination.use, archive, copiedDatabase); databaseError != nil {
			return fmt.Errorf("adding %s: %w", copiedDatabase.Name, databaseError)
		}
	}
	// The seal covers everything up to here, its own header included.
	if headerError := archive.WriteHeader(copies.manifest.entryHeader(sealName, vault.BackupSealSize)); headerError != nil {
		return headerError
	}
	if _, writeError := archive.Write(seal.Sum()); writeError != nil {
		return writeError
	}
	return archive.Close()
}

// addDatabase adds the copy of a database to archive.
func (copies *databaseCopies) addDatabase(ctx context.Context, use *folderUse, archive *tar.Writer, copiedDatabase Database) (addError error) {
	copyFile, openError := use.openFile(filepath.Join(copies.folder, copiedDatabase.Name))
	if openError != nil {
		return fmt.Errorf("opening the copy: %w", openError)
	}
	defer func() { addError = errors.Join(addError, copyFile.Close()) }()
	if headerError := archive.WriteHeader(copies.manifest.entryHeader(copiedDatabase.Name, copiedDatabase.Size)); headerError != nil {
		return headerError
	}
	return copyExactly(ctx, archive, copyFile, copiedDatabase.Size)
}

// giveName renames the complete backup at partialPath to path, unless there is a file
// already or ctx has ended.
func giveName(ctx context.Context, use *folderUse, partialPath, path string) error {
	// A rename would replace the file, and not every share or drive can do it otherwise.
	inspectError := use.run(func() error {
		_, operationError := os.Lstat(path)
		return operationError
	})
	if inspectError == nil {
		return fmt.Errorf("finishing the backup: there is one of the same name: %w", fs.ErrExist)
	}
	if !errors.Is(inspectError, fs.ErrNotExist) {
		return fmt.Errorf("looking for a backup of the same name: %w", inspectError)
	}
	// After Lstat, which can hang until the backup was given up.
	if contextError := ctx.Err(); contextError != nil {
		return fmt.Errorf("finishing the backup: %w", contextError)
	}
	if renameError := use.run(func() error { return os.Rename(partialPath, path) }); renameError != nil {
		return fmt.Errorf("giving the backup its name: %w", renameError)
	}
	return nil
}

// syncFolder has the disk of use's folder store which files are in the folder.
func syncFolder(use *folderUse) error {
	folder, openError := use.openFile(use.folder)
	if openError != nil {
		return fmt.Errorf("opening the folder of the backup: %w", openError)
	}
	syncError := folder.Sync()
	if errors.Is(syncError, syscall.EINVAL) {
		syncError = nil // some file systems can't do it for a folder
	}
	if storeError := errors.Join(syncError, folder.Close()); storeError != nil {
		return fmt.Errorf("storing the name of the backup: %w", storeError)
	}
	return nil
}

// remove deletes the copies, and with them the record of the partial file.
func (copies *databaseCopies) remove(use *folderUse) error {
	return use.run(func() error { return removeCopies(copies.folder) })
}

func removeCopies(folder string) error {
	if removeError := os.RemoveAll(folder); removeError != nil {
		return fmt.Errorf("deleting the copies of the databases: %w", WithoutPath(removeError))
	}
	return nil
}

func removeWritten(use *folderUse, path string) error {
	if removeError := use.run(func() error { return os.Remove(path) }); removeError != nil {
		return fmt.Errorf("deleting what was written of the backup: %w", removeError)
	}
	return nil
}
