package agentprotocol_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"elohim/internal/shared/agentprotocol"
)

const handshakeTimeout = 10 * time.Second

// selfSignedCertificate returns a new Ed25519 key with a self-signed
// certificate that names no host and chains to nothing: what a hub or a
// pending agent presents, and what Go's own verification rejects.
func selfSignedCertificate(test *testing.T, commonName string) *tls.Certificate {
	test.Helper()
	publicKey, privateKey, generateError := ed25519.GenerateKey(rand.Reader)
	if generateError != nil {
		test.Fatal(generateError)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	encoded, createError := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if createError != nil {
		test.Fatal(createError)
	}
	return &tls.Certificate{Certificate: [][]byte{encoded}, PrivateKey: privateKey}
}

func acceptAnyPeer(tls.ConnectionState) error {
	return nil
}

// hubConfig returns the hub's policy configuration presenting certificate.
func hubConfig(test *testing.T, certificate *tls.Certificate, verifyAgent func(tls.ConnectionState) error) *tls.Config {
	test.Helper()
	config, configError := agentprotocol.HubTLSConfig(
		func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return certificate, nil },
		verifyAgent,
	)
	if configError != nil {
		test.Fatal(configError)
	}
	return config
}

// agentConfig returns the agent's policy configuration presenting certificate.
func agentConfig(test *testing.T, certificate *tls.Certificate, verifyHub func(tls.ConnectionState) error) *tls.Config {
	test.Helper()
	config, configError := agentprotocol.AgentTLSConfig(
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return certificate, nil },
		verifyHub,
	)
	if configError != nil {
		test.Fatal(configError)
	}
	return config
}

type handshakeOutcome struct {
	hubState   tls.ConnectionState
	hubError   error
	agentState tls.ConnectionState
	agentError error
}

type agentHandshake struct {
	state          tls.ConnectionState
	handshakeError error
}

// handshake runs one TLS handshake over loopback, the hub side dialing with
// hubSide and the agent side accepting with agentSide, and returns what each
// side saw. In TLS 1.3 the client finishes before the server has judged the
// client's certificate, so a rejection by the agent shows only in agentError.
func handshake(test *testing.T, hubSide, agentSide *tls.Config) handshakeOutcome {
	test.Helper()
	timeoutContext, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
	defer cancel()

	listener, listenError := (&net.ListenConfig{}).Listen(timeoutContext, "tcp", "127.0.0.1:0")
	if listenError != nil {
		test.Fatal(listenError)
	}
	// Deferred functions run last first: the listener closes, which ends an
	// accept still waiting, and then the agent side's goroutine is waited
	// for, whichever way this function exits.
	agentStopped := make(chan struct{})
	defer func() { <-agentStopped }()
	defer closeAndCheck(test, listener)

	agentDone := make(chan agentHandshake, 1)
	go func() {
		defer close(agentStopped)
		accepted, acceptError := listener.Accept()
		if acceptError != nil {
			agentDone <- agentHandshake{handshakeError: acceptError}
			return
		}
		agentConnection := tls.Server(accepted, agentSide)
		handshakeError := agentConnection.HandshakeContext(timeoutContext)
		// Closed before reporting, so the test never ends with this
		// goroutine still running.
		closeAndCheck(test, accepted)
		agentDone <- agentHandshake{state: agentConnection.ConnectionState(), handshakeError: handshakeError}
	}()

	dialed, dialError := (&net.Dialer{}).DialContext(timeoutContext, "tcp", listener.Addr().String())
	if dialError != nil {
		test.Fatal(dialError)
	}
	hubConnection := tls.Client(dialed, hubSide)
	outcome := handshakeOutcome{hubError: hubConnection.HandshakeContext(timeoutContext)}
	outcome.hubState = hubConnection.ConnectionState()
	if outcome.hubError != nil {
		// Closed before waiting: the agent side may still be waiting for the
		// rest of a handshake the hub side gave up on.
		closeAndCheck(test, dialed)
	} else {
		defer closeAndCheck(test, dialed)
	}
	agentSideResult := <-agentDone
	outcome.agentState = agentSideResult.state
	outcome.agentError = agentSideResult.handshakeError
	return outcome
}

