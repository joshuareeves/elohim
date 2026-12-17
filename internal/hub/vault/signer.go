package vault

import (
	"context"
	"crypto"
	"crypto/ed25519"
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
// algorithm recorded with it. It returns an error wrapping
// ErrUnknownKeyAlgorithm for an algorithm this hub doesn't know, ErrNotFound
// if there's no such key, and an error if the stored key isn't of algorithm.
func (vault *Vault) LoadSigner(ctx context.Context, id string, algorithm KeyAlgorithm) (Signer, error) {
	if nameError := checkName(id); nameError != nil {
		return nil, fmt.Errorf("loading key: %w", nameError)
	}
	if _, known := keyGenerators[algorithm]; !known {
		return nil, fmt.Errorf("loading key %s: %w %q", id, ErrUnknownKeyAlgorithm, algorithm)
	}
	encodedKey, loadError := vault.load(ctx, signingKeyPrefix+id)
	if loadError != nil {
		return nil, fmt.Errorf("loading key %s: %w", id, loadError)
	}
	parsedKey, parseError := x509.ParsePKCS8PrivateKey(encodedKey)
	if parseError != nil {
		return nil, fmt.Errorf("loading key %s: decoding it: %w", id, parseError)
	}
	key, matchesAlgorithm := keyMatchesAlgorithm(parsedKey, algorithm)
	if !matchesAlgorithm {
		return nil, fmt.Errorf("loading key %s: the stored key isn't %s, the algorithm recorded for it", id, algorithm)
	}
	return &memorySigner{id: id, algorithm: algorithm, key: key}, nil
}

// keyGenerators generate a new private key for each known algorithm. Adding
// an algorithm means adding it here and to keyMatchesAlgorithm.
var keyGenerators = map[KeyAlgorithm]func() (crypto.Signer, error){
	Ed25519: func() (crypto.Signer, error) {
		_, privateKey, generateError := ed25519.GenerateKey(rand.Reader)
		return privateKey, generateError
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
	default:
		return nil, false
	}
}
