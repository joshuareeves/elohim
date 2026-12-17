package agentprotocol_test

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"testing"

	"elohim/internal/shared/agentprotocol"
)

// AC-10 (shared pin function): the pin is "sha256:" and the lower-case hex
// SHA-256 of the SubjectPublicKeyInfo, and a certificate's
// RawSubjectPublicKeyInfo gives the same pin as the key itself.
func TestHubPinIsTheSHA256OfTheEncodedPublicKey(test *testing.T) {
	certificate := selfSignedCertificate(test, "hub")
	publicKey := certificate.PrivateKey.(ed25519.PrivateKey).Public()
	encodedPublicKey, encodeError := x509.MarshalPKIXPublicKey(publicKey)
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	digest := sha256.Sum256(encodedPublicKey)
	want := "sha256:" + hex.EncodeToString(digest[:])

	if pin := agentprotocol.HubPin(encodedPublicKey); pin != want {
		test.Errorf("pin of the key = %s, want %s", pin, want)
	}
	parsed, parseError := x509.ParseCertificate(certificate.Certificate[0])
	if parseError != nil {
		test.Fatal(parseError)
	}
	if pin := agentprotocol.HubPin(parsed.RawSubjectPublicKeyInfo); pin != want {
		test.Errorf("pin of the certificate's key = %s, want %s", pin, want)
	}
}
