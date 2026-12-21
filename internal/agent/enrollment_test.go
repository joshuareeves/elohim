package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/agent-enrollment; AC numbers refer to it.

// versionMethod is the version handshake's one RPC, by full method name.
const versionMethod = agenthandshake.VersionHandshake_GetProtocolVersion_FullMethodName

// callEvery calls each RPC of the version handshake and of the Agent service
// once and returns the calls' errors by full method name.
func callEvery(connection *grpc.ClientConn) map[string]error {
	client := agentprotocol.NewAgentClient(connection)
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	callErrors := map[string]error{}
	_, callErrors[versionMethod] = agenthandshake.NewVersionHandshakeClient(connection).
		GetProtocolVersion(timeoutContext, &agenthandshake.GetProtocolVersionRequest{})
	_, callErrors[agentprotocol.Agent_BeginEnrollment_FullMethodName] = client.BeginEnrollment(timeoutContext, &agentprotocol.BeginEnrollmentRequest{})
	_, callErrors[agentprotocol.Agent_CompleteEnrollment_FullMethodName] = client.CompleteEnrollment(timeoutContext, &agentprotocol.CompleteEnrollmentRequest{})
	_, callErrors[agentprotocol.Agent_BeginRenewal_FullMethodName] = client.BeginRenewal(timeoutContext, &agentprotocol.BeginRenewalRequest{})
	_, callErrors[agentprotocol.Agent_CompleteRenewal_FullMethodName] = client.CompleteRenewal(timeoutContext, &agentprotocol.CompleteRenewalRequest{})
	_, callErrors[agentprotocol.Agent_GetConnectionReport_FullMethodName] = client.GetConnectionReport(timeoutContext, &agentprotocol.GetConnectionReportRequest{})
	_, callErrors[agentprotocol.Agent_Heartbeat_FullMethodName] = client.Heartbeat(timeoutContext, &agentprotocol.HeartbeatRequest{})
	_, callErrors[agentprotocol.Agent_StartUpdate_FullMethodName] = client.StartUpdate(timeoutContext, &agentprotocol.StartUpdateRequest{})
	stream, streamError := client.StreamMetrics(timeoutContext)
	if streamError == nil {
		// Ended by the hub at once, or an agent that serves it would keep it
		// open. What the agent answered arrives with the first receive.
		streamError = stream.CloseSend()
	}
	if streamError == nil {
		_, streamError = stream.Recv()
	}
	callErrors[agentprotocol.Agent_StreamMetrics_FullMethodName] = streamError
	descriptions, descriptionsError := client.DescribeModules(timeoutContext, &agentprotocol.DescribeModulesRequest{})
	if descriptionsError == nil {
		_, descriptionsError = descriptions.Recv()
	}
	callErrors[agentprotocol.Agent_DescribeModules_FullMethodName] = descriptionsError
	_, callErrors[agentprotocol.Agent_SetModules_FullMethodName] = client.SetModules(timeoutContext, &agentprotocol.SetModulesRequest{})
	_, callErrors[agentprotocol.Agent_ExecuteCapability_FullMethodName] = client.ExecuteCapability(timeoutContext, &agentprotocol.ExecuteCapabilityRequest{})
	// An agent that serves it keeps it open, with nothing to send: the
	// stream's deadline ends it, and only a refusal comes sooner.
	eventsContext, endEvents := context.WithTimeout(timeoutContext, 500*time.Millisecond)
	defer endEvents()
	events, eventsError := client.StreamModuleEvents(eventsContext, &agentprotocol.StreamModuleEventsRequest{})
	if eventsError == nil {
		_, eventsError = events.Recv()
	}
	callErrors[agentprotocol.Agent_StreamModuleEvents_FullMethodName] = eventsError
	return callErrors
}

// handlerCounter counts, by full method name, the calls whose handler ran.
type handlerCounter struct {
	mutex  sync.Mutex // guards counts
	counts map[string]int
}

func (counter *handlerCounter) intercept(ctx context.Context, request any, call *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	counter.mutex.Lock()
	counter.counts[call.FullMethod]++
	counter.mutex.Unlock()
	return handler(ctx, request)
}

func (counter *handlerCounter) interceptStream(service any, stream grpc.ServerStream, call *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	counter.mutex.Lock()
	counter.counts[call.FullMethod]++
	counter.mutex.Unlock()
	return handler(service, stream)
}

func (counter *handlerCounter) count(method string) int {
	counter.mutex.Lock()
	defer counter.mutex.Unlock()
	return counter.counts[method]
}

