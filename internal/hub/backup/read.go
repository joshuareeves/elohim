package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"elohim/internal/hub/vault"
)

// read reads the backup called name in use's folder, writes its databases into destination
// under their own names, and returns its manifest. Folder.Read says the rest.
//
// If the folder is on a share that hangs, so does read, whatever happens to ctx.
func (use *folderUse) read(ctx context.Context, name, destination string, keyVault *vault.Vault) (Manifest, error) {
	if !IsFileName(name) {
		return Manifest{}, errNoFileName
	}
	file, openError := use.openOrdinaryFile(filepath.Join(use.folder, name))
	if openError != nil {
		return Manifest{}, fmt.Errorf("opening the backup: %w", openError)
	}
	var destinationRoot *os.Root
	openRootError := use.run(func() (operationError error) {
		destinationRoot, operationError = os.OpenRoot(destination)
		return operationError
	})
	if openRootError != nil {
		return Manifest{}, errors.Join(fmt.Errorf("opening the folder for the databases of the backup: %w", openRootError), file.Close())
	}
	defer func() { _ = destinationRoot.Close() }()
	manifest, writtenNames, readError := use.unpack(ctx, file, name, destinationRoot, keyVault)
	// Here and above, a failure to close loses nothing: what was read has its seal, and what
	// was written is closed by unpackDatabase. The backup is closed before finish, which
	// nothing that can hang may follow.
	_ = file.Close()
	if readError == nil {
		readError = use.finish()
	}
	if readError != nil {
		for _, writtenName := range writtenNames {
			if removeError := use.run(func() error { return destinationRoot.Remove(writtenName) }); removeError != nil {
				readError = errors.Join(readError, fmt.Errorf("deleting what was read of the backup: %w", removeError))
			}
		}
		return Manifest{}, readError
	}
	return manifest, nil
}

