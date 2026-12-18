package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/agent-enrollment; AC numbers refer to it.

// beginRenewal calls BeginRenewal and returns the public key of the
// certificate signing request the agent answered with, after checking that
// the request is signed by that key.
func beginRenewal(test *testing.T, client agentprotocol.AgentClient) ed25519.PublicKey {
	test.Helper()
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	response, beginError := client.BeginRenewal(timeoutContext, &agentprotocol.BeginRenewalRequest{})
	if beginError != nil {
		test.Fatal(beginError)
	}
	signingRequest, parseError := x509.ParseCertificateRequest(response.GetCertificateSigningRequest())
	if parseError != nil {
		test.Fatal(parseError)
	}
	if signatureError := signingRequest.CheckSignature(); signatureError != nil {
		test.Fatalf("the signing request isn't signed by its own key: %v", signatureError)
	}
	requestKey, isEd25519 := signingRequest.PublicKey.(ed25519.PublicKey)
	if !isEd25519 {
		test.Fatalf("the signing request is for a %T, want an Ed25519 key", signingRequest.PublicKey)
	}
	return requestKey
}

// completeRenewal calls CompleteRenewal with a certificate and returns the
// call's error.
func completeRenewal(client agentprotocol.AgentClient, encodedCertificate []byte) error {
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	_, completeError := client.CompleteRenewal(timeoutContext, &agentprotocol.CompleteRenewalRequest{Certificate: encodedCertificate})
	return completeError
}

// renewableState stores an enrolled agent's state, with the hash of the
// token it enrolled with, in a new state folder.
func renewableState(test *testing.T, hubPin string) (State, string) {
	test.Helper()
	state := enrolledState(test, hubPin)
	usedToken, _ := newToken(test)
	usedTokenHash := sha256.Sum256(usedToken)
	state.UsedTokenHash = usedTokenHash[:]
	stateDirectory := test.TempDir()
	if saveError := SaveState(stateDirectory, state); saveError != nil {
		test.Fatal(saveError)
	}
	return state, stateDirectory
}

// readStateContent reads the state file as it is on disk.
func readStateContent(test *testing.T, stateDirectory string) []byte {
	test.Helper()
	content, readError := os.ReadFile(filepath.Clean(filepath.Join(stateDirectory, stateFileName)))
	if readError != nil {
		test.Fatal(readError)
	}
	return content
}

// certify returns a certificate, in DER, that the agent CA signed for
// publicKey, as the hub does for the key of a renewal's signing request.
func (agentCA testAgentCA) certify(test *testing.T, publicKey ed25519.PublicKey) []byte {
	test.Helper()
	template := signCertificate(test, "machine", newKey(test), agentCA.certificate, agentCA.privateKey, false)
	encodedCertificate, createError := x509.CreateCertificate(rand.Reader, template, agentCA.certificate, publicKey, agentCA.privateKey)
	if createError != nil {
		test.Fatal(createError)
	}
	return encodedCertificate
}

// AC-18: for a renewal the agent generates a new key, a different one at
// every BeginRenewal and never the key of its certificate, and returns a
// signing request for it. Until the certificate arrives nothing changes:
// the agent presents its old certificate and its state file is untouched.
func TestBeginRenewalReturnsARequestForANewKey(test *testing.T) {
	hub := newTestHub(test)
	oldState, stateDirectory := renewableState(test, hub.pin)
	contentBefore := readStateContent(test, stateDirectory)
	running := startServerIn(test, oldState, stateDirectory, neverLimited(), discardLogger(), handshakeTimeout)
	var seenAgent atomic.Pointer[x509.Certificate]
	client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))

	firstKey := beginRenewal(test, client)
	secondKey := beginRenewal(test, client)
	if firstKey.Equal(oldState.PrivateKey.Public()) || secondKey.Equal(oldState.PrivateKey.Public()) {
		test.Error("the signing request is for the key of the agent's current certificate")
	}
	if firstKey.Equal(secondKey) {
		test.Error("two renewals were begun with the same key")
	}
	if !bytes.Equal(readStateContent(test, stateDirectory), contentBefore) {
		test.Error("beginning a renewal changed the state file")
	}
	if callError := heartbeat(dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))); callError != nil {
		test.Fatal(callError)
	}
	if !seenAgent.Load().Equal(oldState.Certificate) {
		test.Error("the agent stopped presenting its certificate before the new one arrived")
	}
}

