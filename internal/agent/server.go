package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"elohim/internal/agent/collector"
	"elohim/internal/agent/modules"
	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/release"
	"elohim/internal/shared/version"
	"elohim/sdk"
)

// handshakeTimeout is how long an admitted connection has to complete its
// TLS handshake (and HTTP/2 preface) before the agent closes it, so idle
// connections can't pile up.
const handshakeTimeout = 10 * time.Second

// shutdownGrace is how long Serve lets RPCs in flight finish once it's told
// to stop, before it closes their connections.
const shutdownGrace = 5 * time.Second

// maximumConcurrentCalls is how many calls the hub may have open on one
// connection; connections aren't capped. The hub waits to make more, and it
// makes a handful. The limit is for a hub that opens metric streams without
// reading them: what was sent on a stream that has ended stays in memory, up
// to about 1 MiB, until the hub reads it or drops the connection.
const maximumConcurrentCalls = 16

// pendingCertificateLifetime is how long the self-signed certificate a
// pending agent presents is valid, from the agent's start. X.509 requires a
// validity period, but nothing checks this one: the hub compares
// only the certificate's key with the certificate signing request's. It
// matches an agent certificate's lifetime.
const pendingCertificateLifetime = 30 * 24 * time.Hour

var (
	errNoHubCertificate = errors.New("the peer presented no certificate")
	errHubKeyNotPinned  = errors.New("the peer's key isn't the pinned hub key")
)

// Server is the agent's listener for the hub: a gRPC server for the version
// handshake and the Agent service that completes a TLS handshake only with a
// peer holding the pinned hub key. Make one with NewServer and call Serve
// once.
type Server struct {
	// Embedded because the generated services require it. Every RPC of the
	// version handshake and of this protocol version has a handler.
	agenthandshake.UnimplementedVersionHandshakeServer
	agentprotocol.UnimplementedAgentServer

	grpcServer *grpc.Server
	limiter    *RateLimiter
	// metricBuffer is what StreamMetrics sends from.
	metricBuffer *MetricBuffer
	// updater is what StartUpdate hands updates to.
	updater *Updater
	// moduleHost runs the agent's modules, which the module RPCs reach.
	moduleHost *modules.Host
	// endModuleCalls ends the context moduleHost was made with, and so the
	// calls in progress in it.
	endModuleCalls context.CancelFunc
	logger         *slog.Logger
	// now is the agent's clock.
	now func() time.Time
	// stateDirectory is where a delivered certificate is stored.
	stateDirectory string
	// report is what GetConnectionReport answers, composed once at start
	// and never changed. The version handshake answers with its version.
	report *agentprotocol.ConnectionReport
	// state is the agent's state now: what LoadState returned, until an
	// enrollment or a renewal completes and replaces it. It is never nil.
	state atomic.Pointer[State]
	// completing is true while a CompleteEnrollment or a CompleteRenewal is
	// storing its certificate, so two can't store at once and leave the
	// state file and the state in memory apart, and while a BeginRenewal
	// replaces the renewal key, so the key a completion is storing isn't
	// replaced under it.
	completing atomic.Bool
	// renewalKey is the key of the last BeginRenewal whose certificate
	// hasn't arrived; nil when there is none. It is never stored: a restart
	// loses it, and the hub's next renewal generates another.
	renewalKey atomic.Pointer[ed25519.PrivateKey]
	// presented is the certificate the agent presents, read at every
	// handshake, so a renewal takes effect on the next connection without a
	// restart.
	presented atomic.Pointer[tls.Certificate]
	// stopSignal is closed when Serve begins to stop, which ends open metric
	// streams.
	stopSignal chan struct{}
	// streamWorkers are the goroutines of the metric streams, which outlive
	// their handlers by a moment. Serve waits for them.
	streamWorkers sync.WaitGroup
	// eventStreamMutex guards eventStreamReplaced, the signal that ends the
	// open module event stream when a newer one replaces it; nil when none
	// is open.
	eventStreamMutex    sync.Mutex
	eventStreamReplaced chan struct{}
}

