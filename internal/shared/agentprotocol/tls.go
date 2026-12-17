package agentprotocol

import (
	"crypto/tls"
	"errors"
)

// ErrNoCertificateSource is returned by the TLS constructors when the
// function that supplies this side's certificate is nil.
var ErrNoCertificateSource = errors.New("agentprotocol: no certificate source")

// ErrNoPeerVerification is returned by the TLS constructors when the
// function that verifies the peer is nil. Go's own certificate verification
// is off on both sides, so that function is the only check of who the peer
// is.
var ErrNoPeerVerification = errors.New("agentprotocol: no peer verification")

// HubTLSConfig returns the TLS client configuration for the hub's connection
// to an agent: TLS 1.3 only, with X25519MLKEM768 as the only key exchange
// (ARCHITECTURE.md §9.6). Use it for every connection the hub makes to an
// agent; never build that tls.Config by hand.
//
// hubCertificate supplies the hub's identity certificate for each handshake.
//
// verifyAgent is the only check of the agent's certificate. Go's own
// verification is off, because it rejects all three certificates an agent
// may present: a pending agent's self-signed one, one named only by its
// machine-ID URI, and an expired one presented only to renew. verifyAgent
// runs on every handshake and must return an error unless
// ConnectionState.PeerCertificates[0] is acceptable for the machine being
// dialed; the handshake then fails. PeerCertificates holds only what the
// agent sent; VerifiedChains is always empty.
//
// verifyAgent must only accept or refuse, with no side effect: on the client
// side of TLS 1.3 it runs before the agent has proven it holds the
// certificate's key. crypto/tls checks that proof after verifyAgent returns,
// and fails the handshake without it, so act on an acceptance only once the
// connection is ready.
//
// It returns ErrNoCertificateSource or ErrNoPeerVerification when a
// parameter is nil.
func HubTLSConfig(
	hubCertificate func(*tls.CertificateRequestInfo) (*tls.Certificate, error),
	verifyAgent func(tls.ConnectionState) error,
) (*tls.Config, error) {
	if hubCertificate == nil {
		return nil, ErrNoCertificateSource
	}
	if verifyAgent == nil {
		return nil, ErrNoPeerVerification
	}
	return &tls.Config{
		MinVersion:           tls.VersionTLS13,
		CurvePreferences:     []tls.CurveID{tls.X25519MLKEM768},
		GetClientCertificate: hubCertificate,
		// security.md's one allowed use (Cryptography): Go's client check
		// can't accept the certificates agents present (see the doc comment),
		// so verifyAgent, which is never nil here, does all of it instead.
		InsecureSkipVerify: true, //nolint:gosec // G402: replaced by the mandatory VerifyConnection below, the exception security.md allows
		VerifyConnection:   verifyAgent,
	}, nil
}

// AgentTLSConfig returns the TLS server configuration for the agent's
// listener: TLS 1.3 only, with X25519MLKEM768 as the only key exchange
// (ARCHITECTURE.md §9.6), and a client certificate required. Use it for the
// agent's listener; never build that tls.Config by hand.
//
// agentCertificate supplies the agent's certificate for each handshake, so a
// renewed certificate is used without a restart.
//
// verifyHub is the only check of the hub's certificate: the hub's
// certificate is self-signed, so there is no chain for Go to verify, and
// the agent checks only the pinned key. verifyHub runs on every handshake
// and must return an error unless ConnectionState.PeerCertificates[0] holds
// the pinned key; the handshake then fails before any RPC. VerifiedChains
// is always empty.
//
// verifyHub must only accept or refuse, with no side effect: on the server
// side of TLS 1.3 it runs before the hub has proven it holds the
// certificate's key. crypto/tls checks that proof after verifyHub returns,
// and fails the handshake without it.
//
// Session resumption is off, so every connection runs a full handshake in
// which the hub proves it holds its key.
//
// It returns ErrNoCertificateSource or ErrNoPeerVerification when a
// parameter is nil.
func AgentTLSConfig(
	agentCertificate func(*tls.ClientHelloInfo) (*tls.Certificate, error),
	verifyHub func(tls.ConnectionState) error,
) (*tls.Config, error) {
	if agentCertificate == nil {
		return nil, ErrNoCertificateSource
	}
	if verifyHub == nil {
		return nil, ErrNoPeerVerification
	}
	return &tls.Config{
		MinVersion:       tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768},
		GetCertificate:   agentCertificate,
		// Not RequireAndVerifyClientCert: the hub's certificate has no chain
		// to verify. verifyHub, which is never nil here, checks the pin.
		ClientAuth:             tls.RequireAnyClientCert,
		VerifyConnection:       verifyHub,
		SessionTicketsDisabled: true,
	}, nil
}
