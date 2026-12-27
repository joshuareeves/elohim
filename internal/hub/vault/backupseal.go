package vault

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"hash"
	"log/slog"
)

// BackupSealSize is how many bytes the seal of a backup has.
const BackupSealSize = sha256.Size

// backupSealLabel sets the key of the seals apart from any other key that is ever
// derived from the master key. Backups that exist need it to stay as it is.
const backupSealLabel = "elohim backup seal v1"

// BackupSeal is the seal of one backup, which only a hub with the same master key can
// make (docs/specs/m2/backup.md): an HMAC-SHA-256 whose key is derived from the master
// key by HKDF. Write everything to it that the seal is to cover, and then call Sum for a
// new backup, or Fits for one that somebody may have changed. It's for one goroutine.
type BackupSeal struct {
	authenticationCode hash.Hash
	masterKeyID        string
}

// NewBackupSeal returns a seal that covers nothing yet. The key stays in the vault: a
// caller can make and check seals, but not read what they are made with.
func (vault *Vault) NewBackupSeal() (*BackupSeal, error) {
	sealKey, deriveError := hkdf.Key(sha256.New, vault.masterKey.material, nil, backupSealLabel, sha256.Size)
	if deriveError != nil {
		return nil, fmt.Errorf("deriving the key for the seal of a backup: %w", deriveError)
	}
	return &BackupSeal{authenticationCode: hmac.New(sha256.New, sealKey), masterKeyID: vault.masterKey.id}, nil
}

// Write adds content to what the seal covers. It never fails.
func (seal *BackupSeal) Write(content []byte) (int, error) {
	return seal.authenticationCode.Write(content)
}

// Sum returns the seal of everything written so far, of BackupSealSize bytes. To check a
// seal, use Fits, which doesn't tell by its duration how much of it is right.
func (seal *BackupSeal) Sum() []byte {
	return seal.authenticationCode.Sum(nil)
}

// Fits reports whether candidate, the seal that a backup came with, is the one of
// everything written so far. If not, something was changed, or the seal was made with
// another master key; which of the two, it can't tell.
func (seal *BackupSeal) Fits(candidate []byte) bool {
	return subtle.ConstantTimeCompare(candidate, seal.Sum()) == 1
}

// Format prints only the master key's ID, so that what is derived from the key can't
// reach a log line or an error message through fmt. It and LogValue take a value
// receiver, as Vault's do.
func (seal BackupSeal) Format(state fmt.State, _ rune) {
	// fmt.Formatter has no way to report a write error.
	_, _ = fmt.Fprintf(state, "backup seal with master key %s", seal.masterKeyID)
}

// LogValue logs only the master key's ID.
func (seal BackupSeal) LogValue() slog.Value {
	return slog.StringValue("backup seal with master key " + seal.masterKeyID)
}
