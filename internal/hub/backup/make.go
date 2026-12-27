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

// Config is what MakeCopies needs of the hub.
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

// Copies are the databases of a backup that isn't written yet, in a folder of their own
// in the hub's data folder. Whoever has them calls Write, which also deletes them.
type Copies struct {
	// folder has the name of the backup, with .copies at the end instead of .tar.
	folder   string
	manifest Manifest
	// manifestDocument is the content of manifest.json.
	manifestDocument []byte
	keyVault         *vault.Vault
}

// partialSuffix is what the name of a backup has at its end as long as it's written.
const partialSuffix = ".partial"

// MakeCopies is the first half of a backup: it copies the databases of a hub into its
// data folder, each as it is at one moment. The hub can be in use: it goes on reading and
// writing. Call Write on the result for the second half, which needs none of the
// databases any more. Only one backup may be under way at a time.
//
// The audit log is copied after the main database. Since the hub audits a change before
// it commits it, every change in the one copy has its entry in the other.
//
// It returns an error, before it copies anything, if the data folder's disk has too little
// space. After any error, also one from ctx, none of the copies is left.
func MakeCopies(ctx context.Context, config Config, includesHistory bool) (_ *Copies, copyError error) {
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
		return nil, fmt.Errorf("creating the folder for the copies of the databases: %w", withoutPath(createError))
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
	return &Copies{folder: folder, manifest: manifest, manifestDocument: manifestDocument, keyVault: config.KeyVault}, nil
}

// copySource is a database that MakeCopies copies.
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
		return Database{}, fmt.Errorf("reading the size of the copy: %w", withoutPath(inspectError))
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

// Write is the second half of a backup: it writes the backup into folder and returns it.
// Until the backup is complete, and safely on the disk, its name ends in .partial. It
// never replaces a file.
//
// The copies are deleted in any case, so call it only once, and also if the backup isn't
// wanted any more, with a ctx that has ended. After an error it leaves no partial file
// either, unless the error says that this failed too. It returns an error, before it
// writes anything, if folder's disk says that it has too little space.
//
// If folder is on a share that hangs, so does Write, whatever happens to ctx.
func (copies *Copies) Write(ctx context.Context, folder string) (File, error) {
	name := copies.manifest.fileName()
	path := filepath.Join(folder, name)
	partialPath := path + partialSuffix
	partialError := copies.writePartial(ctx, folder, partialPath)
	removeError := removeCopies(copies.folder)
	if partialError != nil {
		return File{}, errors.Join(partialError, removeError)
	}
	// Before the backup gets its name, so that no failure is left for afterwards but one
	// of the folder itself.
	if removeError != nil {
		return File{}, errors.Join(removeError, removeWritten(partialPath))
	}
	if nameError := giveName(ctx, partialPath, path); nameError != nil {
		return File{}, errors.Join(nameError, removeWritten(partialPath))
	}
	if syncError := syncFolder(folder); syncError != nil {
		return File{}, errors.Join(syncError, removeWritten(path))
	}
	return File{Name: name, Manifest: copies.manifest}, nil
}

// writePartial writes the whole backup to a new file at partialPath, in folder. After an
// error there is none.
func (copies *Copies) writePartial(ctx context.Context, folder, partialPath string) error {
	if spaceError := checkFreeSpace(folder, copies.manifest.archiveSize(int64(len(copies.manifestDocument))), 0); spaceError != nil {
		return fmt.Errorf("checking the space in the folder of the backup: %w", spaceError)
	}
	// Of two hubs that write a backup of the same name, one fails here, or in giveName if
	// the other has just finished: that one had this file until its own had the name.
	partialFile, createError := os.OpenFile(filepath.Clean(partialPath), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if createError != nil {
		return fmt.Errorf("creating the file of the backup: %w", withoutPath(createError))
	}
	if fillError := copies.fill(ctx, &pathlessFile{file: partialFile}); fillError != nil {
		// Not "writing": it can also be a copy that couldn't be read.
		return errors.Join(fmt.Errorf("making the file of the backup: %w", fillError), removeWritten(partialPath))
	}
	return nil
}

// fill writes the backup to file, waits until it's on the disk, and closes file, also
// after an error.
func (copies *Copies) fill(ctx context.Context, file *pathlessFile) error {
	if archiveError := copies.writeArchive(ctx, file); archiveError != nil {
		return errors.Join(archiveError, file.Close())
	}
	return errors.Join(file.Sync(), file.Close())
}

// writeArchive writes the content of the backup to destination.
func (copies *Copies) writeArchive(ctx context.Context, destination io.Writer) error {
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
		if databaseError := copies.addDatabase(ctx, archive, copiedDatabase); databaseError != nil {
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
func (copies *Copies) addDatabase(ctx context.Context, archive *tar.Writer, copiedDatabase Database) (addError error) {
	openedFile, openError := os.Open(filepath.Join(copies.folder, copiedDatabase.Name))
	if openError != nil {
		return fmt.Errorf("opening the copy: %w", withoutPath(openError))
	}
	copyFile := &pathlessFile{file: openedFile}
	defer func() { addError = errors.Join(addError, copyFile.Close()) }()
	if headerError := archive.WriteHeader(copies.manifest.entryHeader(copiedDatabase.Name, copiedDatabase.Size)); headerError != nil {
		return headerError
	}
	return copyExactly(ctx, archive, copyFile, copiedDatabase.Size)
}

// giveName renames the complete backup at partialPath to path, unless there is a file
// already or ctx has ended.
func giveName(ctx context.Context, partialPath, path string) error {
	if contextError := ctx.Err(); contextError != nil {
		return fmt.Errorf("finishing the backup: %w", contextError)
	}
	// A rename would replace the file, and not every share or drive can do it otherwise.
	_, inspectError := os.Lstat(path)
	if inspectError == nil {
		return fmt.Errorf("finishing the backup: there is one of the same name: %w", fs.ErrExist)
	}
	if !errors.Is(inspectError, fs.ErrNotExist) {
		return fmt.Errorf("looking for a backup of the same name: %w", withoutPath(inspectError))
	}
	if renameError := os.Rename(partialPath, path); renameError != nil {
		return fmt.Errorf("giving the backup its name: %w", withoutPath(renameError))
	}
	return nil
}

// syncFolder has folder's disk store which files are in folder.
func syncFolder(folder string) error {
	handle, openError := os.Open(filepath.Clean(folder))
	if openError != nil {
		return fmt.Errorf("opening the folder of the backup: %w", withoutPath(openError))
	}
	syncError := withoutPath(handle.Sync())
	if errors.Is(syncError, syscall.EINVAL) {
		syncError = nil // some file systems can't do it for a folder
	}
	if storeError := errors.Join(syncError, withoutPath(handle.Close())); storeError != nil {
		return fmt.Errorf("storing the name of the backup: %w", storeError)
	}
	return nil
}

func removeCopies(folder string) error {
	if removeError := os.RemoveAll(folder); removeError != nil {
		return fmt.Errorf("deleting the copies of the databases: %w", withoutPath(removeError))
	}
	return nil
}

func removeWritten(path string) error {
	if removeError := os.Remove(path); removeError != nil {
		return fmt.Errorf("deleting what was written of the backup: %w", withoutPath(removeError))
	}
	return nil
}
