package agents

import (
	"context"
	"crypto/x509"
	"log/slog"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/status"

	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
)

const (
	// heartbeatInterval is how often the hub sends a heartbeat on a
	// connection, after the first, which goes out at once.
	heartbeatInterval = 15 * time.Second
	// heartbeatTimeout is how long the agent has to answer each heartbeat.
	// It is shorter than the interval, so heartbeats never overlap.
	heartbeatTimeout = 10 * time.Second
	// maximumMissedHeartbeats is how many heartbeats in a row may go
	// unanswered before the machine is down and its connection closed.
	maximumMissedHeartbeats = 3
)

// downCause is the fixed code, in the log, of why a connection ended.
type downCause string

const (
	// downHeartbeatsMissed: maximumMissedHeartbeats in a row went
	// unanswered on a connection that was still there.
	downHeartbeatsMissed downCause = "heartbeatsMissed"
	// downConnectionDropped: the connection ended.
	downConnectionDropped downCause = "connectionDropped"
	// downRenewed: the hub closed the connection after sending the agent a
	// renewed certificate, to redial at once. Not a fault.
	downRenewed downCause = "renewed"
	// downCertificateExpired: the hub closed the connection because the
	// certificate the agent presented on it reached its expiry.
	downCertificateExpired downCause = "certificateExpired"
)

// startTicker is the dialer's default source of heartbeat ticks: a
// time.Ticker.
func startTicker(interval time.Duration) (ticks <-chan time.Time, stop func()) {
	ticker := time.NewTicker(interval)
	return ticker.C, ticker.Stop
}

// heartbeatCount is what a connection's heartbeats have shown so far.
type heartbeatCount struct {
	// missedInARow is how many heartbeats went unanswered since the last
	// answer.
	missedInARow int
	// wasUp says a heartbeat was answered on the connection.
	wasUp bool
	// firstAnsweredAt is when, by the hub's clock, the first one was.
	firstAnsweredAt time.Time
}

// keepConnection uses a normal connection, one to an agent that presented
// its machine's current certificate within its validity, until it ends: it
// asks for the agent's report once, then sends a heartbeat at once and at
// every tick. It returns when three heartbeats in a row were missed, the
// connection dropped, a renewed certificate was sent, the certificate
// expired, or ctx was cancelled; the caller then closes the connection,
// which is never used again. No gRPC keepalive runs beside it: the
// heartbeat is the liveness check.
//
// The machine is up from the first answered heartbeat until the connection
// ends. Every answered heartbeat is stored as the machine's last seen, by
// the hub's clock. When the connection ends, other than by ctx, the
// machine's connection status is cleared here, before the end is logged, so
// whoever reads the log line already sees the machine down; on a cancelled
// ctx it is left to dialMachine, which clears it when it stops.
//
// Once the first heartbeat is out, one wait runs beside the heartbeats, to
// the earlier of the renewal's turn (renewalTurn) and the expiry of
// presentedCertificate, the certificate the agent presented. When it ends,
// and also before every later heartbeat, the hub's clock decides
// (actOnCertificate): an expired certificate ends the connection, since it
// allows nothing but renewal, and a due renewal is run (renew), with the
// heartbeats paused meanwhile and none counted as missed. A renewal that
// sent a certificate ends the connection; one that failed before that is
// tried again on this connection after the renewal backoff.
//
// The result says when to dial again. attemptDisconnected means the
// connection was worth having: by the hub's clock, it lasted at least one
// heartbeat interval after its first answered heartbeat. A connection that
// ended sooner by itself is attemptFailed, so an agent that completes
// handshakes, or answers one heartbeat, and then drops is redialed no faster
// than one that can't be reached. A connection the hub closed over its
// certificate is attemptRenewed or attemptCertificateExpired, or their
// AfterStayingUp forms if it lasted as long.
func (dialer *Dialer) keepConnection(
	ctx context.Context, connection *grpc.ClientConn, machine machineFacts, presentedCertificate *x509.Certificate,
	memory *renewalMemory, logger *slog.Logger,
) attemptResult {
	client := agentprotocol.NewAgentClient(connection)
	connectionEndSignal, stopWatching := watchConnection(ctx, connection)
	defer stopWatching()

	dialer.fetchReport(ctx, client, machine.id, logger)

	ticks, stopTicker := dialer.startHeartbeats(heartbeatInterval)
	defer stopTicker()
	var count heartbeatCount
	// The first heartbeat can't be the third missed.
	dialer.countHeartbeat(ctx, client, machine.id, &count, logger)
	if ctx.Err() != nil {
		// The hub is stopping: that isn't the machine going down.
		return attemptFailed
	}
	certificateWait := dialer.startCertificateWait(dialer.certificateDelay(presentedCertificate, memory))
	// The wait is replaced each time it ends: the last one is stopped.
	defer func() { certificateWait.Stop() }()

	cause := downConnectionDropped
useConnection:
	for {
		select {
		case <-ctx.Done():
			return attemptFailed
		case <-connectionEndSignal:
			if ctx.Err() != nil {
				return attemptFailed
			}
			break useConnection
		case <-ticks:
			// Before the heartbeat: the wait below isn't the only check, so
			// a wall clock that was stepped can't keep the connection
			// running on an expired certificate.
			if certificateCause := dialer.actOnCertificate(ctx, client, machine, presentedCertificate, memory, logger); certificateCause != "" {
				cause = certificateCause
				break useConnection
			}
			dialer.countHeartbeat(ctx, client, machine.id, &count, logger)
			if ctx.Err() != nil {
				return attemptFailed
			}
			if count.missedInARow >= maximumMissedHeartbeats {
				if connection.GetState() == connectivity.Ready {
					cause = downHeartbeatsMissed
				}
				break useConnection
			}
		case <-certificateWait.C:
			if certificateCause := dialer.actOnCertificate(ctx, client, machine, presentedCertificate, memory, logger); certificateCause != "" {
				cause = certificateCause
				break useConnection
			}
			certificateWait = dialer.startCertificateWait(dialer.certificateDelay(presentedCertificate, memory))
		}
	}
	if ctx.Err() != nil {
		return attemptFailed
	}

	dialer.setConnection(machine.id, machines.ConnectionNone)
	if count.wasUp {
		logger.Info("the machine is down", "cause", string(cause))
	} else {
		logger.Info("the connection to the agent ended before a heartbeat was answered", "cause", string(cause))
	}
	stayedUp := count.wasUp && dialer.now().Sub(count.firstAnsweredAt) >= heartbeatInterval
	switch {
	case cause == downRenewed && stayedUp:
		return attemptRenewedAfterStayingUp
	case cause == downRenewed:
		return attemptRenewed
	case cause == downCertificateExpired && stayedUp:
		return attemptCertificateExpiredAfterStayingUp
	case cause == downCertificateExpired:
		return attemptCertificateExpired
	case stayedUp:
		return attemptDisconnected
	}
	return attemptFailed
}

