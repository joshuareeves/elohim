package agents

import (
	"context"
	"crypto/tls"
	"database/sql"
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

// rejectionAuditInterval is how long after an audit entry about a machine's
// rejected certificate no other is written for the same reason. Whatever
// answers at the machine's address chooses its certificate, and the audit log
// is kept for good: without a limit, a new certificate every time would get an
// entry at every redial. The limit is per reason, so that a throwaway
// certificate can't keep one issued to another machine out of the audit log.
const rejectionAuditInterval = 24 * time.Hour

// attemptResult is how one attempt to reach a machine ended, which decides
// when the next one is made.
type attemptResult int

const (
	// attemptFailed: the agent wasn't reached, its certificate wasn't
	// accepted, the version handshake failed or showed an incompatible
	// agent, an enrollment didn't complete, a renewed certificate
	// couldn't be made the current one, a renewal-only connection sent no
	// certificate or dropped while waiting to renew, or its connection ended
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
	// attemptRenewed: a renewed certificate was sent to the agent, whether
	// or not it arrived. The hub redials at once, so the agent presents the
	// certificate it now holds.
	attemptRenewed
	// attemptCertificateExpired: the certificate of a held connection
	// reached its expiry and the hub closed the connection. It redials at
	// once, and that connection is for renewal only.
	attemptCertificateExpired
	// attemptRenewedAfterStayingUp and
	// attemptCertificateExpiredAfterStayingUp are the two above for a
	// connection that had stayed up for at least a heartbeat interval after
	// its first answered heartbeat: the hub redials at once all the same,
	// and the backoff starts over, as after attemptDisconnected.
	attemptRenewedAfterStayingUp
	attemptCertificateExpiredAfterStayingUp
	// attemptAddressChanged: the machine got another address or port during
	// the attempt, however far that got, or the hub couldn't tell whether it
	// did. The hub reads the record and dials again at once, and the backoff
	// starts over.
	attemptAddressChanged
)

var errConnectionSpent = errors.New("this attempt's one connection was already made")

// machineMemory is what a machine's goroutine remembers from one attempt to
// the next, so that what repeats at every redial is audited and logged
// once.
type machineMemory struct {
	// rejections is what is remembered about the machine's rejected
	// certificates. It is the dialer's, and outlives the goroutine
	// (rejectionMemoriesOf).
	rejections *rejectionMemories
	// incompatible is what is remembered about the machine's incompatible
	// answers to the version handshake. It is the dialer's, and outlives the
	// goroutine (incompatibleMemoryOf).
	incompatible *incompatibleMemory
	// supersededLogged says the log already has that the agent still holds
	// the token before the newest.
	supersededLogged bool
	// renewal is what is remembered about renewing the machine's
	// certificate.
	renewal renewalMemory
	// metrics is what is remembered about the machine's metric streams.
	metrics metricMemory
	// update is what is remembered about the machine's update.
	update updateMemory
}

// rejectionMemories is what the dialer remembers of the certificates it
// rejected at one machine, at the address and port where it was last read to
// be. It starts over when the machine gets others (Dialer.noticeAddress).
type rejectionMemories struct {
	address string
	port    int
	// byReason has no entry for a reason nothing was rejected for yet.
	byReason map[rejectionReason]rejectionMemory
}

// rejectionMemory is what the dialer remembers of the certificates it rejected
// for one reason at one machine, so that each is audited and logged once.
type rejectionMemory struct {
	// auditedFingerprint is the fingerprint of the certificate last audited,
	// and loggedFingerprint that of the last one since then that was logged
	// because it came too early to be audited. Either is empty when there is
	// none. Only a verified handshake clears them: not reaching the agent in
	// between doesn't.
	auditedFingerprint string
	loggedFingerprint  string
	// auditedAt is when, by the hub's clock, the last entry was written; the
	// zero time when there was none. Nothing clears it, not even a verified
	// handshake: an address where the machine's own agent and another answer
	// in turn would otherwise lift the limit.
	auditedAt time.Time
}

// rejectionMemoriesOf returns what is remembered of a machine's rejected
// certificates, for its goroutine to use and change. It is the same each time,
// so the limit on audit entries also holds across a goroutine that stopped, as
// when the machine's token expired, and the one a new token starts.
func (dialer *Dialer) rejectionMemoriesOf(machineID string) *rejectionMemories {
	dialer.mutex.Lock()
	defer dialer.mutex.Unlock()
	memories, found := dialer.rejectionMemories[machineID]
	if !found {
		memories = &rejectionMemories{byReason: map[rejectionReason]rejectionMemory{}}
		dialer.rejectionMemories[machineID] = memories
	}
	return memories
}

// noticeAddress forgets what was seen of the machine at another address or port
// than the ones it was now read with: the status of its connection, and its
// rejected certificates. The limit on their audit entries starts over, so a
// certificate that is rejected at the new address is audited. That doesn't let
// anyone fill the audit log: every such start took a change that is in it.
func (dialer *Dialer) noticeAddress(machine machineFacts, rejections *rejectionMemories) {
	if rejections.address == machine.address && rejections.port == machine.port {
		return
	}
	rejections.address, rejections.port = machine.address, machine.port
	clear(rejections.byReason)
	dialer.setConnection(machine, machines.ConnectionNone)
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
// the agent's certificate allows: an enrollment, a normal connection that is
// kept, with heartbeats, until it ends, or, after the certificate's expiry,
// a renewal and nothing else. It returns when the connection is closed.
//
// The version handshake is the first call on each of them: unless the agent
// speaks a protocol version the hub does, nothing else is called and the
// connection is closed. What the TLS handshake proved about the agent's
// certificate is recorded before it, whatever the protocol version.
//
// memory is what the machine's goroutine remembers between attempts, which
// attempt updates.
//
// attemptContext, which is made from ctx, is cancelled when the machine gets
// another address, or may have (attemptUntilMoved). Everything then ends at once, and nothing
// more that it finds out is recorded, except for an enrollment, a renewal and
// the telling about an update: those have ctx, and are finished.
func (dialer *Dialer) attempt(ctx, attemptContext context.Context, machine machineFacts, memory *machineMemory) attemptResult {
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

	if !waitUntilReady(attemptContext, connection) {
		if attemptContext.Err() == nil {
			dialer.recordFailure(attemptContext, machine, thisAttempt.currentVerdict(), memory.rejections.byReason)
		}
		return attemptFailed
	}
	// The handshake completed, so the agent holds the key of the
	// certificate the verdict accepted.
	verdict := thisAttempt.currentVerdict()
	for reason, rejection := range memory.rejections.byReason {
		memory.rejections.byReason[reason] = rejectionMemory{auditedAt: rejection.auditedAt}
	}
	switch verdict.kind {
	case kindEnrollment:
		if !dialer.agreeOnProtocol(attemptContext, connection, machine, verdict.certificate, memory, logger) {
			return attemptFailed
		}
		dialer.setConnection(machine, machines.ConnectionNone)
		return dialer.enroll(ctx, attemptContext, agentprotocol.NewAgentClient(connection), machine, verdict.certificate, memory)
	case kindNormal, kindRenewalOnly:
		memory.supersededLogged = false
		switch {
		case verdict.matchedRole == rolePending:
			// The renewed certificate arrived. Unless it becomes the current
			// one the connection isn't used: the next attempt promotes it.
			promoteError := dialer.storeFinding(attemptContext, machine, func(transaction *sql.Tx) error {
				return promotePending(attemptContext, transaction, machine.id, verdict.certificate, dialer.now())
			})
			if promoteError != nil {
				if attemptContext.Err() == nil && !errors.Is(promoteError, errAddressChanged) {
					logger.Error("making the renewed certificate the machine's current one failed", "error", promoteError)
				}
				dialer.setConnection(machine, machines.ConnectionNone)
				return attemptFailed
			}
			memory.renewal = renewalMemory{}
			logger.Info("the agent presented its renewed certificate: it is now the machine's current one",
				"serial", serialText(verdict.certificate))
		case verdict.isFirstPresentation:
			// The agent holds the certificate: the machine is enrolled from
			// here on. Unless that is recorded the machine isn't listed as
			// enrolled, so the connection isn't kept as if it were.
			//
			// The status comes before the row here: a machine that is enrolled
			// and not connected is down, and a new one must not be for the time
			// the version handshake takes. Later attempts keep the status of
			// the one before until theirs is known, so that an incompatible
			// machine doesn't alternate.
			dialer.setConnection(machine, machines.ConnectionEstablished)
			presented := storedCertificate{role: verdict.matchedRole, certificate: verdict.certificate}
			markError := dialer.storeFinding(attemptContext, machine, func(transaction *sql.Tx) error {
				return markPresented(attemptContext, transaction, machine.id, presented, dialer.now())
			})
			if markError != nil {
				if attemptContext.Err() == nil && !errors.Is(markError, errAddressChanged) {
					logger.Error("recording the certificate's first presentation failed", "error", markError)
				}
				dialer.setConnection(machine, machines.ConnectionNone)
				return attemptFailed
			}
		}
		if !dialer.agreeOnProtocol(attemptContext, connection, machine, verdict.certificate, memory, logger) {
			return attemptFailed
		}
		if verdict.kind == kindRenewalOnly {
			dialer.setConnection(machine, machines.ConnectionCertificateExpired)
			logger.Info("connected to the agent only to renew: its certificate has expired")
			return dialer.renewExpired(ctx, attemptContext, connection, machine, verdict.certificate, &memory.renewal, logger)
		}
		dialer.setConnection(machine, machines.ConnectionEstablished)
		logger.Info("connected to the agent")
		return dialer.keepConnection(ctx, attemptContext, connection, machine, verdict.certificate, memory, logger)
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
// or ctx is cancelled.
func holdConnection(ctx context.Context, connection *grpc.ClientConn) {
	for connection.GetState() == connectivity.Ready {
		if !connection.WaitForStateChange(ctx, connectivity.Ready) {
			return
		}
	}
}

// watchConnection watches an established connection for whoever uses it
// between two calls: connectionEndSignal is closed when the connection
// leaves ready, ctx is cancelled or stopWatching is called. Call
// stopWatching when done with the connection: it ends the watching
// goroutine and waits for it.
func watchConnection(ctx context.Context, connection *grpc.ClientConn) (connectionEndSignal <-chan struct{}, stopWatching func()) {
	watchContext, cancelWatch := context.WithCancel(ctx)
	endSignal := make(chan struct{})
	var watcher sync.WaitGroup
	watcher.Go(func() {
		holdConnection(watchContext, connection)
		close(endSignal)
	})
	return endSignal, func() {
		cancelWatch()
		watcher.Wait()
	}
}

// recordFailure records why an attempt made no usable connection. A refused
// certificate shows the machine as certificate rejected, with what is known of
// why (findRejectionCause), and is audited, once per certificate and reason;
// anything else is an agent that wasn't reached. A rejection within
// rejectionAuditInterval of the machine's last entry for the same reason is only
// logged, and audited at the first attempt after that if the agent still presents
// that certificate. A rejection at an address the machine has left isn't audited.
//
// rejections is what is remembered of the machine's rejections, which
// recordFailure updates.
func (dialer *Dialer) recordFailure(
	ctx context.Context, machine machineFacts, verdict peerVerdict, rejections map[rejectionReason]rejectionMemory,
) {
	logger := dialer.logger.With("machine", machine.id)
	switch {
	case verdict.rejection != "":
		cause, causeError := findRejectionCause(ctx, dialer.mainDatabase, machine, verdict)
		if causeError != nil && ctx.Err() == nil {
			logger.Error("finding out how the agent's rejected certificate came about failed", "error", causeError)
		}
		dialer.setRejected(machine, cause)
		reason, rejectedFingerprint := verdict.rejection, fingerprint(verdict.certificate.Raw)
		memory := rejections[reason]
		now := dialer.now()
		isTooEarly := !memory.auditedAt.IsZero() && now.Sub(memory.auditedAt) < rejectionAuditInterval
		if rejectedFingerprint == memory.auditedFingerprint || isTooEarly && rejectedFingerprint == memory.loggedFingerprint {
			logger.Debug("the agent's certificate was rejected again", "reason", string(reason))
			return
		}
		if isTooEarly {
			memory.loggedFingerprint = rejectedFingerprint
			rejections[reason] = memory
			logger.Warn("the agent's certificate was rejected, too soon after the last audit entry to be audited",
				"reason", string(reason), "fingerprint", rejectedFingerprint)
			return
		}
		appendError := dialer.storeFinding(ctx, machine, func(*sql.Tx) error {
			return dialer.auditLog.Append(ctx, audit.Entry{
				ActorType:  audit.ActorSystem,
				Action:     "machine.certificate_rejected",
				TargetType: "machine",
				TargetID:   machine.id,
				TargetName: machine.displayName,
				Result:     audit.ResultFailure,
				Details: map[string]any{
					"reason": string(reason), "fingerprint": rejectedFingerprint, "address": machine.address, "port": machine.port,
				},
			})
		})
		if errors.Is(appendError, errAddressChanged) || ctx.Err() != nil {
			return
		}
		if appendError != nil {
			// Not remembered, so the next attempt audits it.
			logger.Error("auditing a rejected certificate failed", "error", appendError)
			return
		}
		rejections[reason] = rejectionMemory{auditedFingerprint: rejectedFingerprint, auditedAt: now}
		logger.Warn("the agent's certificate was rejected", "reason", string(reason), "fingerprint", rejectedFingerprint)
	default:
		dialer.setConnection(machine, machines.ConnectionNone)
		logger.Debug("the agent wasn't reached")
	}
}
