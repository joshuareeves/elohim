// Package releasetest signs release manifests in tests outside package
// release, with a key generated per test, as the minisign tool would. Only
// tests import it: production code never signs (package release).
package releasetest

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/blake2b"

	"elohim/internal/shared/release"
)

// Signer stands in for `minisign -S` with a test key. The release package's
// committed fixture, signed by the real tool, proves the format matches.
type Signer struct {
	keyID      [8]byte
	publicKey  ed25519.PublicKey
	privateKey ed25519.PrivateKey
}

// NewSigner returns a signer with a new key, failing test if one can't be
// made.
func NewSigner(test testing.TB) Signer {
	test.Helper()
	publicKey, privateKey, generateError := ed25519.GenerateKey(rand.Reader)
	if generateError != nil {
		test.Fatalf("generating a test key: %v", generateError)
	}
	signer := Signer{publicKey: publicKey, privateKey: privateKey}
	if _, randomError := rand.Read(signer.keyID[:]); randomError != nil {
		test.Fatalf("generating a test key ID: %v", randomError)
	}
	return signer
}

// TrustedKey returns the signer's public key, for passing to code under test
// as its trusted keys.
func (signer Signer) TrustedKey(test testing.TB) release.TrustedKey {
	test.Helper()
	encoded := append([]byte("Ed"), signer.keyID[:]...)
	encoded = append(encoded, signer.publicKey...)
	trustedKey, parseError := release.ParsePublicKey(base64.StdEncoding.EncodeToString(encoded))
	if parseError != nil {
		test.Fatalf("parsing the test public key: %v", parseError)
	}
	return trustedKey
}

// Sign returns a minisign prehashed signature file for file, as
// `minisign -S` writes it.
func (signer Signer) Sign(file []byte) []byte {
	fileHash := blake2b.Sum512(file)
	fileSignature := ed25519.Sign(signer.privateKey, fileHash[:])
	signed := append([]byte("ED"), signer.keyID[:]...)
	signed = append(signed, fileSignature...)
	trustedComment := "timestamp:1765962000\tfile:manifest.json\thashed"
	globalSignature := ed25519.Sign(signer.privateKey, append(append([]byte{}, fileSignature...), trustedComment...))
	return fmt.Appendf(nil, "untrusted comment: signature from a test key\n%s\ntrusted comment: %s\n%s\n",
		base64.StdEncoding.EncodeToString(signed), trustedComment, base64.StdEncoding.EncodeToString(globalSignature))
}

// Manifest returns a valid manifest of releaseVersion with the five required
// entries, in its canonical encoding, failing test if it doesn't encode.
func Manifest(test testing.TB, releaseVersion string) []byte {
	test.Helper()
	encoded, encodeError := release.Manifest{
		FormatVersion: release.FormatVersion,
		Version:       releaseVersion,
		Artifacts: []release.Artifact{
			{Component: release.ComponentAgent, Kind: release.KindBinary, OS: "linux", Architecture: "amd64", FileName: "elohim-agent-linux-amd64", SHA256: strings.Repeat("a", 64), AgentProtocolMajor: 1},
			{Component: release.ComponentAgent, Kind: release.KindBinary, OS: "linux", Architecture: "arm64", FileName: "elohim-agent-linux-arm64", SHA256: strings.Repeat("b", 64), AgentProtocolMajor: 1},
			{Component: release.ComponentAgent, Kind: release.KindBinary, OS: "windows", Architecture: "amd64", FileName: "elohim-agent-windows-amd64.exe", SHA256: strings.Repeat("c", 64), AgentProtocolMajor: 1},
			{Component: release.ComponentAgent, Kind: release.KindImage, Digest: "sha256:" + strings.Repeat("d", 64), AgentProtocolMajor: 1},
			{Component: release.ComponentHub, Kind: release.KindImage, Digest: "sha256:" + strings.Repeat("e", 64)},
		},
	}.Encode()
	if encodeError != nil {
		test.Fatalf("encoding a test manifest: %v", encodeError)
	}
	return encoded
}
