package vault

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
)

// KeyAlgorithm names a signing key algorithm. It's recorded with each key,
// and a key is always loaded by its recorded algorithm, so nothing assumes
// Ed25519 and moving to another algorithm is a rotation, not a redesign
// (ARCHITECTURE.md §9.6).
type KeyAlgorithm string

// Ed25519 is the algorithm of the v1 agent CA and hub identity.
const Ed25519 KeyAlgorithm = "ed25519"

// P256 is ECDSA on the P-256 curve, the algorithm of the hub's TLS
// certificate: browsers don't accept Ed25519 ones.
const P256 KeyAlgorithm = "ecdsa-p256"

// signingKeyPrefix starts the secrets-table name of every private key. Its
// ':' is outside the secret name pattern, so the SecretStore methods can
// never read, replace or delete a private key.
const signingKeyPrefix = "signing-key:"

// ErrUnknownKeyAlgorithm is returned (wrapped, naming the algorithm) for an
// algorithm this hub can't generate or load.
var ErrUnknownKeyAlgorithm = errors.New("unknown key algorithm")

// Signer is a private key that can only be used to sign: its key material
// never leaves the implementation. The vault's implementation holds the key
// in memory, loaded from the vault; a hardware key (e.g. a YubiKey) can
// implement it later (ARCHITECTURE.md §8). Implementations are safe for
// concurrent use.
//
// A Signer doesn't audit: it doesn't know who is acting or why. Callers audit
// every signing they make (ARCHITECTURE.md §9.3), with their actor.
type Signer interface {
	crypto.Signer
	// ID identifies the key; records that use the key store it.
	ID() string
	// Algorithm is the key's algorithm.
	Algorithm() KeyAlgorithm
}

// memorySigner is the vault's Signer. Its key is unexported and it has no
// method that returns it. Its methods take a value receiver, so Format and
// LogValue also redact a dereferenced *memorySigner.
type memorySigner struct {
	id        string
	algorithm KeyAlgorithm
	key       crypto.Signer
}

func (signer memorySigner) ID() string               { return signer.id }
func (signer memorySigner) Algorithm() KeyAlgorithm  { return signer.algorithm }
func (signer memorySigner) Public() crypto.PublicKey { return signer.key.Public() }
func (signer memorySigner) Sign(random io.Reader, digest []byte, options crypto.SignerOpts) ([]byte, error) {
	return signer.key.Sign(random, digest, options)
}

// Format prints only the key's ID, so the private key can't reach a log line
// or an error message through fmt (%v, %+v, %#v and every other verb).
func (signer memorySigner) Format(state fmt.State, _ rune) {
	// fmt.Formatter has no way to report a write error.
	_, _ = fmt.Fprintf(state, "signing key %s", signer.id)
}

// LogValue logs only the key's ID.
func (signer memorySigner) LogValue() slog.Value {
	return slog.StringValue("signing key " + signer.id)
}

// CreateSigner generates a private key of algorithm from crypto/rand, stores
// it in the vault under a new random ID as part of transaction (on
// elohim.db), and returns it as a Signer. Insert the record that uses the
// key (its ID and algorithm) in the same transaction, and audit the creation
// before committing: the key and its record then become durable together,
// and only after their audit entry. Load the key on later starts with
// LoadSigner.
func (vault *Vault) CreateSigner(ctx context.Context, transaction *sql.Tx, algorithm KeyAlgorithm) (Signer, error) {
	key, generateError := generateKey(algorithm)
	if generateError != nil {
		return nil, generateError
	}
	encodedKey, encodeError := x509.MarshalPKCS8PrivateKey(key)
	if encodeError != nil {
		return nil, fmt.Errorf("encoding a new %s key: %w", algorithm, encodeError)
	}
	// Lowercase, so the ID also fits the secret name pattern.
	id := strings.ToLower(rand.Text())
	if storeError := vault.store(ctx, transaction, signingKeyPrefix+id, encodedKey); storeError != nil {
		return nil, storeError
	}
	return &memorySigner{id: id, algorithm: algorithm, key: key}, nil
}

