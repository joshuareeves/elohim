package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"elohim/internal/shared/agentprotocol"
	"elohim/sdk"
)

// neverLimited returns a limiter that admits every attempt: its clock moves
// on a minute at each reading, so every earlier attempt has expired.
func neverLimited() *RateLimiter {
	clock := newTestClock()
	return NewRateLimiter(func() time.Time {
		clock.advance(rateLimitWindow)
		return clock.now()
	})
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

// trackedConnection records what the agent did with an accepted connection.
type trackedConnection struct {
	net.Conn
	reads  atomic.Int32
	writes atomic.Int32
	closed atomic.Bool
}

func (connection *trackedConnection) Read(buffer []byte) (int, error) {
	connection.reads.Add(1)
	return connection.Conn.Read(buffer)
}

func (connection *trackedConnection) Write(content []byte) (int, error) {
	connection.writes.Add(1)
	return connection.Conn.Write(content)
}

func (connection *trackedConnection) Close() error {
	connection.closed.Store(true)
	return connection.Conn.Close()
}

// trackingListener hands the agent connections that record what it does
// with them, in the order they were accepted.
type trackingListener struct {
	net.Listener
	mutex    sync.Mutex // guards accepted
	accepted []*trackedConnection
}

func (listener *trackingListener) Accept() (net.Conn, error) {
	connection, acceptError := listener.Listener.Accept()
	if acceptError != nil {
		return nil, acceptError
	}
	tracked := &trackedConnection{Conn: connection}
	listener.mutex.Lock()
	listener.accepted = append(listener.accepted, tracked)
	listener.mutex.Unlock()
	return tracked, nil
}

// last returns the connection accepted most recently, once count
// connections have been accepted.
func (listener *trackingListener) last(test *testing.T, count int) *trackedConnection {
	test.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		listener.mutex.Lock()
		acceptedCount := len(listener.accepted)
		var last *trackedConnection
		if acceptedCount > 0 {
			last = listener.accepted[acceptedCount-1]
		}
		listener.mutex.Unlock()
		if acceptedCount == count {
			return last
		}
		time.Sleep(time.Millisecond)
	}
	test.Fatalf("the agent didn't accept %d connections", count)
	return nil
}

// runningServer is an agent server serving on loopback for one test.
type runningServer struct {
	server   *Server
	listener *trackingListener
	address  string
}

// startServer serves state on a loopback port until the test ends, and
// fails the test if Serve returns an error. The server's state folder is a
// new, empty one.
func startServer(
	test *testing.T, state State, limiter *RateLimiter, logger *slog.Logger, handshakeDeadline time.Duration, additionalOptions ...grpc.ServerOption,
) runningServer {
	test.Helper()
	return startServerIn(test, state, test.TempDir(), limiter, logger, handshakeDeadline, additionalOptions...)
}

// startServerIn is startServer with the server's state folder chosen by the
// test.
func startServerIn(
	test *testing.T, state State, stateDirectory string, limiter *RateLimiter, logger *slog.Logger, handshakeDeadline time.Duration,
	additionalOptions ...grpc.ServerOption,
) runningServer {
	test.Helper()
	server, serverError := newServer(state, stateDirectory, testMachineDetails(), limiter, NewMetricBuffer(time.Now, logger), idleUpdater(),
		noModules(test), func() {}, time.Now, logger, handshakeDeadline, additionalOptions...)
	if serverError != nil {
		test.Fatal(serverError)
	}
	return serveUntilTestEnds(test, server)
}

// serveUntilTestEnds serves server on a loopback port until the test ends,
// and fails the test if Serve returns an error.
func serveUntilTestEnds(test *testing.T, server *Server) runningServer {
	test.Helper()
	loopbackListener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if listenError != nil {
		test.Fatal(listenError)
	}
	listener := &trackingListener{Listener: loopbackListener}
	serveContext, stopServing := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- server.Serve(serveContext, listener) }()
	test.Cleanup(func() {
		stopServing()
		if serveError := <-served; serveError != nil {
			test.Errorf("serving: %v", serveError)
		}
	})
	return runningServer{server: server, listener: listener, address: loopbackListener.Addr().String()}
}

