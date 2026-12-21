package agents

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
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

// maximumAgentTimeMilliseconds is the last millisecond of the year 9999, in
// Unix milliseconds: the latest time an agent's heartbeat may report.
const maximumAgentTimeMilliseconds = 253_402_300_799_999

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
	// downAddressChanged: the hub closed the connection because the machine
	// has another address or port now, to dial that at once. Not a fault.
	downAddressChanged downCause = "addressChanged"
	// downAddressUnknown: the hub closed the connection because it couldn't
	// read whether the machine still has the address and port it dialed.
	downAddressUnknown downCause = "addressUnknown"
)

// addressDownCause returns why a connection ends whose attemptContext was
// cancelled while the hub goes on (attemptUntilMoved).
func addressDownCause(attemptContext context.Context) downCause {
	if errors.Is(context.Cause(attemptContext), errAddressUnknown) {
		return downAddressUnknown
	}
	return downAddressChanged
}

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
// expired, the machine got another address, which cancels attemptContext, or
// ctx was cancelled; the caller then closes the connection, which is never used
// again. No gRPC keepalive runs beside it: the
// heartbeat is the liveness check.
//
// The machine is up from the first answered heartbeat until the connection
// ends. Every answered heartbeat is stored as the machine's last seen, by
// the hub's clock, with the offset of the agent's clock from it. When the
// connection ends, other than by ctx, the machine's connection status is
// cleared here, before the end is logged, so whoever reads the log line
// already sees the machine down; on a cancelled ctx it is left to
// dialMachine, which clears it when it stops.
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
// From the first answered heartbeat the agent's metric stream runs beside
// the heartbeats (keepStreamingMetrics), and so do the module RPCs
// (keepModules), also during a renewal. Both have ended when keepConnection
// returns. A batch it was storing then is stored or not;
// either way the agent sends it again on its next connection.
//
// Beside the heartbeats, also during a renewal, the agent is told about an
// update as soon as it's requested (deliverUpdates). Its report and each
// heartbeat's answer then decide what becomes of the update (judgeUpdate). An
// answer about an update is waited for, at most its 10 seconds, before
// keepConnection returns, so a renewal or another address doesn't lose it.
//
// When the machine gets another address, a report or heartbeat that is under
// way and the metric stream end at once and count for nothing. A renewal is
// finished first: it runs on ctx, like the telling about an update, and not on
// attemptContext.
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
	ctx, attemptContext context.Context, connection *grpc.ClientConn, machine machineFacts, presentedCertificate *x509.Certificate,
	memory *machineMemory, logger *slog.Logger,
) attemptResult {
	client := agentprotocol.NewAgentClient(connection)
	connectionEndSignal, stopWatching := watchConnection(attemptContext, connection)
	defer stopWatching()

	agentVersion := dialer.fetchReport(attemptContext, client, machine, logger)
	dialer.judgeUpdate(ctx, machine.id, agentVersion, nil, &memory.update, logger)

	ticks, stopTicker := dialer.startHeartbeats(heartbeatInterval)
	defer stopTicker()
	var count heartbeatCount
	streamContext, cancelStream := context.WithCancel(attemptContext)
	var streamer sync.WaitGroup
	// The metric stream ends with the heartbeats, before the caller closes
	// the connection under it.
	defer func() {
		cancelStream()
		streamer.Wait()
	}()
	updateAnswers := make(chan updateAnswer)
	stopDelivering := make(chan struct{})
	go dialer.deliverUpdates(ctx, client, dialer.updateMailboxOf(machine.id), stopDelivering, updateAnswers, logger)
	defer func() {
		close(stopDelivering)
		// Until the goroutine has ended, which closes the channel. When the
		// hub stops there is nothing to record: its next run judges the
		// update by what the agent says then.
		for answer := range updateAnswers {
			if ctx.Err() == nil {
				dialer.takeAnswer(ctx, machine.id, answer, &memory.update, logger)
			}
		}
	}()
	// answeredHeartbeats tells keepModules that a heartbeat was answered, at
	// which it makes again a call that failed. It holds one signal at most.
	answeredHeartbeats := make(chan struct{}, 1)
	// exchangeHeartbeat sends a heartbeat, judges the update by its answer,
	// records the modules' statuses in it, and starts streaming metrics and
	// running the module RPCs after the first that is answered.
	exchangeHeartbeat := func() {
		wasUp := count.wasUp
		response := dialer.countHeartbeat(attemptContext, client, machine, &count, logger)
		dialer.judgeUpdate(ctx, machine.id, agentVersion, response.GetUpdateStatus(), &memory.update, logger)
		if response == nil {
			return
		}
		dialer.recordModuleStatuses(machine.id, response.GetModuleStatuses(), logger)
		if !wasUp {
			streamer.Go(func() { dialer.keepStreamingMetrics(streamContext, client, machine, &memory.metrics, logger) })
			streamer.Go(func() { dialer.keepModules(streamContext, client, machine, answeredHeartbeats, logger) })
			return
		}
		select {
		case answeredHeartbeats <- struct{}{}:
		default:
			// One waits already, and one is enough.
		}
	}
	// The first heartbeat can't be the third missed.
	exchangeHeartbeat()
	if ctx.Err() != nil {
		// The hub is stopping: that isn't the machine going down.
		return attemptFailed
	}
	certificateWait := dialer.startCertificateWait(dialer.certificateDelay(presentedCertificate, &memory.renewal))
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
			if attemptContext.Err() != nil {
				cause = addressDownCause(attemptContext)
			}
			break useConnection
		case answer, isOpen := <-updateAnswers:
			if !isOpen {
				// Only because the hub is stopping.
				return attemptFailed
			}
			dialer.takeAnswer(ctx, machine.id, answer, &memory.update, logger)
		case <-ticks:
			// Before the heartbeat: the wait below isn't the only check, so
			// a wall clock that was stepped can't keep the connection
			// running on an expired certificate.
			if certificateCause := dialer.actOnCertificate(ctx, attemptContext, client, machine, presentedCertificate, &memory.renewal, logger); certificateCause != "" {
				cause = certificateCause
				break useConnection
			}
			exchangeHeartbeat()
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
			if certificateCause := dialer.actOnCertificate(ctx, attemptContext, client, machine, presentedCertificate, &memory.renewal, logger); certificateCause != "" {
				cause = certificateCause
				break useConnection
			}
			certificateWait = dialer.startCertificateWait(dialer.certificateDelay(presentedCertificate, &memory.renewal))
		}
	}
	if ctx.Err() != nil {
		return attemptFailed
	}

	dialer.setConnection(machine, machines.ConnectionNone)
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
// is due before the renewal's turn (renewalTurn). No renewal begins once
// attemptContext is cancelled, as the machine has another address then, or may
// have: the cause is addressDownCause's.
func (dialer *Dialer) actOnCertificate(
	ctx, attemptContext context.Context, client agentprotocol.AgentClient, machine machineFacts, presentedCertificate *x509.Certificate,
	memory *renewalMemory, logger *slog.Logger,
) downCause {
	if attemptContext.Err() != nil {
		return addressDownCause(attemptContext)
	}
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
// starts the count of misses over, is stored as the machine's last seen with
// the offset of the agent's clock and, if it is the connection's first, makes
// the machine up. It returns the answer, or nil if there was none. One from an
// address the machine has left counts for nothing, and is returned as none.
func (dialer *Dialer) countHeartbeat(
	ctx context.Context, client agentprotocol.AgentClient, machine machineFacts, count *heartbeatCount, logger *slog.Logger,
) *agentprotocol.HeartbeatResponse {
	sentAt := dialer.now()
	response, heartbeatError := dialer.sendHeartbeat(ctx, client)
	if ctx.Err() != nil {
		return nil
	}
	if heartbeatError != nil {
		count.missedInARow++
		// Only the status code: the status text is the agent's.
		logger.Debug("a heartbeat was missed", "code", status.Code(heartbeatError).String(), "missedInARow", count.missedInARow)
		return nil
	}
	count.missedInARow = 0
	answeredAt := dialer.now()
	clockOffset := clockOffsetMilliseconds(response.GetAgentTimeUnixMilliseconds(), sentAt, answeredAt)
	// Not a miss if it fails: the agent answered.
	recordError := dialer.storeFinding(ctx, machine, func(transaction *sql.Tx) error {
		return recordAnsweredHeartbeat(ctx, transaction, machine.id, answeredAt, clockOffset)
	})
	if errors.Is(recordError, errAddressChanged) || ctx.Err() != nil {
		return nil
	}
	dialer.samplePublisher.setClockOffset(machine.id, clockOffset.Int64) // 0 when it wasn't measured
	if recordError != nil {
		logger.Error("recording the answered heartbeat failed", "error", recordError)
	}
	if !count.wasUp {
		count.wasUp = true
		count.firstAnsweredAt = answeredAt
		dialer.setConnection(machine, machines.ConnectionUp)
		logger.Info("the machine is up: its agent answered a heartbeat")
	}
	return response
}

// sendHeartbeat sends one heartbeat and waits up to the heartbeat timeout
// for its answer. Any error is a miss, whatever its code.
func (dialer *Dialer) sendHeartbeat(ctx context.Context, client agentprotocol.AgentClient) (*agentprotocol.HeartbeatResponse, error) {
	heartbeatContext, cancelHeartbeat := context.WithTimeout(ctx, dialer.heartbeatTimeout)
	defer cancelHeartbeat()
	return client.Heartbeat(heartbeatContext, &agentprotocol.HeartbeatRequest{})
}

// clockOffsetMilliseconds returns how far the agent's clock is ahead of the
// hub's (negative: behind), from the time the agent answered a heartbeat
// with, in Unix milliseconds. The agent read its clock at some moment
// between sentAt and answeredAt, by the hub's clock; their midpoint is the
// estimate of it, off by at most half the round trip.
//
// The result is NULL, not measured, for a time that counts as not reported:
// 0, as from an agent that doesn't send one, a negative one, or one past the
// year 9999. Those bounds also keep the subtraction from overflowing,
// whatever an agent sends. The offset isn't a time.Duration because one
// can't hold 8,000 years.
func clockOffsetMilliseconds(agentTimeMilliseconds int64, sentAt, answeredAt time.Time) sql.NullInt64 {
	if agentTimeMilliseconds <= 0 || agentTimeMilliseconds > maximumAgentTimeMilliseconds {
		return sql.NullInt64{}
	}
	midpoint := sentAt.Add(answeredAt.Sub(sentAt) / 2)
	return sql.NullInt64{Int64: agentTimeMilliseconds - midpoint.UnixMilli(), Valid: true}
}
