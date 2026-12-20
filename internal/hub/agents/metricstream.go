package agents

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"elohim/internal/hub/history"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
)

const (
	// metricQueueLength is how many batches of a stream wait, checked, for
	// their turn to be stored. Once it is full the hub stops reading, which
	// holds the agent back.
	metricQueueLength = 4
	// settledStreamDuration is how long a metric stream has to stay open for
	// the wait before the next one to start over.
	settledStreamDuration = 15 * time.Second
	// metricStreamEndTimeout is how long the agent has to end a metric
	// stream the hub is done with before the hub cancels it.
	metricStreamEndTimeout = 5 * time.Second
)

// streamEndCause is the fixed code, in the log, of why a metric stream
// ended.
type streamEndCause string

const (
	// streamEndedByAgent: the agent ended the stream, it sent what can't be
	// decoded, or the connection dropped. The code beside it tells which.
	streamEndedByAgent streamEndCause = "endedByAgent"
	// streamStoreFailed: the hub couldn't store a batch. Ending the stream
	// without acknowledging it is how the agent learns to send it again.
	streamStoreFailed streamEndCause = "storeFailed"
	// streamBatchTooLarge: a batch held more samples than any honest agent
	// sends.
	streamBatchTooLarge streamEndCause = "tooManySamples"
	// streamAddressChanged: the machine isn't at the dialed address any more,
	// and its connection is about to end.
	streamAddressChanged streamEndCause = "addressChanged"
)

// metricIntake is what the two goroutines of one metric stream share: one
// that receives and checks batches (receive), and one that stores and
// acknowledges them (Dialer.storeBatches).
type metricIntake struct {
	agentStream grpc.BidiStreamingClient[agentprotocol.BatchAcknowledgement, agentprotocol.MetricBatch]
	// queue holds the batches received and not yet handled. What is in it
	// when the stream ends is never stored: the agent, which got no
	// acknowledgement, sends it again.
	queue chan receivedBatch
	// stopSignal is closed when the hub handles no more of the stream's
	// batches.
	stopSignal chan struct{}
	// endSignal is closed once the stream has ended.
	endSignal chan struct{}
	// endError is the error receiving ended with: io.EOF, or one with the
	// call's status. Read it only after endSignal was closed.
	endError error
}

// keepStreamingMetrics opens the agent's metric stream, stores and
// acknowledges what arrives on it, and opens another when it ends, until ctx
// is cancelled or the agent turns out not to offer one. Nothing of it runs
// any more when it returns. Run it beside the heartbeats of a connection
// whose machine is up.
//
// Before another stream it waits as the dialer does before another attempt:
// from one second doubling to a minute, with jitter, and starting over after
// a stream that stayed open for settledStreamDuration. So neither an agent
// that keeps ending streams, nor a store that keeps failing, makes the hub
// open them in a tight loop.
func (dialer *Dialer) keepStreamingMetrics(
	ctx context.Context, client agentprotocol.AgentClient, machine machineFacts, memory *metricMemory, logger *slog.Logger,
) {
	backoff := initialBackoff
	for {
		openedAt := dialer.now()
		logger.Info("opening a metric stream")
		cause, code, endedAt := dialer.streamMetrics(ctx, client, machine, memory, logger)
		if ctx.Err() != nil {
			return
		}
		if cause == streamEndedByAgent && code == codes.Unimplemented {
			logger.Info("the agent offers no metric stream; not asking again on this connection")
			return
		}
		// Only the status code: the status text is the agent's.
		logger.Info("the metric stream ended", "cause", string(cause), "code", code.String())
		if endedAt.Sub(openedAt) >= settledStreamDuration {
			backoff = initialBackoff
		}
		wait := dialer.startStreamWait(jittered(backoff))
		select {
		case <-ctx.Done():
			wait.Stop()
			return
		case <-wait.C:
		}
		backoff = min(2*backoff, maximumBackoff)
	}
}

// streamMetrics runs one metric stream from its opening until the call is
// over, and returns why it ended, the call's status code, and when the hub
// had handled the last batch of it.
//
// The hub ends a stream by closing its side, and then reads until the agent
// has ended the call too, for up to metricStreamEndTimeout. That way an
// acknowledgement sent last still arrives, and the agent, which allows few
// calls at once, is done with this one before the next.
func (dialer *Dialer) streamMetrics(
	ctx context.Context, client agentprotocol.AgentClient, machine machineFacts, memory *metricMemory, logger *slog.Logger,
) (cause streamEndCause, code codes.Code, endedAt time.Time) {
	streamContext, cancelStream := context.WithCancel(ctx)
	defer cancelStream()
	agentStream, openError := client.StreamMetrics(streamContext, grpc.ForceCodecV2(newSizingCodec()))
	if openError != nil {
		return streamEndedByAgent, status.Code(openError), dialer.now()
	}
	intake := &metricIntake{
		agentStream: agentStream, queue: make(chan receivedBatch, metricQueueLength),
		stopSignal: make(chan struct{}), endSignal: make(chan struct{}),
	}
	var receiver sync.WaitGroup
	receiver.Go(intake.receive)

	cause = dialer.storeBatches(streamContext, intake, machine, memory, logger)
	endedAt = dialer.now()
	close(intake.stopSignal)
	if closeError := agentStream.CloseSend(); closeError != nil {
		// Never seen: gRPC documents it as always nil. Cancelling below ends
		// the call all the same.
		logger.Debug("closing the hub's side of the metric stream failed", "error", closeError)
	}
	endTimer := time.NewTimer(metricStreamEndTimeout)
	defer endTimer.Stop()
	select {
	case <-intake.endSignal:
	case <-endTimer.C:
	case <-ctx.Done():
	}
	cancelStream()
	receiver.Wait()
	if errors.Is(intake.endError, io.EOF) {
		return cause, codes.OK, endedAt
	}
	return cause, status.Code(intake.endError), endedAt
}