// AC-12, AC-14 (settled: RPC allowlists), AC-1 of m1/metrics-collection
// for StreamMetrics, ACs 1 and 4 of m1/agent-update for the version
// handshake and StartUpdate, and m1/module-sdk (settled before tasks e and
// f) for the module RPCs:
// every agent serves the version handshake; beside it a pending agent serves
// only the enrollment pair, and an enrolled agent everything but that pair. A call
// the agent's state doesn't serve is refused before its handler runs.
func TestAgentServesOnlyTheCallsOfItsState(test *testing.T) {
	hub := newTestHub(test)
	enrollmentPair := map[string]struct{}{
		agentprotocol.Agent_BeginEnrollment_FullMethodName: {}, agentprotocol.Agent_CompleteEnrollment_FullMethodName: {},
	}
	states := map[string]State{"pending": pendingState(test, hub.pin), "enrolled": enrolledState(test, hub.pin)}
	for name, state := range states {
		test.Run(name, func(test *testing.T) {
			handled := &handlerCounter{counts: map[string]int{}}
			running := startServer(test, state, neverLimited(), discardLogger(), handshakeTimeout,
				grpc.ChainUnaryInterceptor(handled.intercept), grpc.ChainStreamInterceptor(handled.interceptStream))
			callErrors := callEvery(connectToAgent(test, running.address, hubTLSConfig(test, hub.presented(), nil)))
			methodCount := len(agenthandshake.VersionHandshake_ServiceDesc.Methods) +
				len(agentprotocol.Agent_ServiceDesc.Methods) + len(agentprotocol.Agent_ServiceDesc.Streams)
			if len(callErrors) != methodCount {
				test.Fatalf("%d RPCs called, but the services have %d: add the new one to this test", len(callErrors), methodCount)
			}
			for method, callError := range callErrors {
				_, inPair := enrollmentPair[method]
				served := inPair != state.Enrolled() || method == versionMethod
				denied := status.Code(callError) == codes.PermissionDenied
				if served && (denied || handled.count(method) != 1) {
					test.Errorf("%s: error %v after %d handler runs, want it served", method, callError, handled.count(method))
				}
				if !served && (!denied || handled.count(method) != 0) {
					test.Errorf("%s: error %v after %d handler runs, want it refused before its handler", method, callError, handled.count(method))
				}
			}
		})
	}
}

// AC-12, AC-14 (settled: RPC allowlists): the allowlist matches a full
// method name exactly. A name that only resembles a served one is refused
// in either state.
func TestCheckMethodAllowedMatchesExactly(test *testing.T) {
	served := agentprotocol.Agent_BeginEnrollment_FullMethodName
	lookalikes := []string{
		strings.TrimPrefix(served, "/"), served + "/", served + "Extra", "/" + served, strings.ToLower(served), served[:len(served)-1],
		strings.Replace(served, "Agent/", "Agent//", 1), "/other.Service" + served, "",
	}
	for name, state := range map[string]State{"pending": pendingState(test, validPin), "enrolled": enrolledState(test, validPin)} {
		server, serverError := NewServer(state, test.TempDir(), testMachineDetails(), neverLimited(),
			NewMetricBuffer(time.Now, discardLogger()), idleUpdater(), noModules(test), func() {}, time.Now, discardLogger())
		if serverError != nil {
			test.Fatal(serverError)
		}
		for _, lookalike := range lookalikes {
			if allowError := server.checkMethodAllowed(lookalike); status.Code(allowError) != codes.PermissionDenied {
				test.Errorf("%s agent, %q: %v, want PermissionDenied", name, lookalike, allowError)
			}
		}
		// A streaming call is held to the same list.
		streamError := server.allowStream(nil, nil, &grpc.StreamServerInfo{FullMethod: served + "Extra"}, func(any, grpc.ServerStream) error {
			test.Errorf("%s agent: a stream handler ran for a method that isn't listed", name)
			return nil
		})
		if status.Code(streamError) != codes.PermissionDenied {
			test.Errorf("%s agent, a stream: %v, want PermissionDenied", name, streamError)
		}
	}
}