// unpack writes the databases of the backup called name, which it reads from file, into
// destination, and returns its manifest. writtenNames are the files that it created there,
// also after an error.
func (use *folderUse) unpack(
	ctx context.Context, file *pathlessFile, name string, destination *os.Root, keyVault *vault.Vault,
) (_ Manifest, writtenNames []string, readError error) {
	seal, sealError := keyVault.NewBackupSeal()
	if sealError != nil {
		return Manifest{}, nil, sealError
	}
	// What is read is what is sealed, whatever happens to the file meanwhile.
	sealedContent := io.TeeReader(file, seal)

	manifest, manifestSize, manifestError := readManifest(sealedContent, name)
	if manifestError != nil {
		return Manifest{}, nil, manifestError
	}
	if versionError := manifest.checkVersions(); versionError != nil {
		return Manifest{}, nil, versionError
	}
	if keyError := manifest.checkKey(keyVault.MasterKeyID()); keyError != nil {
		return Manifest{}, nil, keyError
	}
	details, inspectError := file.Inspect()
	if inspectError != nil {
		return Manifest{}, nil, fmt.Errorf("reading the size of the backup: %w", inspectError)
	}
	// So the sizes in the manifest are no larger than what somebody really stored, but for
	// the holes in a file.
	if details.Size() != manifest.archiveSize(manifestSize) {
		return Manifest{}, nil, fmt.Errorf("%w: it has %d bytes, and its manifest says %d", ErrDamaged, details.Size(), manifest.archiveSize(manifestSize))
	}
	spaceError := use.run(func() error { return checkFreeSpace(destination.Name(), details.Size(), spareSpace) })
	if spaceError != nil {
		return Manifest{}, nil, fmt.Errorf("checking the space on the hub's disk for the databases of the backup: %w", spaceError)
	}

	writtenNames = make([]string, 0, len(manifest.Databases))
	for _, databaseEntry := range manifest.Databases {
		if contextError := ctx.Err(); contextError != nil {
			return Manifest{}, writtenNames, fmt.Errorf("creating %s: %w", databaseEntry.Name, contextError)
		}
		databaseFile := &pathlessFile{use: use}
		createError := use.run(func() (operationError error) {
			databaseFile.file, operationError = destination.OpenFile(databaseEntry.Name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			return operationError
		})
		if createError != nil {
			return Manifest{}, writtenNames, fmt.Errorf("creating %s: %w", databaseEntry.Name, createError)
		}
		writtenNames = append(writtenNames, databaseEntry.Name)
		if unpackError := unpackDatabase(ctx, databaseFile, sealedContent, databaseEntry); unpackError != nil {
			return Manifest{}, writtenNames, unpackError
		}
	}
	return manifest, writtenNames, checkEnd(file, sealedContent, seal)
}

// readManifest reads the first entry of the backup called name from source, and returns
// its manifest and the size of manifest.json. Its error wraps ErrDamaged unless it's
// source that failed.
func readManifest(source io.Reader, name string) (_ Manifest, size int64, readError error) {
	size, headerError := readEntryHeader(source, manifestName)
	if headerError != nil {
		return Manifest{}, 0, headerError
	}
	if size > maximumManifestSize {
		return Manifest{}, 0, fmt.Errorf("%w: its manifest is too large", ErrDamaged)
	}
	document := make([]byte, size+paddingSize(size))
	if contentError := readFully(source, document); contentError != nil {
		return Manifest{}, 0, contentError
	}
	manifest, parseError := parseManifest(document[:size])
	if parseError != nil {
		return Manifest{}, 0, fmt.Errorf("%w: %w", ErrDamaged, parseError)
	}
	if manifest.fileName() != name {
		return Manifest{}, 0, fmt.Errorf("%w: its name isn't the one that it was made with", ErrDamaged)
	}
	return manifest, size, nil
}

// readEntryHeader reads the header of the next entry from source, which has to be an
// ordinary file called wantName, and returns the size of its content. It takes exactly
// one block, so an entry that has more in front of it, as some kinds of tar do for long
// names, isn't one of a backup.
func readEntryHeader(source io.Reader, wantName string) (size int64, headerError error) {
	block := make([]byte, blockSize)
	if blockError := readFully(source, block); blockError != nil {
		return 0, blockError
	}
	// The reader's error is left out, since it may quote the block.
	header, parseError := tar.NewReader(bytes.NewReader(block)).Next()
	if parseError != nil || header.Typeflag != tar.TypeReg || header.Name != wantName {
		return 0, fmt.Errorf("%w: it doesn't have %s where that belongs", ErrDamaged, wantName)
	}
	return header.Size, nil
}

// unpackDatabase writes the next entry of source, which has to be databaseEntry's, to file,
// waits until it's on the disk, and closes file, also after an error.
func unpackDatabase(ctx context.Context, file *pathlessFile, source io.Reader, databaseEntry Database) error {
	if copyError := copyDatabase(ctx, file, source, databaseEntry); copyError != nil {
		return errors.Join(copyError, file.Close())
	}
	if storeError := errors.Join(file.Sync(), file.Close()); storeError != nil {
		return fmt.Errorf("storing %s: %w", databaseEntry.Name, storeError)
	}
	return nil
}

// copyDatabase copies the content of the next entry of source, which has to be
// databaseEntry's, to destination.
func copyDatabase(ctx context.Context, destination io.Writer, source io.Reader, databaseEntry Database) error {
	if headerError := checkEntryHeader(source, databaseEntry.Name, databaseEntry.Size); headerError != nil {
		return headerError
	}
	contentError := copyExactly(ctx, destination, source, databaseEntry.Size)
	if errors.Is(contentError, io.ErrUnexpectedEOF) {
		return errEndsTooEarly
	}
	if contentError != nil {
		return fmt.Errorf("unpacking %s: %w", databaseEntry.Name, contentError)
	}
	return readFully(source, make([]byte, paddingSize(databaseEntry.Size)))
}

// checkEntryHeader reads the header of the next entry from source and returns an error
// unless it's an ordinary file called name of this size.
func checkEntryHeader(source io.Reader, name string, size int64) error {
	headerSize, headerError := readEntryHeader(source, name)
	if headerError != nil {
		return headerError
	}
	if headerSize != size {
		return fmt.Errorf("%w: the size of %s isn't the one in its manifest", ErrDamaged, name)
	}
	return nil
}

// checkEnd reads the last entry of a backup, its seal, and returns an error unless it
// fits what was read from sealedContent, which reads from file and writes to seal, and
// nothing follows.
func checkEnd(file, sealedContent io.Reader, seal *vault.BackupSeal) error {
	if headerError := checkEntryHeader(sealedContent, sealName, vault.BackupSealSize); headerError != nil {
		return headerError
	}
	storedSeal := make([]byte, vault.BackupSealSize)
	if sealError := readFully(file, storedSeal); sealError != nil {
		return sealError
	}
	if !seal.Fits(storedSeal) {
		return fmt.Errorf("%w: its seal doesn't fit", ErrDamaged)
	}
	const endSize = blockSize - vault.BackupSealSize + archiveEndSize
	// One more than there may be.
	end, endError := io.ReadAll(io.LimitReader(file, endSize+1))
	if endError != nil {
		return fmt.Errorf("reading the end of the backup: %w", endError)
	}
	if !bytes.Equal(end, make([]byte, endSize)) {
		return fmt.Errorf("%w: something follows its seal", ErrDamaged)
	}
	return nil
}

// errNoFileName is for the name of a backup that none can have.
var errNoFileName = fmt.Errorf("the name isn't one of a backup: %w", fs.ErrNotExist)

// errEndsTooEarly is for a backup with less in it than its beginning says.
var errEndsTooEarly = fmt.Errorf("%w: it ends too early", ErrDamaged)

// readFully fills content from source.
func readFully(source io.Reader, content []byte) error {
	_, readError := io.ReadFull(source, content)
	if errors.Is(readError, io.EOF) || errors.Is(readError, io.ErrUnexpectedEOF) {
		return errEndsTooEarly
	}
	if readError != nil {
		return fmt.Errorf("reading the backup: %w", readError)
	}
	return nil
}
