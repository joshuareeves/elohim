package vault

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// masterKeySize is the master key's length: an AES-256 key.
const masterKeySize = 32

// masterKeyPrefix starts every master key file; the version follows it.
const masterKeyPrefix = "elohim-master-key-"

// masterKeyVersion is the only file format version this hub reads and writes.
const masterKeyVersion = "v1"

// temporaryKeyPattern names the files that become a master key file, for
// os.CreateTemp.
const temporaryKeyPattern = ".master.key-*"

// maxMasterKeyFileSize caps how much of the file is read. A v1 file is under
// 70 bytes; anything far larger isn't a master key.
const maxMasterKeyFileSize = 1024

// versionPattern is what a version looks like. Only a version that matches is
// named in an error, so no other part of the file is ever echoed.
var versionPattern = regexp.MustCompile(`^v[0-9]{1,4}$`)

// masterKeyIDPattern matches the IDs that newMasterKey makes.
var masterKeyIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// Errors from Open and CheckMasterKey about the master key file, one per way it can be
// unusable. Compare with errors.Is; the wrapping error names the file and
// says how to fix it.
var (
	ErrMasterKeyMissing     = errors.New("master key file missing")
	ErrMasterKeyPermissions = errors.New("master key file accessible to group or others")
	ErrMasterKeyFormat      = errors.New("master key file has an invalid format")
	ErrMasterKeyVersion     = errors.New("master key file has an unsupported version")
	ErrMasterKeyMismatch    = errors.New("master key doesn't match the stored secrets")
)

// masterKey is the key that wraps every data key. It leaves the package only
// in a master key file (writeMasterKeyFile, Vault.WriteMasterKeyFile), and
// nothing exported returns its bytes.
type masterKey struct {
	material []byte
	// id is a short hash of material, stored with every wrapped data key.
	id string
}

// Format prints only the key's ID, so the key can't reach a log line or an
// error message through fmt (%v, %+v, %#v and every other verb).
func (key masterKey) Format(state fmt.State, _ rune) {
	// fmt.Formatter has no way to report a write error.
	_, _ = fmt.Fprintf(state, "master key %s", key.id)
}

// LogValue logs only the key's ID.
func (key masterKey) LogValue() slog.Value {
	return slog.StringValue("master key " + key.id)
}

func newMasterKey(key []byte) masterKey {
	digest := sha256.Sum256(key)
	// 8 bytes tell keys apart; revealing them says nothing usable about a
	// 256-bit random key.
	return masterKey{material: key, id: hex.EncodeToString(digest[:8])}
}

// readMasterKeyFile reads and checks an existing master key file. It returns
// os.ErrNotExist (wrapped) when there's no file. Errors never contain the
// file's contents.
func readMasterKeyFile(path string) (_ masterKey, readError error) {
	file, openError := os.Open(filepath.Clean(path))
	if openError != nil {
		return masterKey{}, fmt.Errorf("opening the master key file %s: %w", path, openError)
	}
	defer func() {
		if closeError := file.Close(); closeError != nil {
			readError = errors.Join(readError, fmt.Errorf("closing the master key file %s: %w", path, closeError))
		}
	}()

	// Checked on the open file, so it's the same file that gets read.
	fileDetails, inspectError := file.Stat()
	if inspectError != nil {
		return masterKey{}, fmt.Errorf("checking the master key file %s: %w", path, inspectError)
	}
	if !fileDetails.Mode().IsRegular() {
		return masterKey{}, fmt.Errorf("%w: %s is not a regular file (a directory, device or socket?); point ELOHIM_MASTER_KEY_FILE at the key file itself",
			ErrMasterKeyFormat, path)
	}
	if permissions := fileDetails.Mode().Perm(); permissions&0o077 != 0 {
		return masterKey{}, fmt.Errorf("%w: %s has mode %04o; it must be readable by its owner only (chmod 0400 %s)",
			ErrMasterKeyPermissions, path, permissions, path)
	}

	content, readFileError := io.ReadAll(io.LimitReader(file, maxMasterKeyFileSize+1))
	if readFileError != nil {
		return masterKey{}, fmt.Errorf("reading the master key file %s: %w", path, readFileError)
	}
	if len(content) > maxMasterKeyFileSize {
		return masterKey{}, fmt.Errorf("%w: %s is larger than %d bytes, far more than a master key; is it the right file?",
			ErrMasterKeyFormat, path, maxMasterKeyFileSize)
	}
	key, parseError := parseMasterKey(content)
	if parseError != nil {
		return masterKey{}, fmt.Errorf("%s: %w", path, parseError)
	}
	return newMasterKey(key), nil
}