func closeAndCheck(test *testing.T, closer io.Closer) {
	test.Helper()
	if closeError := closer.Close(); closeError != nil {
		test.Errorf("closing: %v", closeError)
	}
}

// AC-2: hub and agent, each with its policy configuration, connect over
// TLS 1.3 and negotiate X25519MLKEM768.
func TestPolicyConfigurationsNegotiateTLS13WithX25519MLKEM768(test *testing.T) {
	outcome := handshake(test,
		hubConfig(test, selfSignedCertificate(test, "hub"), acceptAnyPeer),
		agentConfig(test, selfSignedCertificate(test, "agent"), acceptAnyPeer),
	)
	if outcome.hubError != nil || outcome.agentError != nil {
		test.Fatalf("handshake failed: hub %v, agent %v", outcome.hubError, outcome.agentError)
	}
	wantPolicyConnection(test, "hub", outcome.hubState)
	wantPolicyConnection(test, "agent", outcome.agentState)
}

func wantPolicyConnection(test *testing.T, side string, state tls.ConnectionState) {
	test.Helper()
	if state.Version != tls.VersionTLS13 {
		test.Errorf("%s negotiated version %#x, want TLS 1.3", side, state.Version)
	}
	if state.CurveID != tls.X25519MLKEM768 {
		test.Errorf("%s negotiated key exchange %v, want X25519MLKEM768", side, state.CurveID)
	}
}

// AC-2: a peer that offers only TLS 1.2, or only classical key exchange,
// fails the handshake, in both directions. Each off-policy peer is the
// policy configuration with only that one setting changed, and would be
// accepted otherwise.
func TestOffPolicyPeerFailsTheHandshake(test *testing.T) {
	onlyTLS12 := func(config *tls.Config) {
		config.MinVersion = tls.VersionTLS12
		config.MaxVersion = tls.VersionTLS12 //nolint:gosec // G402: this is the off-policy peer the policy side must refuse
	}
	onlyClassicalKeyExchange := func(config *tls.Config) {
		config.CurvePreferences = []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384}
	}
	cases := []struct {
		name          string
		weaken        func(*tls.Config)
		weakenedIsHub bool
	}{
		{name: "agent refuses a hub offering only TLS 1.2", weaken: onlyTLS12, weakenedIsHub: true},
		{name: "agent refuses a hub offering only classical key exchange", weaken: onlyClassicalKeyExchange, weakenedIsHub: true},
		{name: "hub refuses an agent offering only TLS 1.2", weaken: onlyTLS12, weakenedIsHub: false},
		{name: "hub refuses an agent offering only classical key exchange", weaken: onlyClassicalKeyExchange, weakenedIsHub: false},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			var verifications atomic.Int32
			countingAccept := func(tls.ConnectionState) error {
				verifications.Add(1)
				return nil
			}
			hubSide := hubConfig(test, selfSignedCertificate(test, "hub"), countingAccept)
			agentSide := agentConfig(test, selfSignedCertificate(test, "agent"), countingAccept)
			if testCase.weakenedIsHub {
				testCase.weaken(hubSide)
			} else {
				testCase.weaken(agentSide)
			}

			outcome := handshake(test, hubSide, agentSide)

			policySideError := outcome.hubError
			if testCase.weakenedIsHub {
				policySideError = outcome.agentError
			}
			if policySideError == nil {
				test.Fatal("the policy side completed the handshake with an off-policy peer")
			}
			if outcome.hubError == nil || outcome.agentError == nil {
				test.Errorf("want both sides to fail: hub %v, agent %v", outcome.hubError, outcome.agentError)
			}
			if verifications.Load() != 0 {
				test.Errorf("peer verification ran %d times; the handshake should fail before it", verifications.Load())
			}
		})
	}
}

