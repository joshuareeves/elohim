package release

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const minisignFixtureFolder = "testdata/minisign"

// readFixture reads one file of the minisign fixture.
func readFixture(test *testing.T, fileName string) []byte {
	test.Helper()
	contents, readError := os.ReadFile(filepath.Clean(filepath.Join(minisignFixtureFolder, fileName)))
	if readError != nil {
		test.Fatalf("reading the fixture: %v", readError)
	}
	return contents
}

// AC-5: the committed fixture, signed with the minisign tool, verifies
// against its committed public key.
func TestMinisignFixtureVerifies(test *testing.T) {
	fixtureKey, isMinisignKey := readPublicKeyFile(test, filepath.Join(minisignFixtureFolder, "minisign.pub"))
	if !isMinisignKey {
		test.Fatal("the fixture's minisign.pub is not a minisign public key")
	}
	manifest, keyID, verifyError := Verify(readFixture(test, "manifest.json"), readFixture(test, "manifest.json.minisig"), []TrustedKey{fixtureKey})
	if verifyError != nil {
		test.Fatalf("Verify(fixture) = %v, want minisign's signature accepted", verifyError)
	}
	// The ID minisign printed when it made the key (the comment in
	// minisign.pub).
	if keyID != "3287C76448BFB083" {
		test.Errorf("key ID = %q, want 3287C76448BFB083", keyID)
	}
	if manifest.Version != "0.0.1-fixture" || len(manifest.Artifacts) != len(requiredArtifacts) {
		test.Errorf("manifest = %+v, want release 0.0.1-fixture with the five required entries", manifest)
	}
}

// AC-5: the same fixture with one byte changed doesn't verify, whichever
// byte of the manifest it is.
func TestMinisignFixtureWithChangedByteFails(test *testing.T) {
	fixtureKey, isMinisignKey := readPublicKeyFile(test, filepath.Join(minisignFixtureFolder, "minisign.pub"))
	if !isMinisignKey {
		test.Fatal("the fixture's minisign.pub is not a minisign public key")
	}
	manifestFile := readFixture(test, "manifest.json")
	signatureFile := readFixture(test, "manifest.json.minisig")
	for position := range manifestFile {
		changed := bytes.Clone(manifestFile)
		changed[position] ^= 0x01
		if _, _, verifyError := Verify(changed, signatureFile, []TrustedKey{fixtureKey}); !errors.Is(verifyError, ErrSignatureInvalid) {
			test.Fatalf("Verify(fixture with byte %d changed) = %v, want ErrSignatureInvalid", position, verifyError)
		}
	}
}