// AC-18: when the hub delivers the certificate for the renewal key, the
// agent stores the new key and certificate together, keeping the hub pin
// and the used token's hash, and presents the new certificate from the next
// connection, without a restart and after one. The renewal key is spent: a
// second CompleteRenewal needs a new BeginRenewal.
func TestCompleteRenewalStoresTheNewKeyAndCertificateAndPresentsThem(test *testing.T) {
	hub := newTestHub(test)
	agentCA := newTestAgentCA(test)
	oldState, stateDirectory := renewableState(test, hub.pin)
	logs := &synchronizedBuffer{}
	running := startServerIn(test, oldState, stateDirectory, neverLimited(), slog.New(slog.NewJSONHandler(logs, nil)), handshakeTimeout)
	var seenAgent atomic.Pointer[x509.Certificate]
	client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))

	renewalKey := beginRenewal(test, client)
	encodedCertificate := agentCA.certify(test, renewalKey)
	if completeError := completeRenewal(client, encodedCertificate); completeError != nil {
		test.Fatal(completeError)
	}
	// On the connection it arrived on, the agent still serves.
	if callError := heartbeat(client); callError != nil {
		test.Errorf("the connection the renewal ran on stopped working: %v", callError)
	}

	storedState, loadError := LoadState(stateDirectory)
	if loadError != nil {
		test.Fatalf("the state file after the renewal: %v", loadError)
	}
	if !bytes.Equal(storedState.Certificate.Raw, encodedCertificate) || !renewalKey.Equal(storedState.PrivateKey.Public()) {
		test.Error("the state file doesn't hold the new certificate with the renewal key")
	}
	if storedState.HubPin != oldState.HubPin || !bytes.Equal(storedState.UsedTokenHash, oldState.UsedTokenHash) || len(storedState.Token) != 0 {
		test.Error("the renewal changed the hub pin or the used token's hash, or stored a token")
	}
	if callError := heartbeat(dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))); callError != nil {
		test.Fatal(callError)
	}
	if !bytes.Equal(seenAgent.Load().Raw, encodedCertificate) {
		test.Error("the next connection didn't present the new certificate")
	}
	if !strings.Contains(logs.String(), "renewed: the new key and certificate are stored and presented from the next connection") {
		test.Errorf("the agent didn't log the renewal: %s", logs.String())
	}

	if completeError := completeRenewal(client, encodedCertificate); status.Code(completeError) != codes.FailedPrecondition {
		test.Errorf("a second CompleteRenewal for the spent key: %v, want FailedPrecondition", completeError)
	}

	restarted := startServerIn(test, storedState, stateDirectory, neverLimited(), discardLogger(), handshakeTimeout)
	if callError := heartbeat(dialAgent(test, restarted.address, hubTLSConfig(test, hub.presented(), &seenAgent))); callError != nil {
		test.Fatal(callError)
	}
	if !bytes.Equal(seenAgent.Load().Raw, encodedCertificate) {
		test.Error("the restarted agent didn't present the new certificate")
	}
}

// AC-18, AC-19 (settled: the agent side): the agent takes a renewal's
// certificate only if a renewal was begun and the certificate parses and is
// for that renewal's key: not for its current key, and not for the key of
// an earlier BeginRenewal. Anything else is refused, and the agent keeps
// its old key and certificate, in memory and on disk.
func TestCompleteRenewalRefusesACertificateItCannotUse(test *testing.T) {
	hub := newTestHub(test)
	agentCA := newTestAgentCA(test)
	oldState, stateDirectory := renewableState(test, hub.pin)
	contentBefore := readStateContent(test, stateDirectory)
	running := startServerIn(test, oldState, stateDirectory, neverLimited(), discardLogger(), handshakeTimeout)
	var seenAgent atomic.Pointer[x509.Certificate]
	client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))
	certificateFor := func(publicKey ed25519.PublicKey) []byte { return agentCA.certify(test, publicKey) }

	currentKey, _ := oldState.PrivateKey.Public().(ed25519.PublicKey)
	if completeError := completeRenewal(client, certificateFor(currentKey)); status.Code(completeError) != codes.FailedPrecondition {
		test.Errorf("CompleteRenewal before any BeginRenewal: %v, want FailedPrecondition", completeError)
	}

	replacedKey := beginRenewal(test, client)
	beginRenewal(test, client)
	otherKey, _ := newKey(test).Public().(ed25519.PublicKey)
	unusableCertificates := map[string][]byte{
		"nothing":                                     nil,
		"not a certificate":                           []byte("not a certificate"),
		"a certificate for another key":               certificateFor(otherKey),
		"a certificate for the agent's current key":   certificateFor(currentKey),
		"a certificate for an earlier renewal's key":  certificateFor(replacedKey),
		"the agent's current certificate, sent again": oldState.Certificate.Raw,
	}
	for name, deliveredCertificate := range unusableCertificates {
		if completeError := completeRenewal(client, deliveredCertificate); status.Code(completeError) != codes.InvalidArgument {
			test.Errorf("%s: error %v, want InvalidArgument", name, completeError)
		}
	}

	if !bytes.Equal(readStateContent(test, stateDirectory), contentBefore) {
		test.Error("a refused certificate changed the state file")
	}
	if callError := heartbeat(dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))); callError != nil {
		test.Fatal(callError)
	}
	if !seenAgent.Load().Equal(oldState.Certificate) {
		test.Error("the agent no longer presents its old certificate")
	}
}

