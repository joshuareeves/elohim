package release

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/blake2b"
)

// MaximumSignatureSize caps the signature file at 4 KiB. A minisign
// signature is about 300 bytes; the rest is room for its two comments.
const MaximumSignatureSize = 4 << 10

const (
	// minisign's signature algorithm markers: "ED" signs the BLAKE2b-512
	// hash of the file (its default), "Ed" the file itself (legacy).
	prehashedSignatureMarker = "ED"
	legacySignatureMarker    = "Ed"

	untrustedCommentPrefix = "untrusted comment: "
	trustedCommentPrefix   = "trusted comment: "
)

var (
	// ErrNoTrustedKeys reports that the verifier was given no trusted key,
	// as in a build made before the release key exists. No release can
	// verify on such a build.
	ErrNoTrustedKeys = errors.New("no trusted release key is embedded in this build, so no release can be verified")
	// ErrSignatureTooLarge reports a signature file over MaximumSignatureSize.
	ErrSignatureTooLarge = errors.New("the release signature is larger than 4 KiB")
	// ErrSignatureMalformed reports a signature file that isn't in minisign's
	// format.
	ErrSignatureMalformed = errors.New("the release signature is malformed")
	// ErrLegacySignature reports a minisign legacy ("Ed") signature. Only
	// prehashed signatures, minisign's default, are accepted.
	ErrLegacySignature = errors.New("the release signature is a legacy minisign signature, not a prehashed one")
	// ErrUnknownKeyID reports a signature made by a key that isn't trusted.
	ErrUnknownKeyID = errors.New("the release signature was made by a key this build doesn't trust")
	// ErrSignatureInvalid reports a signature that doesn't match the manifest
	// bytes.
	ErrSignatureInvalid = errors.New("the release signature doesn't match the manifest")
	// ErrTrustedCommentInvalid reports a trusted comment that doesn't match
	// its own signature, so the signature file was altered.
	ErrTrustedCommentInvalid = errors.New("the release signature's trusted comment doesn't match its signature")
)

// Verify is the one way to accept a release manifest from outside the
// process. It checks that signatureFile is a minisign prehashed signature of
// manifestFile by one of trustedKeys, including the signed trusted comment,
// and only then parses the manifest (ParseManifest). It returns the parsed
// manifest and the signing key's ID as minisign prints it.
//
// It enforces both size caps itself. It doesn't compare the manifest's
// version with anything: whether this release is the one wanted is the
// caller's decision. The trusted comment is verified but not interpreted.
//
// Errors: ErrNoTrustedKeys, ErrManifestTooLarge, ErrSignatureTooLarge,
// ErrSignatureMalformed, ErrLegacySignature, ErrUnknownKeyID,
// ErrSignatureInvalid, ErrTrustedCommentInvalid, or one wrapping
// ErrManifestInvalid. On any error the returned manifest is empty.
func Verify(manifestFile []byte, signatureFile []byte, trustedKeys []TrustedKey) (Manifest, string, error) {
	if len(trustedKeys) == 0 {
		return Manifest{}, "", ErrNoTrustedKeys
	}
	if len(manifestFile) > MaximumManifestSize {
		return Manifest{}, "", ErrManifestTooLarge
	}
	if len(signatureFile) > MaximumSignatureSize {
		return Manifest{}, "", ErrSignatureTooLarge
	}
	signature, parseError := parseSignature(signatureFile)
	if parseError != nil {
		return Manifest{}, "", parseError
	}

	var signingKey ed25519.PublicKey
	for _, trustedKey := range trustedKeys {
		// A key of another algorithm can't have made an Ed25519 signature,
		// and ed25519.Verify panics on a key of the wrong size.
		if trustedKey.KeyID == signature.keyID && trustedKey.Algorithm == AlgorithmEd25519 && len(trustedKey.PublicKey) == ed25519.PublicKeySize {
			signingKey = trustedKey.PublicKey
			break
		}
	}
	if signingKey == nil {
		return Manifest{}, "", ErrUnknownKeyID
	}

	manifestHash := blake2b.Sum512(manifestFile)
	if !ed25519.Verify(signingKey, manifestHash[:], signature.manifestSignature) {
		return Manifest{}, "", ErrSignatureInvalid
	}
	// minisign's global signature covers the manifest signature followed by
	// the trusted comment.
	signedComment := make([]byte, 0, len(signature.manifestSignature)+len(signature.trustedComment))
	signedComment = append(signedComment, signature.manifestSignature...)
	signedComment = append(signedComment, signature.trustedComment...)
	if !ed25519.Verify(signingKey, signedComment, signature.globalSignature) {
		return Manifest{}, "", ErrTrustedCommentInvalid
	}

	manifest, manifestError := ParseManifest(manifestFile)
	if manifestError != nil {
		return Manifest{}, "", manifestError
	}
	return manifest, signature.keyID, nil
}

