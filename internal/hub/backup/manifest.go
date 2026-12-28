package backup

import (
	"archive/tar"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"time"

	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

// formatVersion is the format of the backups that this hub makes, and the newest that it
// reads. Every format, also a later one, starts with manifest.json, and that always has
// formatVersion, hubVersion and createdAt, so that a hub can name a version that is too
// new for it.
const formatVersion = 1

// The names of a backup's entries besides the databases.
const (
	manifestName = "manifest.json"
	sealName     = "seal"
)

// maximumManifestSize is far above the size of a real manifest, about 500 bytes, so that
// one of a later format fits too.
const maximumManifestSize = 64 << 10

// maximumDatabaseSize is more than SQLite's own limit, 2^32 pages of 64 KiB. It keeps
// the sum of sizes that somebody made up from overflowing.
const maximumDatabaseSize = 1 << 48

const (
	// blockSize is what tar rounds everything up to: an entry is a header of one block
	// and its content.
	blockSize = 512
	// archiveEndSize is the size of the two empty blocks that end a tar.
	archiveEndSize = 2 * blockSize
)

// fileNameEnding is what the name of a complete backup ends in.
const fileNameEnding = ".tar"

// versionCharacters is the pattern of a hub's version, as in v0.1.0-rc.1 or dev.
const versionCharacters = `[0-9A-Za-z][0-9A-Za-z.-]{0,64}`

var versionPattern = regexp.MustCompile(`^` + versionCharacters + `$`)

// IsHubVersion reports whether text has the form of a hub's version. Check with it every version
// that comes from a file before it's shown, stored or logged. Nothing needs to be true about it.
func IsHubVersion(text string) bool {
	return versionPattern.MatchString(text)
}

// Manifest says what is in a backup. Until Read has returned it, it's what somebody
// claims: its texts then have only harmless characters, but nothing in it needs to be
// true.
type Manifest struct {
	FormatVersion int `json:"formatVersion"`
	// HubVersion is the version of the hub that made the backup, as in v0.1.0.
	HubVersion string `json:"hubVersion"`
	// CreatedAt is the time in UTC, in whole seconds, from before the first database was
	// copied.
	CreatedAt time.Time `json:"createdAt"`
	// MasterKeyID is the ID of the master key that the seal was made with, and that the
	// secrets in the main database are encrypted with. It's empty if FormatVersion is
	// newer than what this hub reads.
	MasterKeyID string `json:"masterKeyId"`
	// Databases are those in the backup, in their order there: the main database, the
	// audit log and, if it was included, the metric history. It's empty when MasterKeyID
	// is.
	Databases []Database `json:"databases"`
}

// Database is a database in a backup.
type Database struct {
	// Name is the name of its file in the hub's data folder, such as elohim.db.
	Name string `json:"name"`
	// Size is the size of the file in bytes.
	Size int64 `json:"size"`
	// SchemaVersion is the version of its last migration.
	SchemaVersion int64 `json:"schemaVersion"`
}

// baseName returns the name of the backup without fileNameEnding.
func (manifest Manifest) baseName() string {
	return fmt.Sprintf("elohim-backup-%s-%s", manifest.CreatedAt.Format("20060102T150405Z"), manifest.HubVersion)
}

// fileName returns the name that the backup has to have.
func (manifest Manifest) fileName() string {
	return manifest.baseName() + fileNameEnding
}

// encode returns the content of manifest.json. It returns an error if a hub couldn't
// read it.
func (manifest Manifest) encode() ([]byte, error) {
	document, encodeError := json.MarshalIndent(manifest, "", "  ")
	if encodeError != nil {
		return nil, fmt.Errorf("encoding the manifest of a backup: %w", encodeError)
	}
	if _, parseError := parseManifest(document); parseError != nil {
		return nil, fmt.Errorf("checking the manifest of a new backup: %w", parseError)
	}
	return document, nil
}

// parseManifest reads the content of a manifest.json that anybody may have written. Its
// errors repeat nothing of the content. They don't wrap ErrDamaged, since the manifest of a
// backup that this hub is making comes here too.
func parseManifest(document []byte) (Manifest, error) {
	// The other fields may have other types in a newer format.
	var start struct {
		FormatVersion int       `json:"formatVersion"`
		HubVersion    string    `json:"hubVersion"`
		CreatedAt     time.Time `json:"createdAt"`
	}
	// The decoder's errors are left out, here and below, since they quote the content.
	if json.Unmarshal(document, &start) != nil {
		return Manifest{}, errors.New("its manifest can't be read")
	}
	if start.FormatVersion < 1 || !IsHubVersion(start.HubVersion) {
		return Manifest{}, errors.New("its manifest has no valid format or version")
	}
	if start.FormatVersion > formatVersion {
		return Manifest{FormatVersion: start.FormatVersion, HubVersion: start.HubVersion, CreatedAt: start.CreatedAt.UTC(), Databases: []Database{}}, nil
	}

	var manifest Manifest
	if json.Unmarshal(document, &manifest) != nil {
		return Manifest{}, errors.New("its manifest can't be read")
	}
	manifest.CreatedAt = manifest.CreatedAt.UTC()
	if !vault.IsMasterKeyID(manifest.MasterKeyID) {
		return Manifest{}, errors.New("its manifest has no valid ID of a master key")
	}
	if !areDatabasesValid(manifest.Databases) {
		return Manifest{}, errors.New("its manifest doesn't have the databases of a hub")
	}
	return manifest, nil
}

// areDatabasesValid reports whether databases are the main database, the audit log and at
// most the metric history besides, in this order, with possible sizes and versions.
func areDatabasesValid(databases []Database) bool {
	possibleNames := []string{mainDatabaseName, auditDatabaseName, metricsDatabaseName}
	if len(databases) < 2 || len(databases) > len(possibleNames) {
		return false
	}
	for databaseIndex, databaseEntry := range databases {
		if databaseEntry.Name != possibleNames[databaseIndex] || databaseEntry.Size < 1 || databaseEntry.Size > maximumDatabaseSize || databaseEntry.SchemaVersion < 1 {
			return false
		}
	}
	return true
}

// checkVersions returns an error that wraps ErrNewer if this hub can't use the data. It
// goes by the format and the schemas, as the hub's start does, and not by the hub's
// version. A newer audit log is fine: it only ever gets additions.
func (manifest Manifest) checkVersions() error {
	if manifest.FormatVersion > formatVersion {
		return fmt.Errorf("%w, %s", ErrNewer, manifest.HubVersion)
	}
	migrationsByName := map[string]fs.FS{mainDatabaseName: database.MainMigrations(), metricsDatabaseName: database.MetricsMigrations()}
	for _, databaseEntry := range manifest.Databases {
		migrations, isStrict := migrationsByName[databaseEntry.Name]
		if !isStrict {
			continue
		}
		newestVersion, versionError := database.NewestVersion(migrations)
		if versionError != nil {
			return versionError
		}
		if databaseEntry.SchemaVersion > newestVersion {
			return fmt.Errorf("%w, %s", ErrNewer, manifest.HubVersion)
		}
	}
	return nil
}

// checkKey returns an error that wraps ErrOtherKey if the manifest names another master
// key than the one with the ID masterKeyID, which is empty for none.
func (manifest Manifest) checkKey(masterKeyID string) error {
	switch {
	case masterKeyID == "":
		return fmt.Errorf("%w: it needs the key with the ID %s", ErrOtherKey, manifest.MasterKeyID)
	case subtle.ConstantTimeCompare([]byte(manifest.MasterKeyID), []byte(masterKeyID)) != 1:
		return fmt.Errorf("%w: it needs the key with the ID %s, and this one is %s", ErrOtherKey, manifest.MasterKeyID, masterKeyID)
	}
	return nil
}

// HasHistory reports whether the metric history is in the backup. It's false for a backup of a
// newer format, of which this hub can't tell.
func (manifest Manifest) HasHistory() bool {
	for _, databaseEntry := range manifest.Databases {
		if databaseEntry.Name == metricsDatabaseName {
			return true
		}
	}
	return false
}

// archiveSize returns the size of the whole backup. manifestSize is that of
// manifest.json.
func (manifest Manifest) archiveSize(manifestSize int64) int64 {
	size := entrySize(manifestSize) + entrySize(vault.BackupSealSize) + archiveEndSize
	for _, databaseEntry := range manifest.Databases {
		size += entrySize(databaseEntry.Size)
	}
	return size
}

// entrySize returns how much of a backup an entry takes up.
func entrySize(contentSize int64) int64 {
	return blockSize + contentSize + paddingSize(contentSize)
}

// paddingSize returns how many bytes follow the content of an entry to fill its last
// block.
func paddingSize(contentSize int64) int64 {
	return (blockSize - contentSize%blockSize) % blockSize
}

// entryHeader returns the header of an entry. The GNU format always takes one block, also
// for a database of more than 8 GiB.
func (manifest Manifest) entryHeader(name string, size int64) *tar.Header {
	return &tar.Header{Typeflag: tar.TypeReg, Name: name, Size: size, Mode: 0o600, ModTime: manifest.CreatedAt, Format: tar.FormatGNU}
}
