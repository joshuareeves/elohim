package agents

import (
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"time"

	"elohim/internal/hub/hubkeys"
)

// The hub certificate's validity is fixed and long: agents check only the
// key against their pin, never the dates, so nothing is gained by a period
// that could run out. The end is RFC 5280's "no well-defined expiration".
var (
	hubCertificateNotBefore = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	hubCertificateNotAfter  = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
)

// newHubCertificate builds the certificate the hub presents to agents: self-
// signed with the identity key, for client authentication only. It exists in
// memory only and is built again at every start; agents recognise the hub by
// the key's pin, so a new certificate over the same key changes nothing for
// them. Its private key stays in the vault, behind identity.Signer.
func newHubCertificate(identity *hubkeys.Identity) (*tls.Certificate, error) {
	serialNumber, serialError := newSerialNumber()
	if serialError != nil {
		return nil, fmt.Errorf("creating the hub certificate's serial number: %w", serialError)
	}
	template := &x509.Certificate{
		SerialNumber: serialNumber,
		Subject:      pkix.Name{CommonName: "Elohim hub " + identity.ID},
		NotBefore:    hubCertificateNotBefore,
		NotAfter:     hubCertificateNotAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	encodedCertificate, createError := x509.CreateCertificate(rand.Reader, template, template, identity.Signer.Public(), identity.Signer)
	if createError != nil {
		return nil, fmt.Errorf("creating the hub certificate: %w", createError)
	}
	return &tls.Certificate{Certificate: [][]byte{encodedCertificate}, PrivateKey: identity.Signer}, nil
}

// newSerialNumber returns a random 128-bit certificate serial number.
func newSerialNumber() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
}