// AC-19 (the agent restarts between begin and complete): the renewal key
// isn't stored, so a restarted agent refuses the certificate for it and
// keeps its old key and certificate. A renewal begun again after the
// restart completes.
func TestRestartedAgentRefusesTheCertificateOfARenewalBegunBefore(test *testing.T) {
	hub := newTestHub(test)
	agentCA := newTestAgentCA(test)
	oldState, stateDirectory := renewableState(test, hub.pin)
	contentBefore := readStateContent(test, stateDirectory)
	certificateFor := func(publicKey ed25519.PublicKey) []byte { return agentCA.certify(test, publicKey) }
	beforeRestart := startServerIn(test, oldState, stateDirectory, neverLimited(), discardLogger(), handshakeTimeout)
	lostKey := beginRenewal(test, dialAgent(test, beforeRestart.address, hubTLSConfig(test, hub.presented(), nil)))

	reloadedState, loadError := LoadState(stateDirectory)
	if loadError != nil {
		test.Fatal(loadError)
	}
	afterRestart := startServerIn(test, reloadedState, stateDirectory, neverLimited(), discardLogger(), handshakeTimeout)
	var seenAgent atomic.Pointer[x509.Certificate]
	client := dialAgent(test, afterRestart.address, hubTLSConfig(test, hub.presented(), &seenAgent))
	if completeError := completeRenewal(client, certificateFor(lostKey)); status.Code(completeError) != codes.FailedPrecondition {
		test.Errorf("the certificate of a renewal begun before the restart: %v, want FailedPrecondition", completeError)
	}
	if !bytes.Equal(readStateContent(test, stateDirectory), contentBefore) {
		test.Error("the refused certificate changed the state file")
	}
	if !seenAgent.Load().Equal(oldState.Certificate) {
		test.Error("the restarted agent doesn't present its old certificate")
	}

	renewedCertificate := certificateFor(beginRenewal(test, client))
	if completeError := completeRenewal(client, renewedCertificate); completeError != nil {
		test.Fatalf("a renewal begun after the restart: %v", completeError)
	}
	if callError := heartbeat(dialAgent(test, afterRestart.address, hubTLSConfig(test, hub.presented(), &seenAgent))); callError != nil {
		test.Fatal(callError)
	}
	if !bytes.Equal(seenAgent.Load().Raw, renewedCertificate) {
		test.Error("the agent doesn't present the certificate of the renewal begun after the restart")
	}
}

// AC-18 (stored atomically): if the new key and certificate can't be
// stored, the call fails without naming the folder to the hub, and the
// agent keeps presenting its old certificate: it never presents one it
// would lose, with its key, at the next start.
func TestCompleteRenewalThatCannotStoreKeepsTheOldCertificate(test *testing.T) {
	hub := newTestHub(test)
	agentCA := newTestAgentCA(test)
	oldState := enrolledState(test, hub.pin)
	// A state folder under a file can't be created.
	blockingFile := filepath.Join(test.TempDir(), "file")
	if writeError := os.WriteFile(blockingFile, nil, 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	logs := &synchronizedBuffer{}
	running := startServerIn(test, oldState, filepath.Join(blockingFile, "state"), neverLimited(), slog.New(slog.NewJSONHandler(logs, nil)), handshakeTimeout)
	var seenAgent atomic.Pointer[x509.Certificate]
	client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))

	renewalKey := beginRenewal(test, client)
	encodedCertificate := agentCA.certify(test, renewalKey)
	completeError := completeRenewal(client, encodedCertificate)
	if status.Code(completeError) != codes.Internal || strings.Contains(completeError.Error(), blockingFile) {
		test.Errorf("error %v, want Internal without the folder's path", completeError)
	}
	if !strings.Contains(logs.String(), "storing the renewed certificate failed") {
		test.Errorf("the agent didn't log the failure: %s", logs.String())
	}
	if callError := heartbeat(dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))); callError != nil {
		test.Fatal(callError)
	}
	if !seenAgent.Load().Equal(oldState.Certificate) {
		test.Error("the agent presents a certificate it couldn't store")
	}
}

