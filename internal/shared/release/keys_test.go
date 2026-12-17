package release

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repositoryRoot is the repo's root as seen from this package's folder,
// where `go test` runs.
const repositoryRoot = "../../.."

// AC-6: the committed key file loads. It holds no key until the real release
// key exists, and verifying with it then fails saying no key is embedded.
func TestEmbeddedTrustedKeysLoad(test *testing.T) {
	trustedKeys, loadError := EmbeddedTrustedKeys()
	if loadError != nil {
		test.Fatalf("EmbeddedTrustedKeys() = %v, want the committed key file to load", loadError)
	}
	if len(trustedKeys) != 0 {
		return
	}
	signer := newTestSigner(test)
	manifestFile := validManifestFile(test)
	_, _, verifyError := Verify(manifestFile, signer.sign(manifestFile, testTrustedComment), trustedKeys)
	if !errors.Is(verifyError, ErrNoTrustedKeys) {
		test.Errorf("Verify() with the embedded keys = %v, want ErrNoTrustedKeys", verifyError)
	}
}

// AC-6: a key file gives each key's ID, algorithm and public key.
func TestParseTrustedKeys(test *testing.T) {
	firstSigner := newTestSigner(test)
	secondSigner := newTestSigner(test)
	firstSigner.keyID = [keyIDSize]byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef}
	document := fmt.Sprintf(`{"keys": [{"algorithm": "ed25519", "publicKey": %q}, {"algorithm": "ed25519", "publicKey": %q}]}`,
		firstSigner.publicKeyLine(), secondSigner.publicKeyLine())

	trustedKeys, parseError := ParseTrustedKeys([]byte(document))
	if parseError != nil {
		test.Fatalf("ParseTrustedKeys() = %v", parseError)
	}
	if len(trustedKeys) != 2 {
		test.Fatalf("ParseTrustedKeys() gave %d keys, want 2", len(trustedKeys))
	}
	// minisign prints the key ID bytes as a little-endian number.
	if trustedKeys[0].KeyID != "EFCDAB8967452301" {
		test.Errorf("KeyID = %q, want EFCDAB8967452301", trustedKeys[0].KeyID)
	}
	if trustedKeys[0].Algorithm != AlgorithmEd25519 || !bytes.Equal(trustedKeys[0].PublicKey, firstSigner.publicKey) {
		test.Errorf("first key = %+v, want the first signer's Ed25519 key", trustedKeys[0])
	}
	if !bytes.Equal(trustedKeys[1].PublicKey, secondSigner.publicKey) {
		test.Errorf("second key = %+v, want the second signer's key", trustedKeys[1])
	}

	noKeys, emptyError := ParseTrustedKeys([]byte(`{"keys": []}`))
	if emptyError != nil || len(noKeys) != 0 {
		test.Errorf("ParseTrustedKeys(no keys) = %v, %v, want an empty list", noKeys, emptyError)
	}
}

// A mistake in the key file is an error, never a silently dropped key.
func TestParseTrustedKeysRejects(test *testing.T) {
	keyLine := newTestSigner(test).publicKeyLine()
	legacyMarked := newTestSigner(test)
	wrongMarker := "RUQ" + legacyMarked.publicKeyLine()[3:] // "ED" in place of "Ed"
	cases := []struct {
		name     string
		document string
	}{
		{"not JSON", `keys`},
		{"keys missing", `{}`},
		{"keys null", `{"keys": null}`},
		{"unknown field", fmt.Sprintf(`{"keys": [{"algorithm": "ed25519", "publicKey": %q, "comment": "x"}]}`, keyLine)},
		{"unknown algorithm", fmt.Sprintf(`{"keys": [{"algorithm": "ml-dsa-65", "publicKey": %q}]}`, keyLine)},
		{"algorithm missing", fmt.Sprintf(`{"keys": [{"publicKey": %q}]}`, keyLine)},
		{"key not base64", `{"keys": [{"algorithm": "ed25519", "publicKey": "not base64!"}]}`},
		{"key too short", `{"keys": [{"algorithm": "ed25519", "publicKey": "RWQ="}]}`},
		{"key wrong marker", fmt.Sprintf(`{"keys": [{"algorithm": "ed25519", "publicKey": %q}]}`, wrongMarker)},
		{"key ID twice", fmt.Sprintf(`{"keys": [{"algorithm": "ed25519", "publicKey": %q}, {"algorithm": "ed25519", "publicKey": %q}]}`, keyLine, keyLine)},
		{"name twice", fmt.Sprintf(`{"keys": [], "keys": [{"algorithm": "ed25519", "publicKey": %q}]}`, keyLine)},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			if trustedKeys, parseError := ParseTrustedKeys([]byte(testCase.document)); parseError == nil {
				test.Errorf("ParseTrustedKeys() = %+v, want an error", trustedKeys)
			}
		})
	}
}

