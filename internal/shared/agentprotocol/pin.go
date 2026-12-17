package agentprotocol

import (
	"crypto/sha256"
	"encoding/hex"
)

// HubPinPrefix starts every hub pin and names its hash.
const HubPinPrefix = "sha256:"

// HubPin returns the pin of a hub identity key: "sha256:" and the lower-case
// hexadecimal SHA-256 of encodedPublicKey, the key's DER-encoded
// SubjectPublicKeyInfo (x509.MarshalPKIXPublicKey, or a certificate's
// RawSubjectPublicKeyInfo). The hub computes the pin it hands out with it,
// and the agent the pin of the key a peer presented, so both always derive
// it the same way. Compare two pins with subtle.ConstantTimeCompare.
func HubPin(encodedPublicKey []byte) string {
	digest := sha256.Sum256(encodedPublicKey)
	return HubPinPrefix + hex.EncodeToString(digest[:])
}
