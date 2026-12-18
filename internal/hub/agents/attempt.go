package agents

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
)

// connectTimeout is how long an attempt has to resolve the machine's
// address, connect and complete the TLS handshake.
const connectTimeout = 10 * time.Second

// attemptResult is how one attempt to reach a machine ended, which decides
// when the next one is made.
type attemptResult int

const (
	// attemptFailed: the agent wasn't reached, its certificate wasn't
	// accepted, an enrollment didn't complete, or its connection ended
	// before it had stayed up for a heartbeat interval. The next attempt
	// waits longer.
	attemptFailed attemptResult = iota
	// attemptEnrolled: the agent took its new certificate. The hub redials
	// at once.
	attemptEnrolled
	// attemptUndelivered: a certificate was issued and its delivery failed.
	// The hub redials at once, to find out whether the agent holds it.
	attemptUndelivered
	// attemptDisconnected: a connection ended that had stayed up for at
	// least a heartbeat interval after its first answered heartbeat. The
	// backoff starts over.
	attemptDisconnected
)

var errConnectionSpent = errors.New("this attempt's one connection was already made")

// machineMemory is what a machine's goroutine remembers from one attempt to
// the next, so that what repeats at every redial is audited and logged
// once.
type machineMemory struct {
	// lastRejection is the last rejected certificate that was audited. Only
	// a verified handshake clears it: not reaching the agent in between
	// doesn't.
	lastRejection auditedRejection
	// supersededLogged says the log already has that the agent still holds
	// the token before the newest.
	supersededLogged bool
}

// auditedRejection identifies a rejected certificate for deduplication: one
// audit entry is written when a machine's agent is first refused, and
// another only when the certificate or the reason changes.
type auditedRejection struct {
	reason      rejectionReason
	fingerprint string
}

// connectionAttempt is one attempt to reach a machine, and the one
// connection it may make. What the agent presented in that connection's
// handshake decides, once, what the connection is.
type connectionAttempt struct {
	dialer  *Dialer
	machine machineFacts
	// spent says the attempt's connection was made. gRPC reconnects by
	// itself when a connection drops; a second connection could be to
	// another peer, so it is refused.
	spent atomic.Bool

	mutex   sync.Mutex // guards verdict
	verdict peerVerdict
}

// currentVerdict returns what the handshake made of the agent's
// certificate: the zero verdict, an unverified connection, until then.
func (attempt *connectionAttempt) currentVerdict() peerVerdict {
	attempt.mutex.Lock()
	defer attempt.mutex.Unlock()
	return attempt.verdict
}

// verifyAgent is the hub's whole check of the agent's certificate
// (agentprotocol.HubTLSConfig), and fails the handshake unless the
// certificate is accepted. It touches no database: the machine's facts were
// read before the dial.
//
// crypto/tls calls it before it has checked that the agent holds the
// certificate's key. The verdict it leaves behind is therefore only acted
// on in two ways: an acceptance once the handshake has completed, and a
// refusal as a statement about what was presented, not about who holds it.
func (attempt *connectionAttempt) verifyAgent(connection tls.ConnectionState) error {
	// A TLS 1.3 server always sends a certificate: crypto/tls fails the
	// handshake before this point if it sent none.
	verdict := classifyPeer(attempt.machine, attempt.dialer.agentCARoots, attempt.dialer.now(), connection.PeerCertificates[0])
	attempt.mutex.Lock()
	attempt.verdict = verdict
	attempt.mutex.Unlock()
	return verdict.failure()
}

// connectOnce is the attempt's network dialer for gRPC. It resolves the
// machine's registered address afresh and connects to the first resolved
// address that answers, the first time it is called; every later call
// fails, so the attempt never has a second connection.
func (attempt *connectionAttempt) connectOnce(ctx context.Context, _ string) (net.Conn, error) {
	if !attempt.spent.CompareAndSwap(false, true) {
		return nil, errConnectionSpent
	}
	addresses, resolveError := attempt.resolve(ctx)
	if resolveError != nil {
		return nil, resolveError
	}
	var networkDialer net.Dialer
	connectErrors := make([]error, 0, len(addresses))
	for _, address := range addresses {
		target := net.JoinHostPort(address.String(), strconv.Itoa(attempt.machine.port))
		connection, connectError := networkDialer.DialContext(ctx, "tcp", target)
		if connectError == nil {
			return connection, nil
		}
		connectErrors = append(connectErrors, connectError)
	}
	return nil, fmt.Errorf("connecting to the agent: %w", errors.Join(connectErrors...))
}