// fixtureKeysAmong returns the path of every minisign public key file
// (*.pub) in a testdata folder under root whose key is one of trustedKeys,
// and how many minisign public keys it compared. A *.pub file with neither
// minisign's comment header nor a minisign key on its first line, such as an
// SSH fixture, is skipped; one with the header that doesn't parse fails the
// test.
// Fixture keys exist so tests can verify fixtures; their secret halves are
// worthless, so one in the trusted key file would let anyone sign a release.
func fixtureKeysAmong(test *testing.T, root string, trustedKeys []TrustedKey) (matches []string, fixtureKeyCount int) {
	test.Helper()
	trustedPublicKeys := make(map[string]struct{}, len(trustedKeys))
	for _, trustedKey := range trustedKeys {
		trustedPublicKeys[string(trustedKey.PublicKey)] = struct{}{}
	}
	walkError := filepath.WalkDir(root, func(path string, entry fs.DirEntry, entryError error) error {
		if entryError != nil {
			return entryError
		}
		if entry.IsDir() {
			// Dependencies and git's own files hold no fixtures of ours.
			if entry.Name() == "node_modules" || entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		isFixture := strings.Contains(filepath.ToSlash(path), "/testdata/")
		if !isFixture || filepath.Ext(path) != ".pub" {
			return nil
		}
		fixtureKey, isMinisignKey := readPublicKeyFile(test, path)
		if !isMinisignKey {
			return nil
		}
		fixtureKeyCount++
		if _, trusted := trustedPublicKeys[string(fixtureKey.PublicKey)]; trusted {
			matches = append(matches, path)
		}
		return nil
	})
	if walkError != nil {
		test.Fatalf("walking %s for fixture keys: %v", root, walkError)
	}
	return matches, fixtureKeyCount
}

// readPublicKeyFile reads a minisign public key file. It reports false for
// a file that clearly isn't one, and fails the test for one that claims to
// be and can't be read as a key.
func readPublicKeyFile(test *testing.T, path string) (publicKey TrustedKey, isMinisignKey bool) {
	test.Helper()
	contents, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		test.Fatalf("reading %s: %v", path, readError)
	}
	publicKey, isMinisignKey, parseError := parsePublicKeyFile(contents)
	if parseError != nil {
		test.Fatalf("parsing the public key in %s: %v", path, parseError)
	}
	return publicKey, isMinisignKey
}

// parsePublicKeyFile reads the contents of a minisign public key file: a
// comment line, then the base64 key line, or the key line alone. Only a file
// with neither minisign's comment header nor a key on its first line is "not
// a minisign key" (false, no error). Once the header is there, a key line
// that doesn't parse is an error, so a damaged or oddly laid out fixture key
// can't slip past the trusted-key comparison.
func parsePublicKeyFile(contents []byte) (publicKey TrustedKey, isMinisignKey bool, parseError error) {
	lines := strings.Split(string(contents), "\n")
	if !strings.HasPrefix(lines[0], untrustedCommentPrefix) {
		// A key file made by hand may hold the key line alone.
		bareKey, bareError := ParsePublicKey(strings.TrimSpace(lines[0]))
		return bareKey, bareError == nil, nil
	}
	if len(lines) < 2 {
		return TrustedKey{}, true, errors.New("the key line is missing")
	}
	publicKey, parseError = ParsePublicKey(strings.TrimSpace(lines[1]))
	return publicKey, true, parseError
}