// hubTLSConfig returns the hub's TLS policy presenting certificate (nothing
// when it's nil) and accepting any agent, recording the agent's leaf
// certificate in seenAgent when that isn't nil.
func hubTLSConfig(test *testing.T, certificate *tls.Certificate, seenAgent *atomic.Pointer[x509.Certificate]) *tls.Config {
	test.Helper()
	if certificate == nil {
		certificate = &tls.Certificate{}
	}
	config, configError := agentprotocol.HubTLSConfig(
		func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return certificate, nil },
		func(connection tls.ConnectionState) error {
			if seenAgent != nil {
				seenAgent.Store(connection.PeerCertificates[0])
			}
			return nil
		},
	)
	if configError != nil {
		test.Fatal(configError)
	}
	return config
}

// dialAgent returns a gRPC connection to the agent at address as a peer
// presenting certificate, with dialOptions. Nothing is sent until the first
// call.
func dialAgent(test *testing.T, address string, tlsConfig *tls.Config, dialOptions ...grpc.DialOption) agentprotocol.AgentClient {
	test.Helper()
	return agentprotocol.NewAgentClient(connectToAgent(test, address, tlsConfig, dialOptions...))
}

// connectToAgent is dialAgent for a test that calls more than the Agent
// service.
func connectToAgent(test *testing.T, address string, tlsConfig *tls.Config, dialOptions ...grpc.DialOption) *grpc.ClientConn {
	test.Helper()
	connection, dialError := grpc.NewClient(address,
		append([]grpc.DialOption{grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig))}, dialOptions...)...)
	if dialError != nil {
		test.Fatal(dialError)
	}
	test.Cleanup(func() {
		if closeError := connection.Close(); closeError != nil {
			test.Errorf("closing the connection to the agent: %v", closeError)
		}
	})
	return connection
}

// heartbeat calls Heartbeat and returns the call's error.
func heartbeat(client agentprotocol.AgentClient) error {
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	_, callError := client.Heartbeat(timeoutContext, &agentprotocol.HeartbeatRequest{})
	return callError
}

// beginEnrollment calls BeginEnrollment and returns the call's error.
func beginEnrollment(client agentprotocol.AgentClient) error {
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	_, callError := client.BeginEnrollment(timeoutContext, &agentprotocol.BeginEnrollmentRequest{})
	return callError
}

// servedCall makes a call that an agent in this state serves, and returns
// an error unless the agent's service answered it: a pending agent answers
// BeginEnrollment, and an enrolled one Heartbeat.
func servedCall(client agentprotocol.AgentClient, enrolled bool) error {
	if !enrolled {
		return beginEnrollment(client)
	}
	return heartbeat(client)
}

// AC-10: the agent completes a handshake only with a peer whose key matches
// the pin. The pinned hub's RPC reaches the service; a peer
// with a wrong key, with a certificate from the agent CA, with the hub's
// certificate merely appended to its own, or with no certificate is
// disconnected, and no handler runs for it. Pending and enrolled agents
// behave alike.
func TestAgentCompletesAHandshakeOnlyWithThePinnedHubKey(test *testing.T) {
	hub := newTestHub(test)
	agentCA := newTestAgentCA(test)
	wrongKey := newKey(test)
	otherAgentKey := newKey(test)
	otherAgentCertificate := signCertificate(test, "another agent", otherAgentKey, agentCA.certificate, agentCA.privateKey, false)
	unpinnedPeers := []struct {
		name      string
		presented *tls.Certificate
	}{
		{name: "wrong key", presented: &tls.Certificate{
			Certificate: [][]byte{signCertificate(test, "hub", wrongKey, nil, wrongKey, false).Raw}, PrivateKey: wrongKey,
		}},
		{name: "certificate from the agent CA", presented: &tls.Certificate{
			Certificate: [][]byte{otherAgentCertificate.Raw, agentCA.certificate.Raw}, PrivateKey: otherAgentKey,
		}},
		{name: "the agent CA itself", presented: &tls.Certificate{
			Certificate: [][]byte{agentCA.certificate.Raw}, PrivateKey: agentCA.privateKey,
		}},
		{name: "wrong key with the hub's certificate appended", presented: &tls.Certificate{
			Certificate: [][]byte{signCertificate(test, "hub", wrongKey, nil, wrongKey, false).Raw, hub.certificate.Raw}, PrivateKey: wrongKey,
		}},
		// The pin check passes for this one; it fails only the proof that
		// it holds the certificate's key.
		{name: "the hub's certificate with another key", presented: &tls.Certificate{
			Certificate: [][]byte{hub.certificate.Raw}, PrivateKey: wrongKey,
		}},
		{name: "no certificate", presented: nil},
	}
	states := map[string]State{"pending agent": pendingState(test, hub.pin), "enrolled agent": enrolledState(test, hub.pin)}

	for stateName, state := range states {
		test.Run(stateName, func(test *testing.T) {
			var handlerCalls atomic.Int32
			countHandlers := func(ctx context.Context, request any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
				handlerCalls.Add(1)
				return handler(ctx, request)
			}
			running := startServer(test, state, neverLimited(), discardLogger(), handshakeTimeout, grpc.ChainUnaryInterceptor(countHandlers))

			for _, peer := range unpinnedPeers {
				test.Run(peer.name, func(test *testing.T) {
					callError := heartbeat(dialAgent(test, running.address, hubTLSConfig(test, peer.presented, nil)))
					if status.Code(callError) != codes.Unavailable {
						test.Errorf("call error = %v, want the connection refused (Unavailable)", callError)
					}
					if calls := handlerCalls.Load(); calls != 0 {
						test.Errorf("%d handlers ran for a peer without the pinned key", calls)
					}
				})
			}

			// The same server does serve the pinned hub, so the refusals
			// above were about the key.
			if callError := servedCall(dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), nil)), state.Enrolled()); callError != nil {
				test.Errorf("the pinned hub's call: %v", callError)
			}
			if calls := handlerCalls.Load(); calls != 1 {
				test.Errorf("%d handlers ran in all, want 1: the pinned hub's", calls)
			}
		})
	}
}

