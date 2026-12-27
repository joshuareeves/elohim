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

// Read reads the backup called name in folder, writes its databases into destination
// under their own names, and returns its manifest. The databases are only to be used once
// Read has returned them: until then they may be anybody's. destination is a folder that
// nobody but the hub can write to, without files of these names.
//
// It refuses a backup with an error that wraps ErrDamaged, ErrOtherKey or ErrNewer, and
// returns one that wraps fs.ErrNotExist if there is none of this name. No error repeats
// the name or a path. Before it writes anything it checks that destination's disk has the
// space. After any error, also one from ctx, nothing that it wrote is left.
//
// If folder is on a share that hangs, so does Read, whatever happens to ctx.
func Read(ctx context.Context, folder, name, destination string, keyVault *vault.Vault) (_ Manifest, readError error) {
	if !fileNamePattern.MatchString(name) {
		return Manifest{}, fmt.Errorf("the name isn't one of a backup: %w", fs.ErrNotExist)
	}
	file, openError := openOrdinaryFile(filepath.Join(folder, name))
	if openError != nil {
		return Manifest{}, fmt.Errorf("opening the backup: %w", openError)
	}
	// Here and below, a failure to close loses nothing: what was read has its seal, and what
	// was written is closed by unpackDatabase.
	defer func() { _ = file.Close() }()
	seal, sealError := keyVault.NewBackupSeal()
	if sealError != nil {
		return Manifest{}, sealError
	}
	// What is read is what is sealed, whatever happens to the file meanwhile.
	sealedContent := io.TeeReader(file, seal)

	manifest, manifestSize, manifestError := readManifest(sealedContent, name)
	if manifestError != nil {
		return Manifest{}, manifestError
	}
	if versionError := manifest.checkVersions(); versionError != nil {
		return Manifest{}, versionError
	}
	if keyError := manifest.checkKey(keyVault); keyError != nil {
		return Manifest{}, keyError
	}
	details, inspectError := file.Inspect()
	if inspectError != nil {
		return Manifest{}, fmt.Errorf("reading the size of the backup: %w", inspectError)
	}
	// So the sizes in the manifest are no larger than what somebody really stored, but for
	// the holes in a file.
	if details.Size() != manifest.archiveSize(manifestSize) {
		return Manifest{}, fmt.Errorf("%w: it has %d bytes, and its manifest says %d", ErrDamaged, details.Size(), manifest.archiveSize(manifestSize))
	}
	if spaceError := checkFreeSpace(destination, details.Size(), spareSpace); spaceError != nil {
		return Manifest{}, fmt.Errorf("checking the space on the hub's disk for the databases of the backup: %w", spaceError)
	}

	destinationRoot, openRootError := os.OpenRoot(destination)
	if openRootError != nil {
		return Manifest{}, fmt.Errorf("opening the folder for the databases of the backup: %w", withoutPath(openRootError))
	}
	writtenNames := make([]string, 0, len(manifest.Databases))
	defer func() {
		if readError != nil {
			for _, writtenName := range writtenNames {
				readError = errors.Join(readError, destinationRoot.Remove(writtenName))
			}
		}
		_ = destinationRoot.Close()
	}()
	for _, databaseEntry := range manifest.Databases {
		databaseFile, createError := destinationRoot.OpenFile(databaseEntry.Name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if createError != nil {
			return Manifest{}, fmt.Errorf("creating %s: %w", databaseEntry.Name, withoutPath(createError))
		}
		writtenNames = append(writtenNames, databaseEntry.Name)
		if unpackError := unpackDatabase(ctx, &pathlessFile{file: databaseFile}, sealedContent, databaseEntry); unpackError != nil {
			return Manifest{}, unpackError
		}
	}
	if endError := checkEnd(file, sealedContent, seal); endError != nil {
		return Manifest{}, endError
	}
	return manifest, nil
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