// NewServer returns the agent's server for state, as loaded at start by
// LoadState from stateDirectory. A pending agent presents a self-signed
// certificate for its key, built here; an enrolled one its certificate,
// whatever its validity period: an expired certificate is still presented,
// because the hub accepts it to renew.
//
// A pending agent serves only the version handshake and the enrollment RPCs.
// When the hub delivers its certificate, the server stores it in
// stateDirectory and is an enrolled agent from then on, without a restart. A
// renewal's new key and certificate are stored there too.
//
// details is what the agent reports about its machine for as long as it
// runs: pass CollectMachineDetails' result outside tests. Its strings are
// cleaned to what the hub accepts before they are sent.
//
// limiter decides which connection attempts are admitted before the TLS
// handshake; pass NewRateLimiter(time.Now) outside tests.
//
// metricBuffer is what the hub's metric streams are sent from. It may be
// filled before the server serves, and before the agent is enrolled.
//
// updater is what replaces the agent when the hub asks for it. The server
// stops it when it stops itself, so give each server its own.
//
// moduleHost runs the agent's modules, for the hub's module RPCs. The server
// doesn't close it: close it once Serve has returned, when no RPC uses it any
// more. endModuleCalls cancels the context it was made with: the server calls
// it as it stops, so that an RPC waiting for a module doesn't hold up the stop
// for the module's whole deadline.
//
// now is the agent's clock, whose time every heartbeat's answer carries:
// time.Now outside tests. Whatever else stamps times the hub sees, such as
// metric samples, must use the same one, so the offset the hub measures from
// the heartbeats holds for those times too.
func NewServer(
	state State, stateDirectory string, details MachineDetails, limiter *RateLimiter, metricBuffer *MetricBuffer, updater *Updater,
	moduleHost *modules.Host, endModuleCalls context.CancelFunc, now func() time.Time, logger *slog.Logger,
) (*Server, error) {
	return newServer(state, stateDirectory, details, limiter, metricBuffer, updater, moduleHost, endModuleCalls, now, logger, handshakeTimeout)
}

// newServer is NewServer with the handshake deadline and further gRPC
// server options chosen by the caller, for tests.
func newServer(
	state State, stateDirectory string, details MachineDetails, limiter *RateLimiter, metricBuffer *MetricBuffer, updater *Updater,
	moduleHost *modules.Host, endModuleCalls context.CancelFunc, now func() time.Time, logger *slog.Logger, handshakeDeadline time.Duration,
	additionalOptions ...grpc.ServerOption,
) (*Server, error) {
	certificate, certificateError := presentedCertificate(state, now())
	if certificateError != nil {
		return nil, certificateError
	}
	server := &Server{
		limiter: limiter, metricBuffer: metricBuffer, updater: updater, now: now, logger: logger,
		moduleHost: moduleHost, endModuleCalls: endModuleCalls,
		stateDirectory: stateDirectory, report: newReport(details),
		stopSignal: make(chan struct{}),
	}
	server.state.Store(&state)
	server.presented.Store(certificate)

	tlsConfig, configError := agentprotocol.AgentTLSConfig(
		func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return server.presented.Load(), nil },
		verifyHubPin(state.HubPin),
	)
	if configError != nil {
		return nil, fmt.Errorf("configuring TLS: %w", configError)
	}
	serverOptions := append(agentprotocol.AgentServerOptions(),
		grpc.Creds(credentials.NewTLS(tlsConfig)),
		grpc.ConnectionTimeout(handshakeDeadline),
		grpc.MaxConcurrentStreams(maximumConcurrentCalls),
		grpc.ChainUnaryInterceptor(server.allowUnaryCall),
		grpc.ChainStreamInterceptor(server.allowStream),
	)
	server.grpcServer = grpc.NewServer(append(serverOptions, additionalOptions...)...)
	agenthandshake.RegisterVersionHandshakeServer(server.grpcServer, server)
	agentprotocol.RegisterAgentServer(server.grpcServer, server)
	return server, nil
}