// IsMasterKeyID reports whether text has the form of a master key's ID. Check with it every ID
// that comes from a file before it becomes a part of a path or of a message.
func IsMasterKeyID(text string) bool {
	return masterKeyIDPattern.MatchString(text)
}

// MasterKeyFileID returns the ID of the master key in the file at path, without a vault or a
// database: Vault.MasterKeyID says which key a hub works with, this one which key it would
// find. The errors are those of Open, and a missing file gives ErrMasterKeyMissing.
func MasterKeyFileID(path string) (string, error) {
	key, readError := readMasterKeyFile(path)
	if errors.Is(readError, os.ErrNotExist) {
		return "", fmt.Errorf("%w: %w", ErrMasterKeyMissing, readError)
	}
	if readError != nil {
		return "", readError
	}
	return key.id, nil
}

// ParseMasterKey returns a vault without a database, with the master key in text: the whole line
// of a master key file, which is what a user has saved, with any space around it. Only a restore
// needs it, for a key that somebody types. For the key in a file, use OpenExisting. The error wraps
// ErrMasterKeyFormat or ErrMasterKeyVersion, and repeats nothing of text.
func ParseMasterKey(text []byte) (*Vault, error) {
	key, parseError := parseMasterKey(bytes.TrimSpace(text))
	if parseError != nil {
		return nil, parseError
	}
	return &Vault{masterKey: newMasterKey(key)}, nil
}