// AC-12: a pending agent answers BeginEnrollment with its token and a
// certificate signing request, signed by and for the key of the certificate
// it presented in that connection.
func TestBeginEnrollmentReturnsTheTokenAndARequestForThePresentedKey(test *testing.T) {
	hub := newTestHub(test)
	pending := pendingState(test, hub.pin)
	logs := &synchronizedBuffer{}
	running := startServer(test, pending, neverLimited(), slog.New(slog.NewJSONHandler(logs, nil)), handshakeTimeout)
	var seenAgent atomic.Pointer[x509.Certificate]
	client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	response, beginError := client.BeginEnrollment(timeoutContext, &agentprotocol.BeginEnrollmentRequest{})
	if beginError != nil {
		test.Fatal(beginError)
	}
	if !bytes.Equal(response.GetToken(), pending.Token) {
		test.Error("the response doesn't hold the agent's token")
	}
	signingRequest, parseError := x509.ParseCertificateRequest(response.GetCertificateSigningRequest())
	if parseError != nil {
		test.Fatal(parseError)
	}
	if signatureError := signingRequest.CheckSignature(); signatureError != nil {
		test.Errorf("the signing request's signature: %v", signatureError)
	}
	if !bytes.Equal(signingRequest.RawSubjectPublicKeyInfo, seenAgent.Load().RawSubjectPublicKeyInfo) {
		test.Error("the signing request isn't for the key the agent presented")
	}
	wantNoSecret(test, "the agent's log", logs.String(), pending.Token)
}

// AC-12 (settled: the agent's handlers): CompleteEnrollment stores the
// delivered certificate with the key and the used token's hash, and drops
// the token, in one write of the owner-only state file. The agent presents
// the certificate from the next handshake and is an enrolled agent at once:
// it serves no enrollment call again.
func TestCompleteEnrollmentStoresTheCertificateAndPresentsIt(test *testing.T) {
	hub := newTestHub(test)
	agentCA := newTestAgentCA(test)
	stateDirectory := test.TempDir()
	token, _ := newToken(test)
	if enrollError := Enroll(EnrollConfig{StateDirectory: stateDirectory, HubPin: hub.pin, Token: token}, discardLogger()); enrollError != nil {
		test.Fatal(enrollError)
	}
	pending, loadError := LoadState(stateDirectory)
	if loadError != nil {
		test.Fatal(loadError)
	}
	logs := &synchronizedBuffer{}
	running := startServerIn(test, pending, stateDirectory, neverLimited(), slog.New(slog.NewJSONHandler(logs, nil)), handshakeTimeout)
	certificate := signCertificate(test, "machine", pending.PrivateKey, agentCA.certificate, agentCA.privateKey, false)
	var seenAgent atomic.Pointer[x509.Certificate]
	client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	if _, completeError := client.CompleteEnrollment(timeoutContext, &agentprotocol.CompleteEnrollmentRequest{Certificate: certificate.Raw}); completeError != nil {
		test.Fatal(completeError)
	}
	if seenAgent.Load().Equal(certificate) {
		test.Error("the connection the certificate arrived on already presented it")
	}

	stored, storedError := LoadState(stateDirectory)
	if storedError != nil {
		test.Fatal(storedError)
	}
	wantHash := sha256.Sum256(token)
	if !stored.Enrolled() || !stored.Certificate.Equal(certificate) || len(stored.Token) != 0 ||
		!stored.PrivateKey.Equal(pending.PrivateKey) || stored.HubPin != hub.pin || !bytes.Equal(stored.UsedTokenHash, wantHash[:]) {
		test.Errorf("stored state %v: want the certificate, the same key and pin, the used token's hash and no token", stored)
	}
	wantMode(test, filepath.Join(stateDirectory, stateFileName), 0o600)
	fileContent, readError := os.ReadFile(filepath.Clean(filepath.Join(stateDirectory, stateFileName)))
	if readError != nil {
		test.Fatal(readError)
	}
	wantNoSecret(test, "the state file", string(fileContent), token)
	wantNoSecret(test, "the agent's log", logs.String(), token)
	if entries, listError := os.ReadDir(stateDirectory); listError != nil || len(entries) != 1 {
		test.Errorf("the state folder holds %d entries (%v), want only the state file", len(entries), listError)
	}

	// The next connection sees the certificate, and an enrolled agent.
	nextClient := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))
	if callError := servedCall(nextClient, true); callError != nil {
		test.Error(callError)
	}
	if !seenAgent.Load().Equal(certificate) {
		test.Error("the next handshake didn't present the delivered certificate")
	}
	// The connection it enrolled on is no longer served the enrollment
	// calls either.
	for name, callEnrollment := range map[string]func() error{
		"BeginEnrollment": func() error { return beginEnrollment(client) },
		"CompleteEnrollment": func() error {
			_, completeError := client.CompleteEnrollment(timeoutContext, &agentprotocol.CompleteEnrollmentRequest{Certificate: certificate.Raw})
			return completeError
		},
	} {
		if callError := callEnrollment(); status.Code(callError) != codes.PermissionDenied {
			test.Errorf("%s on an enrolled agent: %v, want PermissionDenied", name, callError)
		}
	}
}