// AC-10: the pin check is on the leaf certificate's key alone, and nothing
// else about the hub's certificate matters: an expired one with the pinned
// key is accepted.
func TestVerifyHubPin(test *testing.T) {
	hub := newTestHub(test)
	otherKey := newKey(test)
	other := signCertificate(test, "hub", otherKey, nil, otherKey, false)
	verify := verifyHubPin(hub.pin)

	if verifyError := verify(tls.ConnectionState{PeerCertificates: []*x509.Certificate{hub.certificate}}); verifyError != nil {
		test.Errorf("the pinned key was refused: %v", verifyError)
	}
	if verifyError := verify(tls.ConnectionState{PeerCertificates: []*x509.Certificate{other}}); !errors.Is(verifyError, errHubKeyNotPinned) {
		test.Errorf("another key: error = %v, want errHubKeyNotPinned", verifyError)
	}
	if verifyError := verify(tls.ConnectionState{PeerCertificates: []*x509.Certificate{other, hub.certificate}}); !errors.Is(verifyError, errHubKeyNotPinned) {
		test.Errorf("another key with the hub's certificate behind it: error = %v, want errHubKeyNotPinned", verifyError)
	}
	if verifyError := verify(tls.ConnectionState{}); !errors.Is(verifyError, errNoHubCertificate) {
		test.Errorf("no certificate: error = %v, want errNoHubCertificate", verifyError)
	}
}

// AC-9, AC-10 (settled: pending and enrolled): a pending agent presents a
// self-signed certificate for its stored key; an enrolled agent presents
// its stored certificate, even when that has expired.
func TestAgentPresentsItsCertificate(test *testing.T) {
	hub := newTestHub(test)

	pending := pendingState(test, hub.pin)
	var seenAgent atomic.Pointer[x509.Certificate]
	running := startServer(test, pending, neverLimited(), discardLogger(), handshakeTimeout)
	if callError := servedCall(dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent)), false); callError != nil {
		test.Fatal(callError)
	}
	presented := seenAgent.Load()
	if presentedKey, isEd25519 := presented.PublicKey.(ed25519.PublicKey); !isEd25519 || !presentedKey.Equal(pending.PrivateKey.Public()) {
		test.Error("the pending agent didn't present its stored key")
	}
	if signatureError := presented.CheckSignature(presented.SignatureAlgorithm, presented.RawTBSCertificate, presented.Signature); signatureError != nil {
		test.Errorf("the pending agent's certificate isn't self-signed: %v", signatureError)
	}

	enrolled := enrolledState(test, hub.pin)
	agentCA := newTestAgentCA(test)
	expiredTemplate := *enrolled.Certificate
	expiredTemplate.NotBefore = time.Now().Add(-48 * time.Hour)
	expiredTemplate.NotAfter = time.Now().Add(-24 * time.Hour)
	expiredEncoded, createError := x509.CreateCertificate(rand.Reader, &expiredTemplate, agentCA.certificate, enrolled.PrivateKey.Public(), agentCA.privateKey)
	if createError != nil {
		test.Fatal(createError)
	}
	expired, parseError := x509.ParseCertificate(expiredEncoded)
	if parseError != nil {
		test.Fatal(parseError)
	}
	enrolled.Certificate = expired
	running = startServer(test, enrolled, neverLimited(), discardLogger(), handshakeTimeout)
	if callError := servedCall(dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent)), true); callError != nil {
		test.Fatal(callError)
	}
	if !seenAgent.Load().Equal(expired) {
		test.Error("the enrolled agent didn't present its stored certificate")
	}
}

