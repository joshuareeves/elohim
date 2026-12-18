package agents

import (
	"context"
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

// downCause is the fixed code, in the log, of why a connection ended.
type downCause string

const (
	// downHeartbeatsMissed: maximumMissedHeartbeats in a row went
	// unanswered on a connection that was still there.
	downHeartbeatsMissed downCause = "heartbeatsMissed"
	// downConnectionDropped: the connection ended.
	downConnectionDropped downCause = "connectionDropped"
)

// startTicker is the dialer's default source of heartbeat ticks: a
// time.Ticker.
func startTicker(interval time.Duration) (ticks <-chan time.Time, stop func()) {
	ticker := time.NewTicker(interval)
	return ticker.C, ticker.Stop
}

// keepConnection uses a normal connection, one to an agent that presented
// its machine's current certificate, until it ends: it asks for the agent's
// report once, then sends a heartbeat at once and at every tick. It returns
// when three heartbeats in a row were missed, the connection dropped, or
// ctx was cancelled; the caller then closes the connection, which is never
// used again. No gRPC keepalive runs beside it: the heartbeat is the
// liveness check.
//
// The machine is up from the first answered heartbeat until the connection
// ends. Every answered heartbeat is stored as the machine's last seen, by
// the hub's clock. When the connection ends, other than by ctx, the
// machine's connection status is cleared here, before the end is logged, so
// whoever reads the log line already sees the machine down; on a cancelled
// ctx it is left to dialMachine, which clears it when it stops.
//
// stayedUp says the connection was worth having: by the hub's clock, it
// lasted at least one heartbeat interval after its first answered
// heartbeat. Any other connection counts as a failed attempt, so an agent
// that completes handshakes, or answers one heartbeat, and then drops is
// redialed no faster than one that can't be reached.
func (dialer *Dialer) keepConnection(ctx context.Context, connection *grpc.ClientConn, machineID string, logger *slog.Logger) (stayedUp bool) {
	client := agentprotocol.NewAgentClient(connection)

	// connectionEndSignal is closed when the connection leaves ready, or when
	// this function returns.
	watchContext, stopWatching := context.WithCancel(ctx)
	connectionEndSignal := make(chan struct{})
	var watcher sync.WaitGroup
	watcher.Go(func() {
		holdConnection(watchContext, connection)
		close(connectionEndSignal)
	})
	defer watcher.Wait()
	defer stopWatching()

	dialer.fetchReport(ctx, client, machineID, logger)

	ticks, stopTicker := dialer.startHeartbeats(heartbeatInterval)
	defer stopTicker()
	cause := downConnectionDropped
	missedInARow := 0
	wasUp := false
	var firstAnsweredAt time.Time
sendHeartbeats:
	for {
		heartbeatError := dialer.sendHeartbeat(ctx, client)
		if ctx.Err() != nil {
			// The hub is stopping: that isn't the machine going down.
			return false
		}
		if heartbeatError == nil {
			missedInARow = 0
			answeredAt := dialer.now()
			// Not a miss if it fails: the agent answered.
			if recordError := recordLastSeen(ctx, dialer.mainDatabase, machineID, answeredAt); recordError != nil && ctx.Err() == nil {
				logger.Error("recording the answered heartbeat failed", "error", recordError)
			}
			if !wasUp {
				wasUp = true
				firstAnsweredAt = answeredAt
				dialer.setConnection(machineID, machines.ConnectionUp)
				logger.Info("the machine is up: its agent answered a heartbeat")
			}
		} else {
			missedInARow++
			// Only the status code: the status text is the agent's.
			logger.Debug("a heartbeat was missed", "code", status.Code(heartbeatError).String(), "missedInARow", missedInARow)
			if missedInARow >= maximumMissedHeartbeats {
				if connection.GetState() == connectivity.Ready {
					cause = downHeartbeatsMissed
				}
				break sendHeartbeats
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-connectionEndSignal:
			if ctx.Err() != nil {
				return false
			}
			break sendHeartbeats
		case <-ticks:
		}
	}

	dialer.setConnection(machineID, machines.ConnectionNone)
	if !wasUp {
		logger.Info("the connection to the agent ended before a heartbeat was answered", "cause", string(cause))
		return false
	}
	logger.Info("the machine is down", "cause", string(cause))
	return dialer.now().Sub(firstAnsweredAt) >= heartbeatInterval
}

// sendHeartbeat sends one heartbeat and waits up to the heartbeat timeout
// for its answer. Any error is a miss, whatever its code.
func (dialer *Dialer) sendHeartbeat(ctx context.Context, client agentprotocol.AgentClient) error {
	heartbeatContext, cancelHeartbeat := context.WithTimeout(ctx, dialer.heartbeatTimeout)
	defer cancelHeartbeat()
	_, heartbeatError := client.Heartbeat(heartbeatContext, &agentprotocol.HeartbeatRequest{})
	return heartbeatError
}