// receive puts the stream's batches in the queue, checked, until the stream
// has ended. It stops reading while the queue is full. Once the hub handles
// no more of them it throws away what still arrives.
//
// After a batch with too many samples it doesn't read on until then: such a
// batch takes some 50 times its size in memory, and one a stream is enough.
func (intake *metricIntake) receive() {
	defer close(intake.endSignal)
	for !intake.isStopped() {
		// Not Recv: it doesn't tell how many bytes arrived.
		var arrived sizedBatch
		if receiveError := intake.agentStream.RecvMsg(&arrived); receiveError != nil {
			intake.endError = receiveError
			return
		}
		batch := newReceivedBatch(&arrived.message, arrived.encodedByteCount)
		select {
		case intake.queue <- batch:
		case <-intake.stopSignal:
		}
		if batch.rejection == machines.RejectionTooManySamples {
			<-intake.stopSignal
		}
	}
	for intake.endError == nil {
		// Decoded as a message without fields, so samples cost nothing more
		// than their bytes.
		intake.endError = intake.agentStream.RecvMsg(&emptypb.Empty{})
	}
}

// isStopped reports whether the hub handles no more of the stream's batches.
func (intake *metricIntake) isStopped() bool {
	select {
	case <-intake.stopSignal:
		return true
	default:
		return false
	}
}

// storeBatches stores the batches in intake's queue and acknowledges each, in
// the order they arrived and no faster than the machine's rate allows, until
// the stream ends or the hub has to end it, and returns which. An
// acknowledgement is sent only after its batch was committed and what is new in
// it was published (samplePublisher), which waits for nobody; one for a
// rejected batch tells the agent to give the batch up. The batch of a failed
// write gets none.
//
// It also returns when ctx is cancelled, and stores nothing from the queue
// after that. The cause then means nothing: keepStreamingMetrics logs none.
//
// The samples are stored as those of machine, whose certificate the
// connection's agent presented: nothing in a batch can name another. Right
// before each batch is written it checks that the machine still is at the dialed
// address. If it isn't, the batch is neither stored, published, counted nor
// acknowledged, so the agent sends it again on its next connection. A batch
// that is past that check when a change of the address is stored is kept: the
// metrics are in a database of their own, so the check can't be in the write's
// transaction.
func (dialer *Dialer) storeBatches(
	ctx context.Context, intake *metricIntake, machine machineFacts, memory *metricMemory, logger *slog.Logger,
) streamEndCause {
	for {
		var batch receivedBatch
		select {
		case <-ctx.Done():
			return streamEndedByAgent
		case <-intake.endSignal:
			return streamEndedByAgent
		case batch = <-intake.queue:
		}
		// This looks at the two signals again: when a batch waits as well, the
		// select above may have picked that.
		if !waitForTurn(ctx, intake, memory.limiter.charge(batch, dialer.now())) {
			return streamEndedByAgent
		}
		isThere, checkError := isAtDialedAddress(ctx, dialer.mainDatabase, machine)
		if checkError != nil {
			if ctx.Err() == nil {
				logger.Error("not storing a metric batch, which the agent will send again", "error", checkError)
			}
			return streamStoreFailed
		}
		if !isThere {
			// In case the wake-up for the change was lost, as in storeFinding.
			dialer.Wake(machine.id)
			return streamAddressChanged
		}

		result := agentprotocol.BatchResult_BATCH_RESULT_REJECTED
		var drops history.Drops
		if batch.rejection == "" {
			result = agentprotocol.BatchResult_BATCH_RESULT_ACCEPTED
			var stored []*agentprotocol.MetricSample
			var writeError error
			stored, drops, writeError = dialer.metricsStore.Write(ctx, machine.id, batch.samples)
			if writeError != nil {
				if ctx.Err() == nil {
					logger.Error("storing a metric batch failed; the agent will send it again", "error", writeError)
				}
				return streamStoreFailed
			}
			if drops.Count() < len(batch.samples) {
				dialer.recordStoredSample(machine.id)
				dialer.samplePublisher.publish(machine.id, stored, dialer.now(), logger)
			}
		}
		if sendError := intake.agentStream.Send(&agentprotocol.BatchAcknowledgement{BatchNumber: batch.number, Result: result}); sendError != nil {
			// The stream has ended. Its status, which says why, is what
			// receiving returns.
			return streamEndedByAgent
		}
		// Only now: the agent sends a batch whose acknowledgement didn't go
		// out again, and it must not count twice.
		now := dialer.now()
		dialer.metricCounters.countBatch(machine.id, batch.rejection, drops, now)
		memory.logRejections(batch.rejection, now, logger)
		if batch.rejection == machines.RejectionTooManySamples {
			return streamBatchTooLarge
		}
	}
}

// waitForTurn waits for delay, and reports whether the stream is still open
// then. It returns at once when the stream ends or ctx is cancelled.
func waitForTurn(ctx context.Context, intake *metricIntake, delay time.Duration) (isOpen bool) {
	if delay > 0 {
		wait := time.NewTimer(delay)
		defer wait.Stop()
		select {
		case <-wait.C:
		case <-intake.endSignal:
		case <-ctx.Done():
		}
	}
	select {
	case <-intake.endSignal:
		return false
	case <-ctx.Done():
		return false
	default:
		return true
	}
}