// AC-10 (settled: read per handshake): the certificate is read from memory
// at every handshake, so a replaced one is presented on the next connection
// without a restart.
func TestCertificateIsReadAtEveryHandshake(test *testing.T) {
	hub := newTestHub(test)
	pending := pendingState(test, hub.pin)
	running := startServer(test, pending, neverLimited(), discardLogger(), handshakeTimeout)
	var seenAgent atomic.Pointer[x509.Certificate]
	if callError := servedCall(dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent)), false); callError != nil {
		test.Fatal(callError)
	}
	first := seenAgent.Load()

	renewed := enrolledState(test, hub.pin)
	replacement, replacementError := presentedCertificate(renewed, time.Now())
	if replacementError != nil {
		test.Fatal(replacementError)
	}
	running.server.presented.Store(replacement)

	if callError := servedCall(dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), &seenAgent)), false); callError != nil {
		test.Fatal(callError)
	}
	if second := seenAgent.Load(); second.Equal(first) || !second.Equal(renewed.Certificate) {
		test.Error("the next handshake didn't present the replaced certificate")
	}
}

// handshakeFrom connects to address from the loopback address localIP and
// runs a TLS handshake as the hub, then closes the connection. It returns
// the handshake's error.
func handshakeFrom(test *testing.T, address, localIP string, hub testHub) error {
	test.Helper()
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(localIP)}}
	connection, dialError := dialer.DialContext(timeoutContext, "tcp", address)
	if dialError != nil {
		test.Fatal(dialError)
	}
	tlsConnection := tls.Client(connection, hubTLSConfig(test, hub.presented(), nil))
	handshakeError := tlsConnection.HandshakeContext(timeoutContext)
	// A refused connection may already be reset, so the close error says
	// nothing.
	_ = connection.Close()
	return handshakeError
}

// wantClosedBeforeHandshake checks that the agent closed the connection it
// accepted as number count without reading from it or writing to it.
func wantClosedBeforeHandshake(test *testing.T, listener *trackingListener, count int) {
	test.Helper()
	refused := listener.last(test, count)
	if !refused.closed.Load() || refused.reads.Load() != 0 || refused.writes.Load() != 0 {
		test.Errorf("connection %d: closed %v after %d reads and %d writes; want closed before the TLS handshake started",
			count, refused.closed.Load(), refused.reads.Load(), refused.writes.Load())
	}
}

// AC-11: the eleventh connection attempt within a minute from one source
// address is closed before the TLS handshake starts, while another source
// still connects; a minute later the first source connects again. The
// closed attempts are logged as one summary line.
func TestAgentClosesAttemptsOverThePerSourceLimit(test *testing.T) {
	hub := newTestHub(test)
	clock := newTestClock()
	logOutput := &synchronizedBuffer{}
	running := startServer(test, pendingState(test, hub.pin), NewRateLimiter(clock.now),
		slog.New(slog.NewJSONHandler(logOutput, nil)), handshakeTimeout)

	for attempt := 1; attempt <= 10; attempt++ {
		if handshakeError := handshakeFrom(test, running.address, "127.0.0.1", hub); handshakeError != nil {
			test.Fatalf("attempt %d: %v", attempt, handshakeError)
		}
	}
	for attempt := 11; attempt <= 13; attempt++ {
		if handshakeError := handshakeFrom(test, running.address, "127.0.0.1", hub); handshakeError == nil {
			test.Fatalf("attempt %d within a minute completed a handshake", attempt)
		}
		wantClosedBeforeHandshake(test, running.listener, attempt)
	}
	if handshakeError := handshakeFrom(test, running.address, "127.0.0.2", hub); handshakeError != nil {
		test.Errorf("another source was refused: %v", handshakeError)
	}

	clock.advance(time.Minute)
	if handshakeError := handshakeFrom(test, running.address, "127.0.0.1", hub); handshakeError != nil {
		test.Errorf("the source was still refused a minute later: %v", handshakeError)
	}

	summaries := strings.Count(logOutput.String(), "closed connection attempts over the rate limit")
	if summaries != 1 || !strings.Contains(logOutput.String(), `"closedAttempts":1`) {
		test.Errorf("%d summary lines for 3 closed attempts within a minute, want 1 (for the first): %s", summaries, logOutput.String())
	}
}

