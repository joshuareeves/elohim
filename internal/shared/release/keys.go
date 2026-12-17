package release

import (
	"bytes"
	"crypto/ed25519"
	_ "embed" // for the trusted key file
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"elohim/internal/shared/uniquenames"
)

// AlgorithmEd25519 is the one signature algorithm this build verifies:
// minisign's Ed25519. It's recorded per key so a post-quantum algorithm can
// be added beside it as another trusted key.
const AlgorithmEd25519 = "ed25519"

const (
	keyIDSize = 8
	// minisign marks both key files and legacy signatures with "Ed".
	publicKeyMarker = "Ed"
)

// TrustedKey is a release signing key a verifier accepts. Get them from
// EmbeddedTrustedKeys in production and from ParsePublicKey in tests.
type TrustedKey struct {
	// Algorithm is the signature algorithm, AlgorithmEd25519.
	Algorithm string
	// KeyID is the minisign key ID as minisign prints it: 16 upper-case hex
	// characters.
	KeyID string
	// PublicKey is the Ed25519 public key.
	PublicKey ed25519.PublicKey
}

// trustedKeyFile is the release keys compiled into the hub and the agent.
// There's deliberately no runtime setting beside it: changing a hub's
// settings or environment can't change what counts as a genuine release.
//
//go:embed trusted-keys.json
var trustedKeyFile []byte

// EmbeddedTrustedKeys returns the release keys compiled into this build, for
// passing to Verify. The list is empty until the real release key exists;
// Verify then fails with ErrNoTrustedKeys. An error means the committed key
// file is malformed, which the package's tests catch before a build ships.
func EmbeddedTrustedKeys() ([]TrustedKey, error) {
	return ParseTrustedKeys(trustedKeyFile)
}

// ParseTrustedKeys reads a trusted key file: a JSON object whose "keys" array
// holds, per key, "algorithm" ("ed25519") and "publicKey", the base64 line of
// a minisign public key file. Zero keys is valid. Production code doesn't
// call it: EmbeddedTrustedKeys is the only source of keys there, and this is
// what it parses the compiled-in file with. Call it directly only from tests
// that need a key file of their own. It rejects unknown fields and
// algorithms, a malformed key and two keys with one key ID, because a mistake
// in this file must stop the build rather than drop a key silently.
func ParseTrustedKeys(document []byte) ([]TrustedKey, error) {
	if duplicateError := uniquenames.Check(document); duplicateError != nil {
		return nil, fmt.Errorf("reading the trusted key file: %w", duplicateError)
	}
	var file struct {
		Keys *[]struct {
			Algorithm string `json:"algorithm"`
			PublicKey string `json:"publicKey"`
		} `json:"keys"`
	}
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.DisallowUnknownFields()
	if decodeError := decoder.Decode(&file); decodeError != nil {
		return nil, fmt.Errorf("reading the trusted key file: %w", decodeError)
	}
	if file.Keys == nil {
		return nil, errors.New("reading the trusted key file: keys is missing")
	}
	trustedKeys := make([]TrustedKey, 0, len(*file.Keys))
	seenKeyIDs := make(map[string]struct{}, len(*file.Keys))
	for keyIndex, entry := range *file.Keys {
		if entry.Algorithm != AlgorithmEd25519 {
			return nil, fmt.Errorf("trusted key %d: the algorithm %.32q is not supported", keyIndex, entry.Algorithm)
		}
		trustedKey, parseError := ParsePublicKey(entry.PublicKey)
		if parseError != nil {
			return nil, fmt.Errorf("trusted key %d: %w", keyIndex, parseError)
		}
		if _, duplicated := seenKeyIDs[trustedKey.KeyID]; duplicated {
			return nil, fmt.Errorf("trusted key %d: the key ID %s appears twice", keyIndex, trustedKey.KeyID)
		}
		seenKeyIDs[trustedKey.KeyID] = struct{}{}
		trustedKeys = append(trustedKeys, trustedKey)
	}
	return trustedKeys, nil
}

// ParsePublicKey reads the base64 line of a minisign public key file (the
// second line, starting "RW") into a trusted key, deriving its key ID. Use it
// for one key line, as tests and fixtures have; for the keys a build trusts,
// use EmbeddedTrustedKeys, and for a whole key file, ParseTrustedKeys. It
// returns an error for anything but an Ed25519 minisign public key.
func ParsePublicKey(publicKeyLine string) (TrustedKey, error) {
	decoded, decodeError := base64.StdEncoding.Strict().DecodeString(publicKeyLine)
	if decodeError != nil {
		return TrustedKey{}, fmt.Errorf("decoding the minisign public key: %w", decodeError)
	}
	if len(decoded) != len(publicKeyMarker)+keyIDSize+ed25519.PublicKeySize {
		return TrustedKey{}, errors.New("the minisign public key has the wrong length")
	}
	if string(decoded[:len(publicKeyMarker)]) != publicKeyMarker {
		return TrustedKey{}, errors.New("the minisign public key is not an Ed25519 key")
	}
	keyID := decoded[len(publicKeyMarker) : len(publicKeyMarker)+keyIDSize]
	return TrustedKey{
		Algorithm: AlgorithmEd25519,
		KeyID:     formatKeyID(keyID),
		PublicKey: ed25519.PublicKey(decoded[len(publicKeyMarker)+keyIDSize:]),
	}, nil
}

// formatKeyID prints a key ID the way minisign does, so the ID in an audit
// entry matches what `minisign -V` shows: the eight bytes read as a
// little-endian number, in upper-case hex.
func formatKeyID(keyID []byte) string {
	return fmt.Sprintf("%02X%02X%02X%02X%02X%02X%02X%02X",
		keyID[7], keyID[6], keyID[5], keyID[4], keyID[3], keyID[2], keyID[1], keyID[0])
}