// resolve returns the IP addresses to try for the machine: its registered
// address if that is an IP, and otherwise what its hostname resolves to
// now.
func (attempt *connectionAttempt) resolve(ctx context.Context) ([]netip.Addr, error) {
	if address, parseError := netip.ParseAddr(attempt.machine.address); parseError == nil {
		return []netip.Addr{address}, nil
	}
	addresses, lookupError := attempt.dialer.lookupIP(ctx, attempt.machine.address)
	if lookupError != nil {
		return nil, fmt.Errorf("resolving the agent's hostname: %w", lookupError)
	}
	if len(addresses) == 0 {
		return nil, errors.New("resolving the agent's hostname: no addresses")
	}
	return addresses, nil
}

// newConnection returns the attempt's gRPC connection, which connects when
// asked to. Every connection the hub makes to an agent is created here: with
// the protocol's size limits, the TLS policy with this attempt's check of
// the agent's certificate, and the allowlist of what the resulting kind of
// connection may call.
func (attempt *connectionAttempt) newConnection() (*grpc.ClientConn, error) {
	tlsConfig, configError := agentprotocol.HubTLSConfig(
		func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return attempt.dialer.hubCertificate, nil },
		attempt.verifyAgent,
	)
	if configError != nil {
		return nil, fmt.Errorf("configuring TLS: %w", configError)
	}
	// The allowlist comes first, so it is the first interceptor to see a
	// call: one it doesn't list goes no further.
	limits := agentprotocol.HubDialOptions()
	dialOptions := make([]grpc.DialOption, 0, len(limits)+8)
	dialOptions = append(dialOptions,
		grpc.WithChainUnaryInterceptor(attempt.allowUnaryCall),
		grpc.WithChainStreamInterceptor(attempt.allowStream),
	)
	dialOptions = append(dialOptions, limits...)
	dialOptions = append(dialOptions,
		grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)),
		grpc.WithContextDialer(attempt.connectOnce),
		// The agent is dialed directly, as resolved here: never through a
		// proxy from the environment, and with no configuration from DNS.
		grpc.WithNoProxy(),
		grpc.WithDisableServiceConfig(),
		// A call isn't sent twice: the connection it would be retried on
		// doesn't exist.
		grpc.WithDisableRetry(),
		// The dialer decides how long a connection lives, not gRPC's idle
		// timer.
		grpc.WithIdleTimeout(0),
	)
	// passthrough: gRPC hands the target to connectOnce unresolved.
	target := "passthrough:///" + net.JoinHostPort(attempt.machine.address, strconv.Itoa(attempt.machine.port))
	return grpc.NewClient(target, dialOptions...)
}

// attempt makes one connection to a machine's agent and uses it for what
// the agent's certificate allows: an enrollment, or a normal connection
// that is kept, with heartbeats, until it ends. It returns when the
// connection is closed.
//
// memory is what the machine's goroutine remembers between attempts, which
// attempt updates.
func (dialer *Dialer) attempt(ctx context.Context, machine machineFacts, memory *machineMemory) attemptResult {
	logger := dialer.logger.With("machine", machine.id)
	thisAttempt := &connectionAttempt{dialer: dialer, machine: machine}
	connection, clientError := thisAttempt.newConnection()
	if clientError != nil {
		logger.Error("creating the connection to the agent failed", "error", clientError)
		return attemptFailed
	}
	defer func() {
		if closeError := connection.Close(); closeError != nil {
			logger.Debug("closing the connection to the agent failed", "error", closeError)
		}
	}()

	if !waitUntilReady(ctx, connection) {
		dialer.recordFailure(ctx, machine, thisAttempt.currentVerdict(), &memory.lastRejection)
		return attemptFailed
	}
	// The handshake completed, so the agent holds the key of the
	// certificate the verdict accepted.
	verdict := thisAttempt.currentVerdict()
	memory.lastRejection = auditedRejection{}
	switch verdict.kind {
	case kindEnrollment:
		dialer.setConnection(machine.id, machines.ConnectionNone)
		return dialer.enroll(ctx, agentprotocol.NewAgentClient(connection), machine, verdict.certificate, memory)
	case kindNormal:
		memory.supersededLogged = false
		if verdict.isFirstPresentation {
			// The agent holds the certificate: the machine is enrolled from
			// here on. Unless that is recorded the machine isn't listed as
			// enrolled, so the connection isn't kept as if it were.
			presented := storedCertificate{role: verdict.matchedRole, certificate: verdict.certificate}
			if markError := markPresented(ctx, dialer.mainDatabase, machine.id, presented, dialer.now()); markError != nil {
				logger.Error("recording the certificate's first presentation failed", "error", markError)
				dialer.setConnection(machine.id, machines.ConnectionNone)
				return attemptFailed
			}
		}
		dialer.setConnection(machine.id, machines.ConnectionEstablished)
		logger.Info("connected to the agent")
		if stayedUp := dialer.keepConnection(ctx, connection, machine.id, logger); !stayedUp {
			return attemptFailed
		}
		return attemptDisconnected
	case kindUnverified:
	}
	return attemptFailed
}

