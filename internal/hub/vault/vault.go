// Package vault is the hub's secrets vault (ARCHITECTURE.md §9.2): secrets
// encrypted at rest in elohim.db, each with its own AES-256-GCM data key,
// wrapped by the master key from the master key file. It also holds the hub's
// private keys, which are usable only as a Signer and never leave the
// package.
package vault

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"

	"elohim/internal/hub/audit"
)

// encryptionAlgorithm is recorded with every secret: AES-256-GCM, a random
// 96-bit nonce prepended to the output, the secret's name as associated data.
// It covers both the data key wrap and the secret's ciphertext.
const encryptionAlgorithm = "aes-256-gcm"

// dataKeySize is an AES-256 key.
const dataKeySize = 32

// namePattern is what a secret name may be: lowercase letters, digits, '.',
// '_', '-' and '/', starting with a letter or digit, at most 128 characters.
// signingKeyPrefix's ':' is deliberately outside it.
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,127}$`)

// ErrNotFound is returned (wrapped) for a secret that doesn't exist.
var ErrNotFound = errors.New("secret not found")

// ErrInvalidName is returned (wrapped, quoting the name) for a secret name
// outside the allowed characters or length.
var ErrInvalidName = errors.New("invalid secret name")

// ErrUnusable is returned (wrapped) for a stored secret or private key that
// trying again can't make readable, though the master key is the one it was
// stored under: it can't be decrypted, or, for a private key, LoadSigner's
// further cases. A database error, a stopped context and a master key that
// doesn't fit never wrap it, so a caller may replace what gives it.
var ErrUnusable = errors.New("stored secret can't be used")

// SecretStore stores secrets by name, encrypted at rest. Names are 1 to 128
// characters: lowercase letters, digits, '.', '_', '-' and '/', starting with
// a letter or digit. Implementations are safe for concurrent use. The
// built-in vault is the v1 implementation; external stores (OpenBao, a
// cloud key vault) can implement it later (ARCHITECTURE.md §8).
//
// A SecretStore doesn't audit: it doesn't know who is acting. Callers audit
// every read and write they make (ARCHITECTURE.md §9.2), with their actor.
//
// Every method returns an error wrapping ErrInvalidName for a name outside
// the rules, without touching storage.
type SecretStore interface {
	// Put stores value under name, replacing any earlier value.
	Put(ctx context.Context, name string, value []byte) error
	// Get returns the value stored under name. It returns an error wrapping
	// ErrNotFound if there's none, ErrMasterKeyMismatch if the secret was
	// stored under another master key, and one wrapping ErrUnusable, never
	// data, if the stored secret fails authentication.
	Get(ctx context.Context, name string) ([]byte, error)
	// Delete removes the secret stored under name, or returns an error
	// wrapping ErrNotFound if there's none.
	Delete(ctx context.Context, name string) error
}

// Vault is the built-in SecretStore, backed by the secrets table of
// elohim.db. It's safe for concurrent use: its fields never change after
// Open, and each operation is a single statement.
type Vault struct {
	mainDatabase *sql.DB
	masterKey    masterKey
}

var _ SecretStore = (*Vault)(nil)

// masterKeyWarning tells the operator to save a newly generated key.
const masterKeyWarning = "generated a new master key: back up the key file off-host now (e.g. in a password manager); without it, the vault and database backups can't be decrypted"

// Open loads the master key from masterKeyFile and returns the vault of
// mainDatabase (migrated with database.MigrateMain). Call it once at startup,
// before anything reads or writes secrets.
//
// If the file is missing and the database holds no secrets, Open generates a
// key, logs a warning to back it up, appends a master_key.generated entry to
// auditLog, and only then writes masterKeyFile (mode 0400). An entry is
// therefore never missing for a key that exists; if writing fails, the entry
// over-reports. If the file is missing while secrets exist, Open never
// generates one, since a new key would make every secret unreadable.
//
// Errors wrap ErrMasterKeyMissing, ErrMasterKeyPermissions,
// ErrMasterKeyFormat, ErrMasterKeyVersion or ErrMasterKeyMismatch for each
// way the key file can be unusable. No error contains key material.
func Open(ctx context.Context, mainDatabase *sql.DB, masterKeyFile string, auditLog *audit.Log, logger *slog.Logger) (*Vault, error) {
	existingKey, canGenerate, findError := findMasterKey(ctx, mainDatabase, masterKeyFile)
	if canGenerate {
		generatedKey, createError := createMasterKey(ctx, masterKeyFile, auditLog, logger)
		if createError != nil {
			return nil, createError
		}
		return &Vault{mainDatabase: mainDatabase, masterKey: generatedKey}, nil
	}
	if findError != nil {
		return nil, findError
	}
	return &Vault{mainDatabase: mainDatabase, masterKey: existingKey}, nil
}

// OpenExisting is Open for a command beside the hub: it never generates a
// master key, whatever the database holds, and changes nothing. A missing key
// file is always an error that wraps ErrMasterKeyMissing; the other errors are
// Open's.
func OpenExisting(ctx context.Context, mainDatabase *sql.DB, masterKeyFile string) (*Vault, error) {
	key, _, findError := findMasterKey(ctx, mainDatabase, masterKeyFile)
	if findError != nil {
		return nil, findError
	}
	return &Vault{mainDatabase: mainDatabase, masterKey: key}, nil
}

// CheckMasterKey returns the error that Open would, and changes nothing. Call it
// before migrating the main database: a hub that migrates and then finds its key
// unusable leaves a database that the version before it refuses. mainDatabase may
// be of an older version, without a table for secrets, or nil if there is none yet.
// Where Open would generate a key, its folder has to be one that a file can be
// created in.
func CheckMasterKey(ctx context.Context, mainDatabase *sql.DB, masterKeyFile string) error {
	_, canGenerate, findError := findMasterKey(ctx, mainDatabase, masterKeyFile)
	if canGenerate {
		return checkCanCreateIn(filepath.Dir(masterKeyFile))
	}
	return findError
}

// findMasterKey reads the master key from masterKeyFile and checks that the
// secrets of mainDatabase, if there is one, were stored under it. canGenerate is
// whether the file is missing and no stored secret needs it, so that a new key may
// take its place; findError is then not nil either.
func findMasterKey(ctx context.Context, mainDatabase *sql.DB, masterKeyFile string) (key masterKey, canGenerate bool, findError error) {
	var storedKeyIDs []string
	if mainDatabase != nil {
		var readIDsError error
		if storedKeyIDs, readIDsError = StoredMasterKeyIDs(ctx, mainDatabase); readIDsError != nil {
			return masterKey{}, false, readIDsError
		}
	}

	key, readError := readMasterKeyFile(masterKeyFile)
	if errors.Is(readError, os.ErrNotExist) {
		if len(storedKeyIDs) > 0 {
			return masterKey{}, false, fmt.Errorf("%w: %s doesn't exist, but the database holds secrets encrypted with master key %s; restore the file from its off-host backup (a new key would make every secret unreadable)",
				ErrMasterKeyMissing, masterKeyFile, storedKeyIDs[0])
		}
		return masterKey{}, true, fmt.Errorf("%w: %s doesn't exist; the hub creates it at its first start", ErrMasterKeyMissing, masterKeyFile)
	}
	if readError != nil {
		return masterKey{}, false, readError
	}

	for _, storedKeyID := range storedKeyIDs {
		if subtle.ConstantTimeCompare([]byte(storedKeyID), []byte(key.id)) != 1 {
			return masterKey{}, false, fmt.Errorf("%w: %s holds master key %s, but the stored secrets were encrypted with master key %s; use the key file that belongs to this database",
				ErrMasterKeyMismatch, masterKeyFile, key.id, storedKeyID)
		}
	}
	return key, false, nil
}

// createMasterKey generates a master key, then warns and audits, and only
// then writes the key file, so the audit entry exists before the key does
// (audit before durable).
func createMasterKey(ctx context.Context, masterKeyFile string, auditLog *audit.Log, logger *slog.Logger) (masterKey, error) {
	key, generateError := generateMasterKey()
	if generateError != nil {
		return masterKey{}, generateError
	}
	logger.Warn(masterKeyWarning, "path", masterKeyFile, "master_key_id", key.id)
	auditError := auditLog.Append(ctx, audit.Entry{
		ActorType:  audit.ActorSystem,
		Action:     "master_key.generated",
		TargetType: "master_key",
		TargetID:   key.id,
		TargetName: "master key",
		Result:     audit.ResultSuccess,
		Details:    map[string]any{"algorithm": encryptionAlgorithm},
	})
	if auditError != nil {
		return masterKey{}, auditError
	}
	if writeError := writeMasterKeyFile(masterKeyFile, key); writeError != nil {
		return masterKey{}, writeError
	}
	return key, nil
}

// StoredMasterKeyIDs lists the master key IDs the stored secrets were wrapped
// with: none for a database without secrets, or from before there was a table for
// them. Use it to find out which master key a database needs that isn't the hub's.
func StoredMasterKeyIDs(ctx context.Context, mainDatabase *sql.DB) (_ []string, readError error) {
	var hasSecretsTable bool
	tableError := mainDatabase.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'secrets')").Scan(&hasSecretsTable)
	if tableError != nil {
		return nil, fmt.Errorf("looking for stored secrets: %w", tableError)
	}
	if !hasSecretsTable {
		return nil, nil
	}
	rows, queryError := mainDatabase.QueryContext(ctx, "SELECT DISTINCT master_key_id FROM secrets ORDER BY master_key_id")
	if queryError != nil {
		return nil, fmt.Errorf("reading the master key IDs of stored secrets: %w", queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			readError = errors.Join(readError, fmt.Errorf("reading the master key IDs of stored secrets: %w", closeError))
		}
	}()
	var keyIDs []string
	for rows.Next() {
		var keyID string
		if scanError := rows.Scan(&keyID); scanError != nil {
			return nil, fmt.Errorf("reading the master key IDs of stored secrets: %w", scanError)
		}
		keyIDs = append(keyIDs, keyID)
	}
	if rowsError := rows.Err(); rowsError != nil {
		return nil, fmt.Errorf("reading the master key IDs of stored secrets: %w", rowsError)
	}
	return keyIDs, nil
}

// MasterKeyID identifies the master key in use (a short hash of it), for
// logs and audit entries. It reveals nothing about the key.
func (vault *Vault) MasterKeyID() string {
	return vault.masterKey.id
}

// Format prints only the master key's ID, so neither fmt nor an error
// message can reveal the key. It and LogValue take a value receiver, unlike
// Vault's other methods, so a dereferenced *Vault is redacted too: fmt can't
// call a pointer method on a value.
func (vault Vault) Format(state fmt.State, _ rune) {
	// fmt.Formatter has no way to report a write error.
	_, _ = fmt.Fprintf(state, "vault with master key %s", vault.masterKey.id)
}

// LogValue logs only the master key's ID.
func (vault Vault) LogValue() slog.Value {
	return slog.StringValue("vault with master key " + vault.masterKey.id)
}

// Put encrypts value with a new random data key and stores it under name,
// replacing any earlier value. Errors are as documented on SecretStore.
func (vault *Vault) Put(ctx context.Context, name string, value []byte) error {
	if nameError := checkName(name); nameError != nil {
		return nameError
	}
	return vault.store(ctx, vault.mainDatabase, name, value)
}

// PutInTransaction is Put as part of transaction (on elohim.db). Use it when a
// record names the secret, so that neither is ever stored without the other.
func (vault *Vault) PutInTransaction(ctx context.Context, transaction *sql.Tx, name string, value []byte) error {
	if nameError := checkName(name); nameError != nil {
		return nameError
	}
	return vault.store(ctx, transaction, name, value)
}

// Get decrypts and returns the secret stored under name. Any change to the
// stored row, a ciphertext moved from another row, or a different master key
// gives an error and no data. Errors are as documented on SecretStore.
func (vault *Vault) Get(ctx context.Context, name string) ([]byte, error) {
	if nameError := checkName(name); nameError != nil {
		return nil, nameError
	}
	return vault.load(ctx, vault.mainDatabase, name)
}

// Delete permanently removes the secret and its wrapped data key; there's
// no undo. Errors are as documented on SecretStore.
func (vault *Vault) Delete(ctx context.Context, name string) error {
	if nameError := checkName(name); nameError != nil {
		return nameError
	}
	result, deleteError := vault.mainDatabase.ExecContext(ctx, "DELETE FROM secrets WHERE name = ?", name)
	if deleteError != nil {
		return fmt.Errorf("deleting secret %s: %w", name, deleteError)
	}
	deleted, countError := result.RowsAffected()
	if countError != nil {
		return fmt.Errorf("deleting secret %s: %w", name, countError)
	}
	if deleted == 0 {
		return fmt.Errorf("deleting secret %s: %w", name, ErrNotFound)
	}
	return nil
}

func checkName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("%w %q: use 1 to 128 lowercase letters, digits, '.', '_', '-' or '/', starting with a letter or digit", ErrInvalidName, name)
	}
	return nil
}

// statementExecutor runs a statement: the pool for Put, or the caller's
// transaction for PutInTransaction, CreateSigner and DeleteSigner.
type statementExecutor interface {
	ExecContext(ctx context.Context, query string, arguments ...any) (sql.Result, error)
}

// rowReader reads a row: the pool, or the caller's transaction for
// LoadSignerInTransaction.
type rowReader interface {
	QueryRowContext(ctx context.Context, query string, arguments ...any) *sql.Row
}

// store encrypts plaintext under a fresh data key and upserts the row for
// entryName through executor. Both the ciphertext and the wrapped data key
// are bound to entryName, so neither decrypts if moved to another row.
func (vault *Vault) store(ctx context.Context, executor statementExecutor, entryName string, plaintext []byte) error {
	dataKey := make([]byte, dataKeySize)
	if _, randomError := rand.Read(dataKey); randomError != nil {
		return fmt.Errorf("storing secret %s: generating a data key: %w", entryName, randomError)
	}
	ciphertext, encryptError := encrypt(dataKey, plaintext, entryName)
	if encryptError != nil {
		return fmt.Errorf("storing secret %s: %w", entryName, encryptError)
	}
	wrappedDataKey, wrapError := encrypt(vault.masterKey.material, dataKey, entryName)
	if wrapError != nil {
		return fmt.Errorf("storing secret %s: wrapping its data key: %w", entryName, wrapError)
	}
	_, upsertError := executor.ExecContext(ctx, `
		INSERT INTO secrets (name, algorithm, master_key_id, wrapped_data_key, ciphertext) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET algorithm = excluded.algorithm, master_key_id = excluded.master_key_id,
			wrapped_data_key = excluded.wrapped_data_key, ciphertext = excluded.ciphertext`,
		entryName, encryptionAlgorithm, vault.masterKey.id, wrappedDataKey, ciphertext)
	if upsertError != nil {
		return fmt.Errorf("storing secret %s: %w", entryName, upsertError)
	}
	return nil
}

// load reads the row for entryName through reader and decrypts it.
func (vault *Vault) load(ctx context.Context, reader rowReader, entryName string) ([]byte, error) {
	var algorithm, masterKeyID string
	var wrappedDataKey, ciphertext []byte
	scanError := reader.QueryRowContext(ctx,
		"SELECT algorithm, master_key_id, wrapped_data_key, ciphertext FROM secrets WHERE name = ?", entryName).
		Scan(&algorithm, &masterKeyID, &wrappedDataKey, &ciphertext)
	if errors.Is(scanError, sql.ErrNoRows) {
		return nil, fmt.Errorf("reading secret %s: %w", entryName, ErrNotFound)
	}
	if scanError != nil {
		return nil, fmt.Errorf("reading secret %s: %w", entryName, scanError)
	}
	if subtle.ConstantTimeCompare([]byte(masterKeyID), []byte(vault.masterKey.id)) != 1 {
		return nil, fmt.Errorf("reading secret %s: %w: it was encrypted with master key %s, this vault has %s",
			entryName, ErrMasterKeyMismatch, masterKeyID, vault.masterKey.id)
	}
	// After the master key's check, so that ErrUnusable always means that the
	// master key fits.
	if algorithm != encryptionAlgorithm {
		return nil, fmt.Errorf("reading secret %s: %w: unsupported encryption algorithm %q", entryName, ErrUnusable, algorithm)
	}
	dataKey, unwrapError := decrypt(vault.masterKey.material, wrappedDataKey, entryName)
	if unwrapError != nil {
		return nil, fmt.Errorf("reading secret %s: %w: unwrapping its data key: %w", entryName, ErrUnusable, unwrapError)
	}
	plaintext, decryptError := decrypt(dataKey, ciphertext, entryName)
	if decryptError != nil {
		return nil, fmt.Errorf("reading secret %s: %w: %w", entryName, ErrUnusable, decryptError)
	}
	return plaintext, nil
}

// encrypt encrypts plaintext with AES-256-GCM under key, with a random nonce
// prepended and associatedData authenticated.
func encrypt(key, plaintext []byte, associatedData string) ([]byte, error) {
	authenticatedCipher, cipherError := newAuthenticatedCipher(key)
	if cipherError != nil {
		return nil, cipherError
	}
	// The nil nonce is required: NewGCMWithRandomNonce generates a random
	// nonce for every Seal and prepends it.
	//nolint:gosec // G407 false positive: there is no hardcoded nonce (see above).
	return authenticatedCipher.Seal(nil, nil, plaintext, []byte(associatedData)), nil
}

// decrypt reverses encrypt. It fails, returning no data, if anything was changed
// or associatedData differs.
func decrypt(key, sealed []byte, associatedData string) ([]byte, error) {
	authenticatedCipher, cipherError := newAuthenticatedCipher(key)
	if cipherError != nil {
		return nil, cipherError
	}
	plaintext, openError := authenticatedCipher.Open(nil, nil, sealed, []byte(associatedData))
	if openError != nil {
		return nil, fmt.Errorf("decrypting: %w", openError)
	}
	return plaintext, nil
}

// newAuthenticatedCipher returns AES-GCM under key. It's created per call
// rather than kept: that's cheap, and nothing then depends on a cipher.AEAD
// being safe for concurrent use.
func newAuthenticatedCipher(key []byte) (cipher.AEAD, error) {
	block, blockError := aes.NewCipher(key)
	if blockError != nil {
		return nil, fmt.Errorf("creating the AES cipher: %w", blockError)
	}
	authenticatedCipher, cipherModeError := cipher.NewGCMWithRandomNonce(block)
	if cipherModeError != nil {
		return nil, fmt.Errorf("creating the GCM mode: %w", cipherModeError)
	}
	return authenticatedCipher, nil
}