// AC-12 (settled: the agent's handlers): the agent takes a certificate only
// if it parses and is for its pending key. Anything else is refused, and
// the agent stays pending with its state file untouched.
func TestCompleteEnrollmentRefusesACertificateItCannotUse(test *testing.T) {
	hub := newTestHub(test)
	agentCA := newTestAgentCA(test)
	stateDirectory := test.TempDir()
	pending := pendingState(test, hub.pin)
	if saveError := SaveState(stateDirectory, pending); saveError != nil {
		test.Fatal(saveError)
	}
	contentBefore, readError := os.ReadFile(filepath.Clean(filepath.Join(stateDirectory, stateFileName)))
	if readError != nil {
		test.Fatal(readError)
	}
	running := startServerIn(test, pending, stateDirectory, neverLimited(), discardLogger(), handshakeTimeout)
	var seenAgent atomic.Pointer[x509.Certificate]
	client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	otherKey := newKey(test)
	unusable := map[string][]byte{
		"nothing":                       nil,
		"not a certificate":             []byte("not a certificate"),
		"a certificate for another key": signCertificate(test, "machine", otherKey, agentCA.certificate, agentCA.privateKey, false).Raw,
	}
	for name, delivered := range unusable {
		_, completeError := client.CompleteEnrollment(timeoutContext, &agentprotocol.CompleteEnrollmentRequest{Certificate: delivered})
		if status.Code(completeError) != codes.InvalidArgument {
			test.Errorf("%s: error %v, want InvalidArgument", name, completeError)
		}
	}
	contentAfter, readError := os.ReadFile(filepath.Clean(filepath.Join(stateDirectory, stateFileName)))
	if readError != nil || !bytes.Equal(contentAfter, contentBefore) {
		test.Errorf("the state file changed (read error %v)", readError)
	}
	if callError := servedCall(dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent)), false); callError != nil {
		test.Errorf("the agent no longer answers as pending: %v", callError)
	}
	if presentedKey, isEd25519 := seenAgent.Load().PublicKey.(ed25519.PublicKey); !isEd25519 || !presentedKey.Equal(pending.PrivateKey.Public()) ||
		len(seenAgent.Load().URIs) != 0 {
		test.Error("the agent no longer presents its pending certificate")
	}
}

// AC-12 (settled: the agent's handlers): if the certificate can't be
// stored, the call fails without naming the folder to the hub, and the
// agent stays pending: it doesn't present a certificate it would lose at
// the next start.
func TestCompleteEnrollmentThatCannotStoreLeavesTheAgentPending(test *testing.T) {
	hub := newTestHub(test)
	agentCA := newTestAgentCA(test)
	pending := pendingState(test, hub.pin)
	// A state folder under a file can't be created.
	blockingFile := filepath.Join(test.TempDir(), "file")
	if writeError := os.WriteFile(blockingFile, nil, 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	stateDirectory := filepath.Join(blockingFile, "state")
	logs := &synchronizedBuffer{}
	running := startServerIn(test, pending, stateDirectory, neverLimited(), slog.New(slog.NewJSONHandler(logs, nil)), handshakeTimeout)
	certificate := signCertificate(test, "machine", pending.PrivateKey, agentCA.certificate, agentCA.privateKey, false)
	var seenAgent atomic.Pointer[x509.Certificate]
	client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent))
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	_, completeError := client.CompleteEnrollment(timeoutContext, &agentprotocol.CompleteEnrollmentRequest{Certificate: certificate.Raw})
	if status.Code(completeError) != codes.Internal || strings.Contains(completeError.Error(), blockingFile) {
		test.Errorf("error %v, want Internal without the folder's path", completeError)
	}
	if !strings.Contains(logs.String(), "storing the delivered certificate failed") {
		test.Errorf("the agent didn't log the failure: %s", logs.String())
	}
	if callError := servedCall(dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent)), false); callError != nil {
		test.Errorf("the agent no longer answers as pending: %v", callError)
	}
	if seenAgent.Load().Equal(certificate) {
		test.Error("the agent presents a certificate it couldn't store")
	}
	wantNoSecret(test, "the agent's log", logs.String(), pending.Token)
}