// AC-2 (security.md, Cryptography): the hub's configuration skips Go's
// verification only to replace it. The agent's self-signed certificate
// reaches verifyAgent unverified, and when verifyAgent refuses it the
// handshake fails with that error.
func TestHubHandshakeFailsWhenAgentIsNotVerified(test *testing.T) {
	refusalError := errors.New("agent certificate refused")
	agentCertificate := selfSignedCertificate(test, "agent")
	var verifiedState atomic.Pointer[tls.ConnectionState]
	refuse := func(state tls.ConnectionState) error {
		verifiedState.Store(&state)
		return refusalError
	}

	outcome := handshake(test,
		hubConfig(test, selfSignedCertificate(test, "hub"), refuse),
		agentConfig(test, agentCertificate, acceptAnyPeer),
	)

	if !errors.Is(outcome.hubError, refusalError) {
		test.Fatalf("hub handshake error = %v, want the verification error", outcome.hubError)
	}
	if outcome.agentError == nil {
		test.Error("the agent side completed a handshake the hub refused")
	}
	state := verifiedState.Load()
	if state == nil {
		test.Fatal("verifyAgent never ran")
	}
	if len(state.PeerCertificates) != 1 || !bytes.Equal(state.PeerCertificates[0].Raw, agentCertificate.Certificate[0]) {
		test.Error("verifyAgent didn't receive the agent's certificate")
	}
	if len(state.VerifiedChains) != 0 {
		test.Error("VerifiedChains isn't empty: Go's verification should be off")
	}
}

// AC-2: the agent's configuration leaves the hub's certificate to verifyHub,
// and when verifyHub refuses it the handshake fails with that error.
func TestAgentHandshakeFailsWhenHubIsNotVerified(test *testing.T) {
	refusalError := errors.New("hub certificate refused")
	hubCertificate := selfSignedCertificate(test, "hub")
	var verifiedState atomic.Pointer[tls.ConnectionState]
	refuse := func(state tls.ConnectionState) error {
		verifiedState.Store(&state)
		return refusalError
	}

	outcome := handshake(test,
		hubConfig(test, hubCertificate, acceptAnyPeer),
		agentConfig(test, selfSignedCertificate(test, "agent"), refuse),
	)

	if !errors.Is(outcome.agentError, refusalError) {
		test.Fatalf("agent handshake error = %v, want the verification error", outcome.agentError)
	}
	state := verifiedState.Load()
	if state == nil {
		test.Fatal("verifyHub never ran")
	}
	if len(state.PeerCertificates) != 1 || !bytes.Equal(state.PeerCertificates[0].Raw, hubCertificate.Certificate[0]) {
		test.Error("verifyHub didn't receive the hub's certificate")
	}
}

// AC-2: the agent's configuration requires a client certificate, so a peer
// that presents none fails the handshake.
func TestAgentHandshakeFailsWithoutClientCertificate(test *testing.T) {
	hubConfigWithoutCertificate := hubConfig(test, &tls.Certificate{}, acceptAnyPeer)

	outcome := handshake(test, hubConfigWithoutCertificate, agentConfig(test, selfSignedCertificate(test, "agent"), acceptAnyPeer))

	if outcome.agentError == nil {
		test.Fatal("the agent completed a handshake with a peer that presented no certificate")
	}
}

// AC-2: neither configuration can be built without its certificate source or
// its peer verification, so none exists that skips them.
func TestTLSConstructorsRequireBothParameters(test *testing.T) {
	hubCertificate := func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &tls.Certificate{}, nil }
	agentCertificate := func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &tls.Certificate{}, nil }

	if config, configError := agentprotocol.HubTLSConfig(hubCertificate, nil); config != nil || !errors.Is(configError, agentprotocol.ErrNoPeerVerification) {
		test.Errorf("HubTLSConfig without verification = %v, %v", config, configError)
	}
	if config, configError := agentprotocol.HubTLSConfig(nil, acceptAnyPeer); config != nil || !errors.Is(configError, agentprotocol.ErrNoCertificateSource) {
		test.Errorf("HubTLSConfig without certificate source = %v, %v", config, configError)
	}
	if config, configError := agentprotocol.AgentTLSConfig(agentCertificate, nil); config != nil || !errors.Is(configError, agentprotocol.ErrNoPeerVerification) {
		test.Errorf("AgentTLSConfig without verification = %v, %v", config, configError)
	}
	if config, configError := agentprotocol.AgentTLSConfig(nil, acceptAnyPeer); config != nil || !errors.Is(configError, agentprotocol.ErrNoCertificateSource) {
		test.Errorf("AgentTLSConfig without certificate source = %v, %v", config, configError)
	}
}