// WriteMasterKeyFile creates a master key file at path with the vault's master key, for its
// owner to read only, and waits until its content is on the disk. Only a restore needs it, to
// give the hub the key that a backup was made with. path has to be in the folder of the hub's
// master key, since the key is in readable form there. A file that is there already gives an
// error that wraps os.ErrExist, and stays as it is. After any other error, or an interruption,
// there can be a file without the whole key. The caller syncs the folder.
func (vault *Vault) WriteMasterKeyFile(path string) error {
	file, createError := os.OpenFile(filepath.Clean(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
	if createError != nil {
		return fmt.Errorf("creating a master key file: %w", createError)
	}
	if writeError := writeAndClose(file, []byte(masterKeyLine(vault.masterKey))); writeError != nil {
		return fmt.Errorf("writing a master key file: %w", writeError)
	}
	return nil
}

// masterKeyLine returns the content of the master key file with key.
func masterKeyLine(key masterKey) string {
	return fmt.Sprintf("%s%s:%s\n", masterKeyPrefix, masterKeyVersion, base64.StdEncoding.EncodeToString(key.material))
}

// parseMasterKey decodes a master key file's content (at most
// maxMasterKeyFileSize bytes): one line,
// elohim-master-key-v1:<base64 of 32 bytes>, optionally ending in a newline.
func parseMasterKey(content []byte) ([]byte, error) {
	formatError := fmt.Errorf("%w: want one line, %s%s:<base64 of %d bytes>",
		ErrMasterKeyFormat, masterKeyPrefix, masterKeyVersion, masterKeySize)
	line := strings.TrimSuffix(strings.TrimSuffix(string(content), "\n"), "\r")
	versionAndKey, hasPrefix := strings.CutPrefix(line, masterKeyPrefix)
	if !hasPrefix {
		return nil, formatError
	}
	version, encodedKey, hasSeparator := strings.Cut(versionAndKey, ":")
	if !hasSeparator || !versionPattern.MatchString(version) {
		return nil, formatError
	}
	if version != masterKeyVersion {
		return nil, fmt.Errorf("%w: the file is %s, and this hub reads only %s", ErrMasterKeyVersion, version, masterKeyVersion)
	}
	key, decodeError := base64.StdEncoding.Strict().DecodeString(encodedKey)
	// The decode error is dropped: it would quote an offset into the key.
	if decodeError != nil || len(key) != masterKeySize {
		return nil, formatError
	}
	return key, nil
}

// generateMasterKey returns a new master key from crypto/rand. Nothing is
// written: see writeMasterKeyFile.
func generateMasterKey() (masterKey, error) {
	key := make([]byte, masterKeySize)
	if _, randomError := rand.Read(key); randomError != nil {
		return masterKey{}, fmt.Errorf("generating a master key: %w", randomError)
	}
	return newMasterKey(key), nil
}

// writeMasterKeyFile writes key to path, owner read-only. It writes a
// temporary file in the same directory and renames it into place, so path
// never holds a partial key, and syncs both, so the key is on disk before
// any secret is encrypted with it.
func writeMasterKeyFile(path string, key masterKey) error {
	directory := filepath.Dir(path)
	temporaryFile, createError := os.CreateTemp(directory, temporaryKeyPattern)
	if createError != nil {
		return fmt.Errorf("creating the master key file in %s: %w", directory, createError)
	}
	temporaryPath := temporaryFile.Name()
	if writeError := writeAndClose(temporaryFile, []byte(masterKeyLine(key))); writeError != nil {
		removeError := os.Remove(temporaryPath)
		return errors.Join(fmt.Errorf("writing the master key file %s: %w", temporaryPath, writeError), removeError)
	}
	if renameError := os.Rename(temporaryPath, path); renameError != nil {
		removeError := os.Remove(temporaryPath)
		return errors.Join(fmt.Errorf("moving the master key file into place at %s: %w", path, renameError), removeError)
	}
	return syncDirectory(directory)
}

// checkCanCreateIn returns an error unless writeMasterKeyFile could write a key
// into directory. It really creates a file there, and removes it: a folder's mode
// doesn't tell of a read-only mount or a full disk.
func checkCanCreateIn(directory string) error {
	probeFile, createError := os.CreateTemp(directory, temporaryKeyPattern)
	if createError != nil {
		return fmt.Errorf("the hub has no master key yet and can't create its file in %s: %w", directory, createError)
	}
	if cleanupError := errors.Join(probeFile.Close(), os.Remove(probeFile.Name())); cleanupError != nil {
		return fmt.Errorf("checking that the master key file can be created in %s: %w", directory, cleanupError)
	}
	return nil
}

// writeAndClose writes content to file, syncs it, makes it owner read-only
// and closes it. It stops at the first failure, but always closes.
func writeAndClose(file *os.File, content []byte) error {
	if _, writeError := file.Write(content); writeError != nil {
		return errors.Join(writeError, file.Close())
	}
	if syncError := file.Sync(); syncError != nil {
		return errors.Join(syncError, file.Close())
	}
	if modeError := file.Chmod(0o400); modeError != nil {
		return errors.Join(modeError, file.Close())
	}
	return file.Close()
}

// syncDirectory makes a rename in directory durable.
func syncDirectory(directory string) error {
	handle, openError := os.Open(filepath.Clean(directory))
	if openError != nil {
		return fmt.Errorf("opening %s to sync it: %w", directory, openError)
	}
	syncError := handle.Sync()
	if closeError := handle.Close(); syncError != nil || closeError != nil {
		return fmt.Errorf("syncing %s: %w", directory, errors.Join(syncError, closeError))
	}
	return nil
}