// AC-11: the sixty-first connection attempt within a minute overall is
// closed before the TLS handshake starts, though its source has made no
// attempt before; a minute later it connects.
func TestAgentClosesAttemptsOverTheOverallLimit(test *testing.T) {
	hub := newTestHub(test)
	clock := newTestClock()
	running := startServer(test, pendingState(test, hub.pin), NewRateLimiter(clock.now), discardLogger(), handshakeTimeout)

	// All of 127.0.0.0/8 is the loopback interface, so each of these is a
	// different source address.
	for sourceNumber := 1; sourceNumber <= 6; sourceNumber++ {
		for attempt := 1; attempt <= 10; attempt++ {
			localIP := fmt.Sprintf("127.0.0.%d", sourceNumber)
			if handshakeError := handshakeFrom(test, running.address, localIP, hub); handshakeError != nil {
				test.Fatalf("attempt %d from %s: %v", attempt, localIP, handshakeError)
			}
		}
	}
	if handshakeError := handshakeFrom(test, running.address, "127.0.0.7", hub); handshakeError == nil {
		test.Fatal("the sixty-first attempt within a minute completed a handshake")
	}
	wantClosedBeforeHandshake(test, running.listener, 61)

	clock.advance(time.Minute)
	if handshakeError := handshakeFrom(test, running.address, "127.0.0.7", hub); handshakeError != nil {
		test.Errorf("the source was still refused a minute later: %v", handshakeError)
	}
}

// AC-11 (settled: handshake deadline): a connection that doesn't complete
// its handshake within the deadline is closed by the agent.
func TestAgentClosesAConnectionThatDoesNotCompleteItsHandshake(test *testing.T) {
	const handshakeDeadline = 300 * time.Millisecond
	hub := newTestHub(test)
	running := startServer(test, pendingState(test, hub.pin), neverLimited(), discardLogger(), handshakeDeadline)

	connection, dialError := (&net.Dialer{}).DialContext(context.Background(), "tcp", running.address)
	if dialError != nil {
		test.Fatal(dialError)
	}
	defer func() {
		// The agent has closed its side; the close error says nothing.
		_ = connection.Close()
	}()
	connected := time.Now()
	if deadlineError := connection.SetReadDeadline(connected.Add(testTimeout)); deadlineError != nil {
		test.Fatal(deadlineError)
	}
	// The silent peer never sends a ClientHello, so the agent sends nothing
	// and the read ends only when the agent closes the connection.
	_, readError := connection.Read(make([]byte, 1))
	if readError == nil || errors.Is(readError, os.ErrDeadlineExceeded) {
		test.Fatalf("read error = %v, want the agent to close the connection", readError)
	}
	if waited := time.Since(connected); waited < handshakeDeadline/2 {
		test.Errorf("the agent closed the connection after %v, before the %v deadline", waited, handshakeDeadline)
	}
}

// The agent's handshake deadline is the spec's 10 seconds.
func TestHandshakeTimeoutIsTenSeconds(test *testing.T) {
	if handshakeTimeout != 10*time.Second {
		test.Errorf("handshakeTimeout = %v, want 10s", handshakeTimeout)
	}
}

// startRun runs the run command's Run on a loopback port until the test
// ends, and returns the address it logged that it listens on. Its host root
// is empty, so that no metrics are read from the machine the tests run on
// (Windows has no host root: there they are).
func startRun(test *testing.T, stateDirectory string) string {
	test.Helper()
	return startRunUnder(test, stateDirectory, test.TempDir())
}

// startRunUnder is startRun with the host root chosen by the caller.
func startRunUnder(test *testing.T, stateDirectory, hostRoot string) string {
	test.Helper()
	return startRunWith(test, RunConfig{StateDirectory: stateDirectory, ListenAddress: "127.0.0.1:0", HostRoot: hostRoot}, &synchronizedBuffer{})
}