// waitUntilReady starts connecting and reports whether the connection
// completed its handshake within connectTimeout. It gives up at the first
// failure: the attempt has one connection.
func waitUntilReady(ctx context.Context, connection *grpc.ClientConn) bool {
	connectContext, cancelConnect := context.WithTimeout(ctx, connectTimeout)
	defer cancelConnect()
	connection.Connect()
	startedConnecting := false
	for {
		state := connection.GetState()
		switch state {
		case connectivity.Ready:
			return true
		case connectivity.TransientFailure, connectivity.Shutdown:
			return false
		case connectivity.Connecting:
			startedConnecting = true
		case connectivity.Idle:
			// Idle before the first try is the start; idle after it means
			// the connection came and went.
			if startedConnecting {
				return false
			}
		}
		if !connection.WaitForStateChange(connectContext, state) {
			return false
		}
	}
}

// holdConnection returns when an established connection is no longer ready,
// or ctx is cancelled. keepConnection watches with it for a connection that
// dropped between two heartbeats.
func holdConnection(ctx context.Context, connection *grpc.ClientConn) {
	for connection.GetState() == connectivity.Ready {
		if !connection.WaitForStateChange(ctx, connectivity.Ready) {
			return
		}
	}
}

// recordFailure records why an attempt made no usable connection. A refused
// certificate shows the machine as certificate rejected and is audited,
// once per certificate and reason; the machine's own expired certificate
// shows it as certificate expired, unaudited; anything else is an agent that
// wasn't reached.
func (dialer *Dialer) recordFailure(ctx context.Context, machine machineFacts, verdict peerVerdict, lastRejection *auditedRejection) {
	logger := dialer.logger.With("machine", machine.id)
	switch {
	case verdict.rejection != "":
		dialer.setConnection(machine.id, machines.ConnectionCertificateRejected)
		rejection := auditedRejection{reason: verdict.rejection, fingerprint: fingerprint(verdict.certificate.Raw)}
		if rejection == *lastRejection {
			logger.Debug("the agent's certificate was rejected again", "reason", string(rejection.reason))
			return
		}
		appendError := dialer.auditLog.Append(ctx, audit.Entry{
			ActorType:  audit.ActorSystem,
			Action:     "machine.certificate_rejected",
			TargetType: "machine",
			TargetID:   machine.id,
			TargetName: machine.displayName,
			Result:     audit.ResultFailure,
			Details: map[string]any{
				"reason": string(rejection.reason), "fingerprint": rejection.fingerprint, "address": machine.address, "port": machine.port,
			},
		})
		if appendError != nil {
			// Not remembered, so the next attempt audits it.
			logger.Error("auditing a rejected certificate failed", "error", appendError)
			return
		}
		*lastRejection = rejection
		logger.Warn("the agent's certificate was rejected", "reason", string(rejection.reason), "fingerprint", rejection.fingerprint)
	case verdict.expired:
		dialer.setConnection(machine.id, machines.ConnectionCertificateExpired)
		logger.Debug("the agent presented its certificate after it expired")
	default:
		dialer.setConnection(machine.id, machines.ConnectionNone)
		logger.Debug("the agent wasn't reached")
	}
}