// LoadSigner loads the private key stored under id as algorithm, the
// algorithm recorded with it. It returns an error wrapping ErrUnusable if no
// key can ever be loaded that way: the algorithm is unknown to this hub (also
// wraps ErrUnknownKeyAlgorithm), there's no such key (also ErrNotFound), id
// can't be a key's, or the stored key can't be decrypted or decoded or isn't
// of algorithm. A database error, a stopped ctx or ErrMasterKeyMismatch says
// nothing about the key, so those errors don't wrap it.
func (vault *Vault) LoadSigner(ctx context.Context, id string, algorithm KeyAlgorithm) (Signer, error) {
	return vault.loadSigner(ctx, vault.mainDatabase, id, algorithm)
}

// LoadSignerInTransaction is LoadSigner reading as part of transaction (on
// elohim.db). Use it when the record that names the key can be replaced by
// another process: read in the same transaction, the two belong together,
// and a key replaced in between doesn't look like a missing one.
func (vault *Vault) LoadSignerInTransaction(ctx context.Context, transaction *sql.Tx, id string, algorithm KeyAlgorithm) (Signer, error) {
	return vault.loadSigner(ctx, transaction, id, algorithm)
}

func (vault *Vault) loadSigner(ctx context.Context, reader rowReader, id string, algorithm KeyAlgorithm) (Signer, error) {
	if nameError := checkName(id); nameError != nil {
		return nil, fmt.Errorf("loading key: %w: %w", ErrUnusable, nameError)
	}
	if _, known := keyGenerators[algorithm]; !known {
		return nil, fmt.Errorf("loading key %s: %w: %w %q", id, ErrUnusable, ErrUnknownKeyAlgorithm, algorithm)
	}
	encodedKey, loadError := vault.load(ctx, reader, signingKeyPrefix+id)
	if errors.Is(loadError, ErrNotFound) {
		return nil, fmt.Errorf("loading key %s: %w: %w", id, ErrUnusable, loadError)
	}
	if loadError != nil {
		return nil, fmt.Errorf("loading key %s: %w", id, loadError)
	}
	parsedKey, parseError := x509.ParsePKCS8PrivateKey(encodedKey)
	if parseError != nil {
		return nil, fmt.Errorf("loading key %s: %w: decoding it: %w", id, ErrUnusable, parseError)
	}
	key, matchesAlgorithm := keyMatchesAlgorithm(parsedKey, algorithm)
	if !matchesAlgorithm {
		return nil, fmt.Errorf("loading key %s: %w: the stored key isn't %s, the algorithm recorded for it", id, ErrUnusable, algorithm)
	}
	return &memorySigner{id: id, algorithm: algorithm, key: key}, nil
}

// DeleteSigner removes the private key stored under id as part of transaction
// (on elohim.db), so that it goes together with the record that names it. A
// key that isn't there is no error. A Signer already loaded goes on working.
// The caller makes sure that no other record uses the key, and audits what it
// replaces or removes.
func (vault *Vault) DeleteSigner(ctx context.Context, transaction *sql.Tx, id string) error {
	if _, deleteError := transaction.ExecContext(ctx, "DELETE FROM secrets WHERE name = ?", signingKeyPrefix+id); deleteError != nil {
		return fmt.Errorf("deleting key %s: %w", id, deleteError)
	}
	return nil
}

// keyGenerators generate a new private key for each known algorithm. Adding
// an algorithm means adding it here and to keyMatchesAlgorithm.
var keyGenerators = map[KeyAlgorithm]func() (crypto.Signer, error){
	Ed25519: func() (crypto.Signer, error) {
		_, privateKey, generateError := ed25519.GenerateKey(rand.Reader)
		return privateKey, generateError
	},
	P256: func() (crypto.Signer, error) {
		return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	},
}

func generateKey(algorithm KeyAlgorithm) (crypto.Signer, error) {
	generator, known := keyGenerators[algorithm]
	if !known {
		return nil, fmt.Errorf("generating a key: %w %q", ErrUnknownKeyAlgorithm, algorithm)
	}
	key, generateError := generator()
	if generateError != nil {
		return nil, fmt.Errorf("generating a %s key: %w", algorithm, generateError)
	}
	return key, nil
}

// keyMatchesAlgorithm returns parsedKey as a crypto.Signer if it's a key of
// algorithm.
func keyMatchesAlgorithm(parsedKey any, algorithm KeyAlgorithm) (crypto.Signer, bool) {
	switch algorithm {
	case Ed25519:
		key, isEd25519 := parsedKey.(ed25519.PrivateKey)
		return key, isEd25519
	case P256:
		key, isElliptic := parsedKey.(*ecdsa.PrivateKey)
		return key, isElliptic && key.Curve == elliptic.P256()
	default:
		return nil, false
	}
}
