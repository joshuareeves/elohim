package release

import (
	"bytes"
	"encoding/base64"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const testTrustedComment = "timestamp:1797465600\tfile:manifest.json\thashed"

// AC-4: a prehashed signature by a trusted key verifies, and Verify returns
// the parsed manifest and the key ID as minisign prints it.
func TestVerifyAcceptsTrustedSignature(test *testing.T) {
	signer := newTestSigner(test)
	// A second trusted key, as during a key rotation: the signer is found by
	// its key ID.
	otherSigner := newTestSigner(test)
	trustedKeys := []TrustedKey{otherSigner.trustedKey(test), signer.trustedKey(test)}
	manifestFile := validManifestFile(test)

	manifest, keyID, verifyError := Verify(manifestFile, signer.sign(manifestFile, testTrustedComment), trustedKeys)
	if verifyError != nil {
		test.Fatalf("Verify() = %v, want the signature accepted", verifyError)
	}
	if !reflect.DeepEqual(manifest, validManifest()) {
		test.Errorf("Verify() manifest = %+v, want %+v", manifest, validManifest())
	}
	if keyID != signer.trustedKey(test).KeyID {
		test.Errorf("Verify() key ID = %q, want %q", keyID, signer.trustedKey(test).KeyID)
	}
}

// AC-4: each way a signature can fail is rejected for its own reason, and
// nothing of the manifest is returned.
func TestVerifyRejects(test *testing.T) {
	signer := newTestSigner(test)
	untrustedSigner := newTestSigner(test)
	trustedKeys := []TrustedKey{signer.trustedKey(test)}
	manifestFile := validManifestFile(test)
	signatureFile := signer.sign(manifestFile, testTrustedComment)
	signatureLines := strings.Split(string(signatureFile), "\n")

	changedManifest := bytes.Clone(manifestFile)
	changedManifest[len(changedManifest)/2] ^= 0x01

	// The untrusted signer's signature relabelled with the trusted key's ID:
	// the ID matches, the signature doesn't.
	relabelled := untrustedSigner
	relabelled.keyID = signer.keyID

	overlongComment := strings.Repeat("c", MaximumSignatureSize)

	cases := []struct {
		name          string
		manifestFile  []byte
		signatureFile []byte
		want          error
	}{
		{"legacy signature", manifestFile, signer.signLegacy(manifestFile, testTrustedComment), ErrLegacySignature},
		{"unknown key ID", manifestFile, untrustedSigner.sign(manifestFile, testTrustedComment), ErrUnknownKeyID},
		{"trusted key ID on another key's signature", manifestFile, relabelled.sign(manifestFile, testTrustedComment), ErrSignatureInvalid},
		{"changed manifest byte", changedManifest, signatureFile, ErrSignatureInvalid},
		{"appended manifest byte", append(bytes.Clone(manifestFile), '\n'), signatureFile, ErrSignatureInvalid},
		{"changed trusted comment", manifestFile, bytes.Replace(signatureFile, []byte("file:manifest.json"), []byte("file:manifest.jsan"), 1), ErrTrustedCommentInvalid},
		{"extended trusted comment", manifestFile, bytes.Replace(signatureFile, []byte("\thashed"), []byte("\thashed "), 1), ErrTrustedCommentInvalid},
		{"over-long signature file", manifestFile, signer.sign(manifestFile, overlongComment), ErrSignatureTooLarge},
		{"empty signature file", manifestFile, nil, ErrSignatureMalformed},
		{"three lines", manifestFile, []byte(strings.Join(signatureLines[:3], "\n") + "\n"), ErrSignatureMalformed},
		{"a fifth line", manifestFile, append(bytes.Clone(signatureFile), "extra\n"...), ErrSignatureMalformed},
		{"carriage returns", manifestFile, bytes.ReplaceAll(signatureFile, []byte("\n"), []byte("\r\n")), ErrSignatureMalformed},
		{"no untrusted comment prefix", manifestFile, bytes.Replace(signatureFile, []byte(untrustedCommentPrefix), []byte("comment: "), 1), ErrSignatureMalformed},
		{"no trusted comment prefix", manifestFile, bytes.Replace(signatureFile, []byte("\n"+trustedCommentPrefix), []byte("\ncomment: "), 1), ErrSignatureMalformed},
		{"signature line not base64", manifestFile, replaceLine(signatureLines, 1, "not base64!"), ErrSignatureMalformed},
		{"signature line too short", manifestFile, replaceLine(signatureLines, 1, base64.StdEncoding.EncodeToString([]byte("ED short"))), ErrSignatureMalformed},
		{"signature line too long", manifestFile, replaceLine(signatureLines, 1, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("E"), 75))), ErrSignatureMalformed},
		{"unknown signature algorithm", manifestFile, replaceLine(signatureLines, 1, withMarker(test, signatureLines[1], "XX")), ErrSignatureMalformed},
		{"global signature not base64", manifestFile, replaceLine(signatureLines, 3, "not base64!"), ErrSignatureMalformed},
		{"global signature too short", manifestFile, replaceLine(signatureLines, 3, base64.StdEncoding.EncodeToString([]byte("short"))), ErrSignatureMalformed},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			manifest, keyID, verifyError := Verify(testCase.manifestFile, testCase.signatureFile, trustedKeys)
			if !errors.Is(verifyError, testCase.want) {
				test.Errorf("Verify() = %v, want %v", verifyError, testCase.want)
			}
			if !reflect.DeepEqual(manifest, Manifest{}) || keyID != "" {
				test.Errorf("Verify() returned %+v and key ID %q with an error, want neither", manifest, keyID)
			}
		})
	}
}