// startRunWith is startRun with the whole configuration chosen by the
// caller, who also gets the log, in logOutput.
func startRunWith(test *testing.T, config RunConfig, logOutput *synchronizedBuffer) string {
	test.Helper()
	return startRunWithModules(test, config, logOutput, nil)
}

// startRunWithModules is startRunWith with the agent's built-in modules, by
// ID, chosen by the caller too.
func startRunWithModules(test *testing.T, config RunConfig, logOutput *synchronizedBuffer, registry map[string]sdk.Constructor) string {
	test.Helper()
	runContext, stopRunning := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() {
		finished <- Run(runContext, config, registry, slog.New(slog.NewJSONHandler(logOutput, nil)), func() {})
	}()
	test.Cleanup(func() {
		stopRunning()
		// AC-9 (settled: run stops when told to): cancelling ends Run
		// without an error.
		if runError := <-finished; runError != nil {
			test.Errorf("Run: %v", runError)
		}
	})

	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		scanner := bufio.NewScanner(strings.NewReader(logOutput.String()))
		for scanner.Scan() {
			var entry struct {
				Message string `json:"msg"`
				Address string `json:"address"`
			}
			if !bytes.HasSuffix(scanner.Bytes(), []byte("}")) {
				continue // a line still being written
			}
			if decodeError := json.Unmarshal(scanner.Bytes(), &entry); decodeError != nil {
				test.Fatalf("log line %q isn't JSON: %v", scanner.Text(), decodeError)
			}
			if entry.Message == "agent listening for the hub" {
				return entry.Address
			}
		}
		time.Sleep(time.Millisecond)
	}
	test.Fatalf("Run didn't log that it listens: %s", logOutput.String())
	return ""
}

// AC-9: run listens and serves the pinned hub when the state folder holds a
// pending enrollment, as enroll stores it, or a certificate.
func TestRunServesThePinnedHubWhenPendingOrEnrolled(test *testing.T) {
	hub := newTestHub(test)
	token, _ := newToken(test)

	pendingDirectory := test.TempDir()
	if enrollError := Enroll(EnrollConfig{StateDirectory: pendingDirectory, HubPin: hub.pin, Token: token}, discardLogger()); enrollError != nil {
		test.Fatal(enrollError)
	}
	enrolledDirectory := test.TempDir()
	if saveError := SaveState(enrolledDirectory, enrolledState(test, hub.pin)); saveError != nil {
		test.Fatal(saveError)
	}

	for name, stateDirectory := range map[string]string{"pending": pendingDirectory, "enrolled": enrolledDirectory} {
		test.Run(name, func(test *testing.T) {
			address := startRun(test, stateDirectory)
			if callError := servedCall(dialAgent(test, address, hubTLSConfig(test, hub.presented(), nil)), name == "enrolled"); callError != nil {
				test.Errorf("the pinned hub's call: %v", callError)
			}
			otherHub := newTestHub(test)
			callError := heartbeat(dialAgent(test, address, hubTLSConfig(test, otherHub.presented(), nil)))
			if status.Code(callError) != codes.Unavailable {
				test.Errorf("another hub's call error = %v, want the connection refused (Unavailable)", callError)
			}
		})
	}
}

// m1/metrics-collection AC-4, AC-6: run collects metrics under the host root
// it was given, from the start and also before enrollment, and has stopped
// doing so when it returns. This host root has a folder in a file's place,
// which the collector logs.
func TestRunCollectsMetricsUnderTheHostRoot(test *testing.T) {
	if runtime.GOOS == "windows" {
		test.Skip("Windows has no host root: its metrics come from system calls")
	}
	stateDirectory := test.TempDir()
	if saveError := SaveState(stateDirectory, pendingState(test, validPin)); saveError != nil {
		test.Fatal(saveError)
	}
	hostRoot := test.TempDir()
	if createError := os.MkdirAll(filepath.Join(hostRoot, "proc/uptime"), 0o700); createError != nil {
		test.Fatal(createError)
	}
	logOutput := &synchronizedBuffer{}
	runContext, stopRunning := context.WithTimeout(context.Background(), testTimeout)
	defer stopRunning()
	config := RunConfig{StateDirectory: stateDirectory, ListenAddress: "127.0.0.1:0", HostRoot: hostRoot}
	finished := make(chan error, 1)
	go func() {
		finished <- Run(runContext, config, nil, slog.New(slog.NewJSONHandler(logOutput, nil)), func() {})
	}()
	isCollecting := func() bool {
		return strings.Contains(logOutput.String(), `"source":"proc/uptime","error":"is a directory"`)
	}
	for !isCollecting() && runContext.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	stopRunning()
	if runError := <-finished; runError != nil {
		test.Errorf("Run: %v", runError)
	}
	if !isCollecting() {
		test.Errorf("no metrics were collected under the host root: %s", logOutput.String())
	}
}