// signature is a decoded minisign signature file.
type signature struct {
	keyID             string
	manifestSignature []byte
	trustedComment    string
	globalSignature   []byte
}

// parseSignature decodes minisign's four-line signature file: an untrusted
// comment, the base64 of marker + key ID + signature, the trusted comment,
// and the base64 of the global signature. It accepts exactly that layout with
// "\n" line ends, as minisign writes it.
func parseSignature(signatureFile []byte) (signature, error) {
	// Checked first because the base64 decoder would skip a carriage return
	// silently, accepting a file minisign didn't write.
	if bytes.IndexByte(signatureFile, '\r') >= 0 {
		return signature{}, fmt.Errorf("%w: it has a carriage return", ErrSignatureMalformed)
	}
	lines := strings.Split(strings.TrimSuffix(string(signatureFile), "\n"), "\n")
	if len(lines) != 4 {
		return signature{}, fmt.Errorf("%w: it must have four lines", ErrSignatureMalformed)
	}
	if !strings.HasPrefix(lines[0], untrustedCommentPrefix) {
		return signature{}, fmt.Errorf("%w: the untrusted comment line is missing", ErrSignatureMalformed)
	}
	trustedComment, hasTrustedComment := strings.CutPrefix(lines[2], trustedCommentPrefix)
	if !hasTrustedComment {
		return signature{}, fmt.Errorf("%w: the trusted comment line is missing", ErrSignatureMalformed)
	}

	signed, signedError := base64.StdEncoding.Strict().DecodeString(lines[1])
	if signedError != nil {
		return signature{}, fmt.Errorf("%w: the signature line is not base64", ErrSignatureMalformed)
	}
	if len(signed) != len(prehashedSignatureMarker)+keyIDSize+ed25519.SignatureSize {
		return signature{}, fmt.Errorf("%w: the signature line has the wrong length", ErrSignatureMalformed)
	}
	switch string(signed[:len(prehashedSignatureMarker)]) {
	case prehashedSignatureMarker:
	case legacySignatureMarker:
		return signature{}, ErrLegacySignature
	default:
		return signature{}, fmt.Errorf("%w: the signature algorithm is unknown", ErrSignatureMalformed)
	}

	globalSignature, globalError := base64.StdEncoding.Strict().DecodeString(lines[3])
	if globalError != nil {
		return signature{}, fmt.Errorf("%w: the global signature line is not base64", ErrSignatureMalformed)
	}
	if len(globalSignature) != ed25519.SignatureSize {
		return signature{}, fmt.Errorf("%w: the global signature has the wrong length", ErrSignatureMalformed)
	}

	return signature{
		keyID:             formatKeyID(signed[len(prehashedSignatureMarker) : len(prehashedSignatureMarker)+keyIDSize]),
		manifestSignature: signed[len(prehashedSignatureMarker)+keyIDSize:],
		trustedComment:    trustedComment,
		globalSignature:   globalSignature,
	}, nil
}
