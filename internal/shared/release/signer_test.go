package release

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"testing"

	"golang.org/x/crypto/blake2b"
)

// testSigner stands in for the minisign tool in tests, with a key generated
// per test. The committed fixture under testdata/minisign, signed by the real
// tool, proves this helper and minisign agree on the format.
type testSigner struct {
	keyID      [keyIDSize]byte
	publicKey  ed25519.PublicKey
	privateKey ed25519.PrivateKey
}

func newTestSigner(test *testing.T) testSigner {
	test.Helper()
	publicKey, privateKey, generateError := ed25519.GenerateKey(rand.Reader)
	if generateError != nil {
		test.Fatalf("generating a test key: %v", generateError)
	}
	signer := testSigner{publicKey: publicKey, privateKey: privateKey}
	if _, randomError := rand.Read(signer.keyID[:]); randomError != nil {
		test.Fatalf("generating a test key ID: %v", randomError)
	}
	return signer
}

// publicKeyLine is the base64 line of the signer's minisign public key file.
func (signer testSigner) publicKeyLine() string {
	encoded := append([]byte(publicKeyMarker), signer.keyID[:]...)
	encoded = append(encoded, signer.publicKey...)
	return base64.StdEncoding.EncodeToString(encoded)
}

func (signer testSigner) trustedKey(test *testing.T) TrustedKey {
	test.Helper()
	trustedKey, parseError := ParsePublicKey(signer.publicKeyLine())
	if parseError != nil {
		test.Fatalf("parsing the test public key: %v", parseError)
	}
	return trustedKey
}

// sign returns a minisign prehashed signature file for file, as
// `minisign -S` writes it.
func (signer testSigner) sign(file []byte, trustedComment string) []byte {
	fileHash := blake2b.Sum512(file)
	return signer.signatureFile(prehashedSignatureMarker, ed25519.Sign(signer.privateKey, fileHash[:]), trustedComment)
}

// signLegacy returns a minisign legacy signature file for file, as
// `minisign -S -l` writes it: genuine, but over the file instead of its hash.
func (signer testSigner) signLegacy(file []byte, trustedComment string) []byte {
	return signer.signatureFile(legacySignatureMarker, ed25519.Sign(signer.privateKey, file), trustedComment)
}

// signatureFile lays out a signature file around fileSignature, signing the
// trusted comment as minisign does.
func (signer testSigner) signatureFile(marker string, fileSignature []byte, trustedComment string) []byte {
	signed := append([]byte(marker), signer.keyID[:]...)
	signed = append(signed, fileSignature...)
	globalSignature := ed25519.Sign(signer.privateKey, append(append([]byte{}, fileSignature...), trustedComment...))
	return fmt.Appendf(nil, "%ssignature from a test key\n%s\n%s%s\n%s\n",
		untrustedCommentPrefix, base64.StdEncoding.EncodeToString(signed),
		trustedCommentPrefix, trustedComment, base64.StdEncoding.EncodeToString(globalSignature))
}

// validManifest returns a manifest with exactly the five required entries.
func validManifest() Manifest {
	return Manifest{
		FormatVersion: FormatVersion,
		Version:       "0.3.0",
		Artifacts: []Artifact{
			{Component: ComponentAgent, Kind: KindBinary, OS: "linux", Architecture: "amd64", FileName: "elohim-agent-linux-amd64", SHA256: repeatedDigit('a'), AgentProtocolMajor: 1},
			{Component: ComponentAgent, Kind: KindBinary, OS: "linux", Architecture: "arm64", FileName: "elohim-agent-linux-arm64", SHA256: repeatedDigit('b'), AgentProtocolMajor: 1},
			{Component: ComponentAgent, Kind: KindBinary, OS: "windows", Architecture: "amd64", FileName: "elohim-agent-windows-amd64.exe", SHA256: repeatedDigit('c'), AgentProtocolMajor: 1},
			{Component: ComponentAgent, Kind: KindImage, Digest: "sha256:" + repeatedDigit('d'), AgentProtocolMajor: 1},
			{Component: ComponentHub, Kind: KindImage, Digest: "sha256:" + repeatedDigit('e')},
		},
	}
}

// repeatedDigit returns 64 copies of digit: a stand-in SHA-256 in hex.
func repeatedDigit(digit byte) string {
	digits := make([]byte, 64)
	for position := range digits {
		digits[position] = digit
	}
	return string(digits)
}

// validManifestFile returns validManifest in its canonical encoding.
func validManifestFile(test *testing.T) []byte {
	test.Helper()
	encoded, encodeError := validManifest().Encode()
	if encodeError != nil {
		test.Fatalf("encoding the valid manifest: %v", encodeError)
	}
	return encoded
}