// AC-6: which testdata *.pub files the fixture-key check compares. A file
// with minisign's header is always compared or fails the check, and a bare
// key line is compared too; only a file with neither is skipped.
func TestParsePublicKeyFile(test *testing.T) {
	signer := newTestSigner(test)
	header := untrustedCommentPrefix + "minisign public key\n"

	// Anything after the key line doesn't hide the key.
	publicKey, isMinisignKey, parseError := parsePublicKeyFile([]byte(header + signer.publicKeyLine() + "\n\na note added below the key\n"))
	if parseError != nil || !isMinisignKey || !bytes.Equal(publicKey.PublicKey, signer.publicKey) {
		test.Errorf("parsePublicKeyFile(key with trailing lines) = %+v, %v, %v, want the signer's key", publicKey, isMinisignKey, parseError)
	}

	unparseable := []string{
		header + "not a key line\n",
		header + signer.publicKeyLine()[:20] + "\n",
		header + "\n" + signer.publicKeyLine() + "\n",
		header,
		strings.TrimSuffix(header, "\n"),
	}
	for _, contents := range unparseable {
		if _, isMinisignKey, parseError := parsePublicKeyFile([]byte(contents)); !isMinisignKey || parseError == nil {
			test.Errorf("parsePublicKeyFile(%q) = %v, %v, want a minisign key file that fails to parse", contents, isMinisignKey, parseError)
		}
	}

	// The key line alone, without minisign's header, is still a key.
	bareKey, isBareKey, bareError := parsePublicKeyFile([]byte(signer.publicKeyLine() + "\n"))
	if bareError != nil || !isBareKey || !bytes.Equal(bareKey.PublicKey, signer.publicKey) {
		test.Errorf("parsePublicKeyFile(bare key line) = %+v, %v, %v, want the signer's key", bareKey, isBareKey, bareError)
	}

	notMinisign := []string{"", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFixtureNotAMinisignKey fixture\n", "not a key line\n"}
	for _, contents := range notMinisign {
		if _, isMinisignKey, parseError := parsePublicKeyFile([]byte(contents)); isMinisignKey || parseError != nil {
			test.Errorf("parsePublicKeyFile(%q) = %v, %v, want it skipped as not a minisign key file", contents, isMinisignKey, parseError)
		}
	}
}

// AC-6: `task check` fails if the embedded key file trusts a key from the
// test fixtures anywhere in the repo.
func TestEmbeddedTrustedKeysHoldNoFixtureKey(test *testing.T) {
	trustedKeys, loadError := EmbeddedTrustedKeys()
	if loadError != nil {
		test.Fatalf("EmbeddedTrustedKeys() = %v", loadError)
	}
	matches, fixtureKeyCount := fixtureKeysAmong(test, repositoryRoot, trustedKeys)
	if len(matches) != 0 {
		test.Errorf("trusted-keys.json trusts the fixture key(s) in %v; a release build must embed only real release keys", matches)
	}
	// The minisign fixture's key is always there to find; finding none
	// means the search is broken, not that the key file is clean.
	if fixtureKeyCount == 0 {
		test.Errorf("found no fixture public keys under %s, want at least testdata/minisign/minisign.pub", repositoryRoot)
	}
}

// AC-6: the fixture-key check does find a trusted fixture key, wherever in
// the tree its testdata folder is, and ignores keys outside testdata.
func TestFixtureKeyCheckFindsTrustedFixtureKey(test *testing.T) {
	fixtureSigner := newTestSigner(test)
	otherFixtureSigner := newTestSigner(test)
	releaseSigner := newTestSigner(test)
	root := test.TempDir()
	writePublicKeyFile(test, filepath.Join(root, "internal", "some", "testdata", "nested", "fixture.pub"), fixtureSigner)
	writePublicKeyFile(test, filepath.Join(root, "cmd", "testdata", "other.pub"), otherFixtureSigner)
	// Another kind of public key among the fixtures is not the check's concern.
	sshKeyPath := filepath.Join(root, "internal", "some", "testdata", "id_ed25519.pub")
	if writeError := os.WriteFile(sshKeyPath, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFixtureNotAMinisignKey fixture\n"), 0o600); writeError != nil {
		test.Fatalf("writing %s: %v", sshKeyPath, writeError)
	}
	// Outside any testdata folder, so not a fixture.
	writePublicKeyFile(test, filepath.Join(root, "docs", "release.pub"), releaseSigner)

	clean := []TrustedKey{releaseSigner.trustedKey(test)}
	if matches, fixtureKeyCount := fixtureKeysAmong(test, root, clean); len(matches) != 0 || fixtureKeyCount != 2 {
		test.Errorf("fixtureKeysAmong(clean keys) = %v of %d fixture keys, want none of 2", matches, fixtureKeyCount)
	}
	tainted := []TrustedKey{releaseSigner.trustedKey(test), fixtureSigner.trustedKey(test)}
	matches, _ := fixtureKeysAmong(test, root, tainted)
	if len(matches) != 1 || !strings.HasSuffix(filepath.ToSlash(matches[0]), "testdata/nested/fixture.pub") {
		test.Errorf("fixtureKeysAmong(tainted keys) = %v, want the trusted fixture key found", matches)
	}
}

// writePublicKeyFile writes signer's public key as `minisign -G` does.
func writePublicKeyFile(test *testing.T, path string, signer testSigner) {
	test.Helper()
	if makeError := os.MkdirAll(filepath.Dir(path), 0o750); makeError != nil {
		test.Fatalf("creating the folder for %s: %v", path, makeError)
	}
	contents := fmt.Sprintf("%sminisign public key %s\n%s\n", untrustedCommentPrefix, signer.trustedKey(test).KeyID, signer.publicKeyLine())
	if writeError := os.WriteFile(path, []byte(contents), 0o600); writeError != nil {
		test.Fatalf("writing %s: %v", path, writeError)
	}
}