// replaceLine returns the signature file with one of its lines replaced.
func replaceLine(signatureLines []string, lineIndex int, replacement string) []byte {
	replaced := append([]string{}, signatureLines...)
	replaced[lineIndex] = replacement
	return []byte(strings.Join(replaced, "\n"))
}

// withMarker returns a signature line with its two-byte algorithm marker
// replaced.
func withMarker(test *testing.T, signatureLine string, marker string) string {
	test.Helper()
	decoded, decodeError := base64.StdEncoding.DecodeString(signatureLine)
	if decodeError != nil {
		test.Fatalf("decoding the signature line: %v", decodeError)
	}
	copy(decoded, marker)
	return base64.StdEncoding.EncodeToString(decoded)
}

// AC-4: the manifest is parsed only after the signature verifies. An invalid
// manifest with a bad signature fails on the signature; the same manifest
// properly signed fails on parsing.
func TestVerifyParsesOnlyAfterSignature(test *testing.T) {
	signer := newTestSigner(test)
	untrustedSigner := newTestSigner(test)
	trustedKeys := []TrustedKey{signer.trustedKey(test)}
	invalidManifestFile := []byte(`{"formatVersion": 2}`)

	_, _, unsignedError := Verify(invalidManifestFile, untrustedSigner.sign(invalidManifestFile, testTrustedComment), trustedKeys)
	if !errors.Is(unsignedError, ErrUnknownKeyID) {
		test.Errorf("Verify(invalid manifest, untrusted signature) = %v, want ErrUnknownKeyID", unsignedError)
	}
	_, _, mismatchedError := Verify(invalidManifestFile, signer.sign(validManifestFile(test), testTrustedComment), trustedKeys)
	if !errors.Is(mismatchedError, ErrSignatureInvalid) {
		test.Errorf("Verify(invalid manifest, another file's signature) = %v, want ErrSignatureInvalid", mismatchedError)
	}
	_, _, signedError := Verify(invalidManifestFile, signer.sign(invalidManifestFile, testTrustedComment), trustedKeys)
	if !errors.Is(signedError, ErrManifestInvalid) {
		test.Errorf("Verify(invalid manifest, trusted signature) = %v, want ErrManifestInvalid", signedError)
	}
}

// AC-4: the verifier enforces the manifest's size cap itself, before any
// signature work, so every caller is covered.
func TestVerifyManifestSizeCap(test *testing.T) {
	signer := newTestSigner(test)
	valid := validManifestFile(test)
	overCap := append(bytes.Clone(valid), bytes.Repeat([]byte(" "), MaximumManifestSize-len(valid)+1)...)
	_, _, verifyError := Verify(overCap, signer.sign(overCap, testTrustedComment), []TrustedKey{signer.trustedKey(test)})
	if !errors.Is(verifyError, ErrManifestTooLarge) {
		test.Errorf("Verify(1 MiB + 1) = %v, want ErrManifestTooLarge", verifyError)
	}
}

// AC-6: with no trusted key, verification fails with an error saying so,
// even for a well-formed signature.
func TestVerifyWithoutTrustedKeys(test *testing.T) {
	signer := newTestSigner(test)
	manifestFile := validManifestFile(test)
	for _, trustedKeys := range [][]TrustedKey{nil, {}} {
		_, _, verifyError := Verify(manifestFile, signer.sign(manifestFile, testTrustedComment), trustedKeys)
		if !errors.Is(verifyError, ErrNoTrustedKeys) {
			test.Errorf("Verify() with no trusted keys = %v, want ErrNoTrustedKeys", verifyError)
		}
	}
	if !strings.Contains(ErrNoTrustedKeys.Error(), "no trusted release key is embedded") {
		test.Errorf("ErrNoTrustedKeys = %q, want it to say no key is embedded", ErrNoTrustedKeys)
	}
}

// A trusted key that isn't a usable Ed25519 key is never matched, rather
// than crashing the verifier.
func TestVerifySkipsUnusableTrustedKey(test *testing.T) {
	signer := newTestSigner(test)
	manifestFile := validManifestFile(test)
	signatureFile := signer.sign(manifestFile, testTrustedComment)

	truncated := signer.trustedKey(test)
	truncated.PublicKey = truncated.PublicKey[:16]
	otherAlgorithm := signer.trustedKey(test)
	otherAlgorithm.Algorithm = "ml-dsa-65"
	for _, trustedKey := range []TrustedKey{truncated, otherAlgorithm} {
		if _, _, verifyError := Verify(manifestFile, signatureFile, []TrustedKey{trustedKey}); !errors.Is(verifyError, ErrUnknownKeyID) {
			test.Errorf("Verify() with an unusable key = %v, want ErrUnknownKeyID", verifyError)
		}
	}
}