// presentedCertificate returns what the agent presents in a handshake for
// state: its certificate when enrolled, and otherwise a self-signed one for
// its key, valid from now, which exists only in memory.
func presentedCertificate(state State, now time.Time) (*tls.Certificate, error) {
	if state.Enrolled() {
		return &tls.Certificate{
			Certificate: [][]byte{state.Certificate.Raw}, PrivateKey: state.PrivateKey, Leaf: state.Certificate,
		}, nil
	}
	serialNumber, serialError := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if serialError != nil {
		return nil, fmt.Errorf("creating the pending certificate's serial number: %w", serialError)
	}
	template := &x509.Certificate{
		SerialNumber: serialNumber,
		Subject:      pkix.Name{CommonName: "Elohim agent, enrollment pending"},
		NotBefore:    now,
		NotAfter:     now.Add(pendingCertificateLifetime),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	encodedCertificate, createError := x509.CreateCertificate(rand.Reader, template, template, state.PrivateKey.Public(), state.PrivateKey)
	if createError != nil {
		return nil, fmt.Errorf("creating the pending certificate: %w", createError)
	}
	return &tls.Certificate{Certificate: [][]byte{encodedCertificate}, PrivateKey: state.PrivateKey}, nil
}

// verifyHubPin returns the agent's check of which key its peer claims: the
// key of the peer's leaf certificate must be the one hubPin names. Any
// other certificate the peer sent is ignored, so a chain that merely
// contains the hub's certificate doesn't pass. Nothing else about the
// certificate matters: not its names, its validity period or its signature.
//
// The check only accepts or refuses, with no side effect: in TLS 1.3 it
// runs before the peer has proven it holds the leaf's key. crypto/tls
// checks that proof after it returns, and fails the handshake of a peer
// that presents the hub's certificate without the hub's key.
func verifyHubPin(hubPin string) func(tls.ConnectionState) error {
	return func(connection tls.ConnectionState) error {
		if len(connection.PeerCertificates) == 0 {
			return errNoHubCertificate
		}
		peerPin := agentprotocol.HubPin(connection.PeerCertificates[0].RawSubjectPublicKeyInfo)
		if subtle.ConstantTimeCompare([]byte(peerPin), []byte(hubPin)) != 1 {
			return errHubKeyNotPinned
		}
		return nil
	}
}

// Serve accepts the hub's connections on listener until ctx is cancelled,
// then ends any metric or module event stream, any call in a module and any
// update, lets the other RPCs in flight finish for up to 5 seconds and returns
// nil, also when ctx was cancelled before it was called. It returns an error
// if accepting connections fails by itself, after stopping the same way. It
// closes listener before returning, and nothing it started is still running
// then, RPCs included. Connection attempts over the rate
// limits are closed before the TLS handshake, and a connection that hasn't
// completed its handshake within 10 seconds is closed. Call it once.
func (server *Server) Serve(ctx context.Context, listener net.Listener) error {
	served := make(chan error, 1)
	go func() {
		served <- server.grpcServer.Serve(&limitingListener{Listener: listener, limiter: server.limiter, logger: server.logger})
	}()
	select {
	case serveError := <-served:
		// No more connections are accepted, but the open ones are still
		// served.
		server.stop()
		return fmt.Errorf("serving the hub's connections: %w", serveError)
	case <-ctx.Done():
	}

	server.stop()
	// grpc.ErrServerStopped is how grpc's Serve answers when ctx was
	// cancelled before it began: a clean stop like any other.
	if serveError := <-served; serveError != nil && !errors.Is(serveError, grpc.ErrServerStopped) {
		return fmt.Errorf("serving the hub's connections: %w", serveError)
	}
	return nil
}

// stop ends the metric and module event streams, the calls in the modules and
// the running update at once, lets the other RPCs in flight finish for up to
// shutdownGrace, closes every connection, and returns once the handlers and
// the goroutines they started have ended. Call it once.
func (server *Server) stop() {
	close(server.stopSignal)
	server.updater.cancel()
	// Before the wait below: when Serve failed by itself, nothing else has
	// ended them.
	server.endModuleCalls()
	gracefullyStopped := make(chan struct{})
	go func() {
		server.grpcServer.GracefulStop()
		close(gracefullyStopped)
	}()
	graceTimer := time.NewTimer(shutdownGrace)
	defer graceTimer.Stop()
	select {
	case <-gracefullyStopped:
	case <-graceTimer.C:
		// Stop closes the connections, and doesn't wait for the handlers. The
		// pending GracefulStop does, and then returns too.
		server.grpcServer.Stop()
		<-gracefullyStopped
	}
	// GracefulStop has waited for every handler, so none can add a goroutine
	// any more, and their streams have ended.
	server.streamWorkers.Wait()
	server.updater.wait()
}

// Run is the run command: it loads the agent's state from the state
// folder, enrolling first when config.Enrollment calls for it, reads the
// machine's details for the connection report, listens on
// config.ListenAddress, and then serves the hub and collects metrics, enrolled
// or not, until ctx is cancelled. registry is the modules built into the
// agent, by ID, which it runs as the hub enables them.
//
// notifyListening is called once, as soon as the listener is bound, and never
// when Run fails before that: a Windows service reports then that it runs.
//
// It returns an error wrapping ErrNoState when the folder holds no
// enrollment and config has none, and one wrapping ErrInvalidState when what
// the folder holds is neither a pending enrollment nor a certificate. It
// returns nil only after ctx was cancelled, and ErrReplaced when an update has
// put a new program in this one's place: the process then has to end in a way
// that makes the service manager start it again.
func Run(ctx context.Context, config RunConfig, registry map[string]sdk.Constructor, logger *slog.Logger, notifyListening func()) error {
	return run(ctx, config, registry, logger, notifyListening, collector.Start)
}

// collectionStarter starts collecting the machine's metrics and returns the
// function that stops it, as collector.Start does.
type collectionStarter func(
	ctx context.Context, hostRoot string, now func() time.Time, modules collector.Modules,
	deliver func([]*agentprotocol.MetricSample), logger *slog.Logger,
) (stop func())

// run is Run with what collects the metrics as a parameter. Run uses the
// machine's own collector; the browser tests pass one that makes them up.
func run(
	ctx context.Context, config RunConfig, registry map[string]sdk.Constructor, logger *slog.Logger, notifyListening func(),
	startCollecting collectionStarter,
) error {
	state, stateError := stateForRun(config, logger)
	if stateError != nil {
		return stateError
	}
	// One clock for all that stamps or judges the times the hub sees, as
	// NewServer asks.
	now := time.Now
	metricBuffer := NewMetricBuffer(now, logger)
	trustedKeys, keysError := release.EmbeddedTrustedKeys()
	if keysError != nil {
		return fmt.Errorf("reading the release keys in this build: %w", keysError)
	}
	runContext, endForUpdate := context.WithCancelCause(ctx)
	defer endForUpdate(nil)
	containerInstaller := newContainerInstaller(config.DockerSocketPath, logger)
	install := containerInstaller.install
	if config.Packaging == PackagingNative {
		installer, installerError := newNativeInstaller(func() { endForUpdate(ErrReplaced) }, logger)
		if installerError != nil {
			return installerError
		}
		installer.removeOldProgram()
		install = installer.install
	}
	updater := NewUpdater(config.Packaging, trustedKeys, install, logger)
	moduleContext, endModuleCalls := context.WithCancel(runContext)
	defer endModuleCalls()
	moduleHost := modules.New(moduleContext, registry, now, logger)
	// Runs once the server's RPCs (Serve waits for them) and the collector,
	// all that call the host, have ended.
	defer moduleHost.Close()
	server, serverError := NewServer(state, config.StateDirectory, CollectMachineDetails(config.HostRoot, logger),
		NewRateLimiter(time.Now), metricBuffer, updater, moduleHost, endModuleCalls, now, logger)
	if serverError != nil {
		return serverError
	}
	listener, listenError := (&net.ListenConfig{}).Listen(ctx, "tcp", config.ListenAddress)
	if listenError != nil {
		return fmt.Errorf("listening on %s: %w", config.ListenAddress, listenError)
	}
	logger.Info("agent listening for the hub",
		"address", listener.Addr().String(), "version", version.String(), "enrolled", state.Enrolled(), "hubPin", state.HubPin)
	notifyListening()
	stopCollecting := startCollecting(runContext, config.HostRoot, now, moduleHost, metricBuffer.Add, logger)
	// Also when the server fails. A collection that ends after the server has
	// stopped only goes to memory: the buffer has no stream left to wake.
	defer stopCollecting()
	if config.Packaging == PackagingContainer {
		containerInstaller.takeUpUpdate(ctx, updater)
	}
	if serveError := server.Serve(runContext, listener); serveError != nil {
		return serveError
	}
	if errors.Is(context.Cause(runContext), ErrReplaced) {
		return ErrReplaced
	}
	return nil
}