// AC-9 (settled: run stops when told to): a stop that arrives before Serve
// has begun is a clean stop, not an error.
func TestServeReturnsNilWhenAlreadyCancelled(test *testing.T) {
	server, serverError := NewServer(pendingState(test, validPin), test.TempDir(), testMachineDetails(), neverLimited(),
		NewMetricBuffer(time.Now, discardLogger()), idleUpdater(), noModules(test), func() {}, time.Now, discardLogger())
	if serverError != nil {
		test.Fatal(serverError)
	}
	listener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if listenError != nil {
		test.Fatal(listenError)
	}
	cancelledContext, cancel := context.WithCancel(context.Background())
	cancel()

	if serveError := server.Serve(cancelledContext, listener); serveError != nil {
		test.Errorf("Serve with a cancelled context: %v, want nil", serveError)
	}
	if _, acceptError := listener.Accept(); !errors.Is(acceptError, net.ErrClosed) {
		test.Errorf("the listener is still open (accept error: %v)", acceptError)
	}
}

// AC-9: run exits with an error if the state folder holds neither a
// certificate nor a pending enrollment: no state at all, or a key alone.
func TestRunFailsWithoutACertificateOrPendingEnrollment(test *testing.T) {
	emptyDirectory := test.TempDir()
	runError := Run(context.Background(), RunConfig{StateDirectory: emptyDirectory, ListenAddress: "127.0.0.1:0"}, nil, discardLogger(), func() {})
	if !errors.Is(runError, ErrNoState) {
		test.Errorf("empty state folder: error = %v, want ErrNoState", runError)
	}

	keyOnlyDirectory := test.TempDir()
	if saveError := SaveState(keyOnlyDirectory, pendingState(test, validPin)); saveError != nil {
		test.Fatal(saveError)
	}
	stored := readStoredState(test, keyOnlyDirectory)
	delete(stored, "token")
	writeStoredState(test, keyOnlyDirectory, stored)
	runError = Run(context.Background(), RunConfig{StateDirectory: keyOnlyDirectory, ListenAddress: "127.0.0.1:0"}, nil, discardLogger(), func() {})
	if !errors.Is(runError, ErrInvalidState) || !strings.Contains(runError.Error(), "neither an enrollment token nor a certificate") {
		test.Errorf("key alone: error = %v, want ErrInvalidState naming the problem", runError)
	}
}

// AC-3 (settled in review of task a): the real run server is created with
// the protocol's size limits. It refuses a request over the limit with
// ResourceExhausted, even from a hub that set no limit of its own, while a
// request within the limit reaches the handler, which refuses its content.
func TestRunRefusesAnOversizedMessage(test *testing.T) {
	hub := newTestHub(test)
	stateDirectory := test.TempDir()
	if saveError := SaveState(stateDirectory, pendingState(test, hub.pin)); saveError != nil {
		test.Fatal(saveError)
	}
	address := startRun(test, stateDirectory)
	unlimitedHub := dialAgent(test, address, hubTLSConfig(test, hub.presented(), nil))
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	_, callError := unlimitedHub.CompleteEnrollment(timeoutContext,
		&agentprotocol.CompleteEnrollmentRequest{Certificate: make([]byte, agentprotocol.MaximumHubMessageBytes+1)})
	if status.Code(callError) != codes.ResourceExhausted {
		test.Errorf("oversized request: call error = %v, want ResourceExhausted", callError)
	}

	_, callError = unlimitedHub.CompleteEnrollment(timeoutContext,
		&agentprotocol.CompleteEnrollmentRequest{Certificate: make([]byte, agentprotocol.MaximumHubMessageBytes-16)})
	if status.Code(callError) != codes.InvalidArgument {
		test.Errorf("request within the limit: call error = %v, want InvalidArgument from the agent's handler", callError)
	}
}