// actOnCertificate does what the hub's clock says is due for the
// certificate a held connection's agent presented, and returns why the
// connection must now be closed, or "" if it goes on: downCertificateExpired
// when the certificate has expired, since it allows nothing but renewal, and
// downRenewed when its renewal was due and a certificate was sent (renew). A
// renewal that failed before that leaves the connection as it was. Nothing
// is due before the renewal's turn (renewalTurn).
func (dialer *Dialer) actOnCertificate(
	ctx context.Context, client agentprotocol.AgentClient, machine machineFacts, presentedCertificate *x509.Certificate,
	memory *renewalMemory, logger *slog.Logger,
) downCause {
	now := dialer.now()
	if hasExpired(presentedCertificate, now) {
		return downCertificateExpired
	}
	if now.Before(renewalTurn(presentedCertificate, memory)) {
		return ""
	}
	if certificateSent := dialer.renew(ctx, client, machine, presentedCertificate, issueReasonRenewal, memory, logger); certificateSent {
		return downRenewed
	}
	return ""
}

// certificateDelay returns how long a held connection waits before it next
// has to act on certificate, the one its agent presented: until the
// renewal's turn, or until the first moment the certificate has expired, if
// that is sooner. Zero when that moment has come.
func (dialer *Dialer) certificateDelay(certificate *x509.Certificate, memory *renewalMemory) time.Duration {
	actAt := renewalTurn(certificate, memory)
	// hasExpired is true from the moment after the last valid one.
	if expiredFrom := certificate.NotAfter.Add(time.Nanosecond); expiredFrom.Before(actAt) {
		actAt = expiredFrom
	}
	return max(0, actAt.Sub(dialer.now()))
}

// countHeartbeat sends one heartbeat and counts its outcome. An answer
// starts the count of misses over, is stored as the machine's last seen and,
// if it is the connection's first, makes the machine up.
func (dialer *Dialer) countHeartbeat(
	ctx context.Context, client agentprotocol.AgentClient, machineID string, count *heartbeatCount, logger *slog.Logger,
) {
	heartbeatError := dialer.sendHeartbeat(ctx, client)
	if ctx.Err() != nil {
		return
	}
	if heartbeatError != nil {
		count.missedInARow++
		// Only the status code: the status text is the agent's.
		logger.Debug("a heartbeat was missed", "code", status.Code(heartbeatError).String(), "missedInARow", count.missedInARow)
		return
	}
	count.missedInARow = 0
	answeredAt := dialer.now()
	// Not a miss if it fails: the agent answered.
	if recordError := recordLastSeen(ctx, dialer.mainDatabase, machineID, answeredAt); recordError != nil && ctx.Err() == nil {
		logger.Error("recording the answered heartbeat failed", "error", recordError)
	}
	if !count.wasUp {
		count.wasUp = true
		count.firstAnsweredAt = answeredAt
		dialer.setConnection(machineID, machines.ConnectionUp)
		logger.Info("the machine is up: its agent answered a heartbeat")
	}
}

// sendHeartbeat sends one heartbeat and waits up to the heartbeat timeout
// for its answer. Any error is a miss, whatever its code.
func (dialer *Dialer) sendHeartbeat(ctx context.Context, client agentprotocol.AgentClient) error {
	heartbeatContext, cancelHeartbeat := context.WithTimeout(ctx, dialer.heartbeatTimeout)
	defer cancelHeartbeat()
	_, heartbeatError := client.Heartbeat(heartbeatContext, &agentprotocol.HeartbeatRequest{})
	return heartbeatError
}