// AC-19 (settled in review: a delivery the hub gave up on): while a
// certificate is being stored, BeginRenewal is refused, so the renewal key
// isn't replaced under the completion, and a second CompleteRenewal is
// refused by the same guard. Neither changes anything: the renewal begun
// before completes afterwards.
func TestRenewalCallsAreRefusedWhileACertificateIsBeingStored(test *testing.T) {
	hub := newTestHub(test)
	agentCA := newTestAgentCA(test)
	oldState, stateDirectory := renewableState(test, hub.pin)
	contentBefore := readStateContent(test, stateDirectory)
	running := startServerIn(test, oldState, stateDirectory, neverLimited(), discardLogger(), handshakeTimeout)
	var seenAgent atomic.Pointer[x509.Certificate]
	client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))
	encodedCertificate := agentCA.certify(test, beginRenewal(test, client))

	// As it is while a completion stores its certificate.
	running.server.completing.Store(true)
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if _, beginError := client.BeginRenewal(timeoutContext, &agentprotocol.BeginRenewalRequest{}); status.Code(beginError) != codes.Aborted {
		test.Errorf("BeginRenewal while a certificate is being stored: %v, want Aborted", beginError)
	}
	if completeError := completeRenewal(client, encodedCertificate); status.Code(completeError) != codes.Aborted {
		test.Errorf("CompleteRenewal while a certificate is being stored: %v, want Aborted", completeError)
	}
	if !bytes.Equal(readStateContent(test, stateDirectory), contentBefore) {
		test.Error("a refused call changed the state file")
	}
	running.server.completing.Store(false)

	// The refused BeginRenewal didn't replace the renewal key.
	if completeError := completeRenewal(client, encodedCertificate); completeError != nil {
		test.Fatalf("the renewal begun before the refused calls: %v", completeError)
	}
	if callError := heartbeat(dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))); callError != nil {
		test.Fatal(callError)
	}
	if !bytes.Equal(seenAgent.Load().Raw, encodedCertificate) {
		test.Error("the agent doesn't present the certificate of the renewal begun before the refused calls")
	}
}

// AC-19 (settled in review: a delivery the hub gave up on): a
// CompleteRenewal whose call the hub has cancelled, by its timeout or by
// closing the connection, isn't stored: the agent keeps its old key and
// certificate, in memory and on disk.
func TestCompleteRenewalTheHubGaveUpOnIsNotStored(test *testing.T) {
	hub := newTestHub(test)
	agentCA := newTestAgentCA(test)
	oldState, stateDirectory := renewableState(test, hub.pin)
	contentBefore := readStateContent(test, stateDirectory)
	running := startServerIn(test, oldState, stateDirectory, neverLimited(), discardLogger(), handshakeTimeout)
	var seenAgent atomic.Pointer[x509.Certificate]
	client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))
	encodedCertificate := agentCA.certify(test, beginRenewal(test, client))

	// The handler is called as gRPC calls it for a call the hub gave up on:
	// with a cancelled context.
	cancelledContext, cancel := context.WithCancel(context.Background())
	cancel()
	_, completeError := running.server.CompleteRenewal(cancelledContext, &agentprotocol.CompleteRenewalRequest{Certificate: encodedCertificate})
	if status.Code(completeError) != codes.Canceled {
		test.Errorf("a cancelled CompleteRenewal: %v, want Canceled", completeError)
	}
	if !bytes.Equal(readStateContent(test, stateDirectory), contentBefore) {
		test.Error("a cancelled CompleteRenewal changed the state file")
	}
	if callError := heartbeat(dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))); callError != nil {
		test.Fatal(callError)
	}
	if !seenAgent.Load().Equal(oldState.Certificate) {
		test.Error("the agent presents a certificate the hub gave up on delivering")
	}
}
