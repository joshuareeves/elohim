package agent

import (
	"container/list"
	"errors"
	"fmt"
	"io"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/repeatedevent"
)

// metricStream is the buffer's side of one StreamMetrics call: which batches
// to send on it next, and which it has sent that the hub hasn't
// acknowledged. Make one with openStream.
//
// The batches in the buffer when it was opened are its backfill, and those
// added since are live. Live ones always go first, and at most one backfill
// batch awaits its acknowledgement at a time, so a live batch never waits
// behind the backfill.
//
// Its methods are safe for concurrent use. Once the stream has been closed
// or replaced by a newer one they do nothing.
type metricStream struct {
	buffer *MetricBuffer
	// endSignal is closed when the stream was closed or replaced.
	endSignal chan struct{}
	// wakeSignal holds a value when there may be a batch to send since next
	// last returned none.
	wakeSignal chan struct{}

	// The fields below are guarded by the buffer's mutex.

	// lastBackfillSequenceNumber is the sequenceNumber of the last batch of
	// the backfill. Live batches have later ones.
	lastBackfillSequenceNumber uint64
	// nextBackfillElement is the oldest backfill batch that wasn't sent on
	// this stream, nil when all were.
	nextBackfillElement *list.Element
	// nextLiveElement is the same for the live batches.
	nextLiveElement *list.Element
	// lastBatchNumber is the number of the batch sent last, 0 before the
	// first.
	lastBatchNumber uint64
	// backfillBatchNumber is the number of the backfill batch whose
	// acknowledgement is awaited, 0 when there is none.
	backfillBatchNumber uint64
	// unacknowledgedBatches are the batches whose acknowledgements are
	// awaited, by number. All of them are in the buffer, whose limits bound
	// them.
	unacknowledgedBatches map[uint64]*list.Element
}

// openStream makes a new stream the buffer's only one, with every batch in
// the buffer still to be sent on it, and returns it with the number of those
// batches. A stream that was open is replaced: its endSignal is closed, and
// the batches it left unacknowledged count as unsent. Close the new one with
// closeStream.
func (buffer *MetricBuffer) openStream() (stream *metricStream, backlogCount int) {
	stream = &metricStream{
		buffer: buffer, endSignal: make(chan struct{}), wakeSignal: make(chan struct{}, 1),
		unacknowledgedBatches: make(map[uint64]*list.Element),
	}
	buffer.mutex.Lock()
	replacedStream := buffer.detachStream()
	stream.lastBackfillSequenceNumber = buffer.lastSequenceNumber
	stream.nextBackfillElement = buffer.batches.Front()
	buffer.stream = stream
	backlogCount = buffer.batches.Len()
	buffer.mutex.Unlock()

	if replacedStream != nil {
		close(replacedStream.endSignal)
	}
	return stream, backlogCount
}

// closeStream ends stream, whose unacknowledged batches count as unsent from
// then on. It does nothing if a newer stream has already replaced it.
func (buffer *MetricBuffer) closeStream(stream *metricStream) {
	buffer.mutex.Lock()
	isOpen := buffer.stream == stream
	if isOpen {
		buffer.detachStream()
	}
	buffer.mutex.Unlock()

	if isOpen {
		close(stream.endSignal)
	}
}

// detachStream leaves the buffer without an open stream and returns the one
// it had, nil for none. The caller holds the mutex, and closes the stream's
// endSignal once it has released it.
func (buffer *MetricBuffer) detachStream() *metricStream {
	detachedStream := buffer.stream
	if detachedStream != nil {
		for _, element := range detachedStream.unacknowledgedBatches {
			batchIn(element).batchNumber = 0
		}
	}
	buffer.stream = nil
	return detachedStream
}

// wake has the stream's sender look for a batch again. It never blocks: one
// waiting wake-up is enough for any number of changes.
func (stream *metricStream) wake() {
	select {
	case stream.wakeSignal <- struct{}{}:
	default:
	}
}

// next returns the message to send next, and counts its batch as awaiting
// its acknowledgement. It returns nil when there is nothing to send now; a
// value in wakeSignal says when to ask again. Batches over the limits are
// dropped first.
func (stream *metricStream) next() *agentprotocol.MetricBatch {
	buffer := stream.buffer
	buffer.mutex.Lock()
	if buffer.stream != stream {
		buffer.mutex.Unlock()
		return nil
	}
	lines := buffer.applyLimits(buffer.now())
	batch := stream.takeNextBatch()
	batchNumber := stream.lastBatchNumber
	buffer.mutex.Unlock()

	repeatedevent.WriteLines(buffer.logger, lines)
	if batch == nil {
		return nil
	}
	return batch.message(batchNumber)
}

// takeNextBatch picks the batch to send next and gives it the stream's next
// number, or returns nil. The caller holds the buffer's mutex.
func (stream *metricStream) takeNextBatch() *storedBatch {
	var element *list.Element
	switch {
	case stream.nextLiveElement != nil:
		element = stream.nextLiveElement
		stream.nextLiveElement = element.Next()
	case stream.nextBackfillElement != nil && stream.backfillBatchNumber == 0:
		element = stream.nextBackfillElement
		stream.nextBackfillElement = stream.backfillAfter(element)
		stream.backfillBatchNumber = stream.lastBatchNumber + 1
	default:
		return nil
	}
	stream.lastBatchNumber++
	batch := batchIn(element)
	batch.batchNumber = stream.lastBatchNumber
	stream.unacknowledgedBatches[batch.batchNumber] = element
	return batch
}

// backfillAfter returns the backfill batch added after element's, a backfill
// batch too, or nil if element's is the last. The caller holds the buffer's
// mutex.
func (stream *metricStream) backfillAfter(element *list.Element) *list.Element {
	following := element.Next()
	if following == nil || batchIn(following).sequenceNumber > stream.lastBackfillSequenceNumber {
		return nil
	}
	return following
}

// forget drops every trace of a batch that is about to leave the buffer. The
// caller holds the buffer's mutex.
func (stream *metricStream) forget(element *list.Element) {
	if stream.nextLiveElement == element {
		stream.nextLiveElement = element.Next()
	}
	if stream.nextBackfillElement == element {
		stream.nextBackfillElement = stream.backfillAfter(element)
	}
	stream.stopAwaiting(batchIn(element))
}

// stopAwaiting ends the wait for batch's acknowledgement, if there is one.
// The caller holds the buffer's mutex.
func (stream *metricStream) stopAwaiting(batch *storedBatch) {
	if batch.batchNumber == 0 {
		return
	}
	delete(stream.unacknowledgedBatches, batch.batchNumber)
	if stream.backfillBatchNumber == batch.batchNumber {
		stream.backfillBatchNumber = 0
	}
	batch.batchNumber = 0
}

// acknowledge acts on the hub's answer to a batch. An accepted or rejected
// batch leaves the buffer. One with any other result stays, and is sent
// again on the next stream: a newer hub may have a result this agent doesn't
// know. An acknowledgement of a number that isn't awaited, because it was
// never sent, was already answered, or is of a batch dropped since, is
// ignored.
func (stream *metricStream) acknowledge(acknowledgement *agentprotocol.BatchAcknowledgement) {
	buffer := stream.buffer
	buffer.mutex.Lock()
	element, isAwaited := stream.unacknowledgedBatches[acknowledgement.GetBatchNumber()]
	if buffer.stream != stream || !isAwaited {
		buffer.mutex.Unlock()
		return
	}
	var lines []repeatedevent.Line
	isFirstUnknownResult := false
	switch acknowledgement.GetResult() {
	case agentprotocol.BatchResult_BATCH_RESULT_ACCEPTED:
		buffer.remove(element)
		lines = buffer.rejections.Record(0, buffer.now())
	case agentprotocol.BatchResult_BATCH_RESULT_REJECTED:
		buffer.remove(element)
		lines = buffer.rejections.Record(1, buffer.now())
	default:
		stream.stopAwaiting(batchIn(element))
		isFirstUnknownResult = !buffer.unknownResultLogged
		buffer.unknownResultLogged = true
	}
	buffer.mutex.Unlock()

	repeatedevent.WriteLines(buffer.logger, lines)
	if isFirstUnknownResult {
		buffer.logger.Warn("the hub acknowledged a metric batch with a result this agent doesn't know; keeping such batches for the next stream",
			"result", int32(acknowledgement.GetResult()))
	}
	// The next backfill batch may have been waiting for this.
	stream.wake()
}

// sendTo sends the stream's batches to the hub until the stream ends, and
// returns nil then, or the error of a send that failed.
func (stream *metricStream) sendTo(hub grpc.BidiStreamingServer[agentprotocol.BatchAcknowledgement, agentprotocol.MetricBatch]) error {
	for {
		batch := stream.next()
		if batch == nil {
			select {
			case <-stream.wakeSignal:
				continue
			case <-stream.endSignal:
				return nil
			}
		}
		if sendError := hub.Send(batch); sendError != nil {
			return fmt.Errorf("sending a metric batch: %w", sendError)
		}
	}
}

// receiveFrom acts on the hub's acknowledgements until none can arrive any
// more, and returns why: an error wrapping io.EOF when the hub has closed its
// side.
func (stream *metricStream) receiveFrom(hub grpc.BidiStreamingServer[agentprotocol.BatchAcknowledgement, agentprotocol.MetricBatch]) error {
	for {
		acknowledgement, receiveError := hub.Recv()
		if receiveError != nil {
			return fmt.Errorf("receiving an acknowledgement: %w", receiveError)
		}
		stream.acknowledge(acknowledgement)
	}
}

// streamEndCause is the fixed code, in the log, of why a metric stream
// ended.
type streamEndCause string

const (
	// streamReplaced: the hub opened a newer stream.
	streamReplaced streamEndCause = "replacedByNewerStream"
	// streamAgentStopped: the agent is stopping.
	streamAgentStopped streamEndCause = "agentStopped"
	// streamEndedByHub: the hub closed its side, so it will acknowledge
	// nothing more.
	streamEndedByHub streamEndCause = "endedByHub"
	// streamFailed: the hub cancelled the call, or the connection dropped.
	streamFailed streamEndCause = "cancelledOrDisconnected"
)

// StreamMetrics sends the hub what the metric buffer holds and everything
// added to it, and takes batches out as the hub acknowledges them, until the
// hub ends the call, opens a newer one (Aborted), or the agent stops
// (Unavailable).
//
// Sending and receiving have a goroutine each, because gRPC interrupts
// neither until the handler has returned, and a hub that reads nothing
// blocks the sender. So the handler never waits for them; Serve does.
func (server *Server) StreamMetrics(hub grpc.BidiStreamingServer[agentprotocol.BatchAcknowledgement, agentprotocol.MetricBatch]) error {
	stream, backlogCount := server.metricBuffer.openStream()
	defer server.metricBuffer.closeStream(stream)
	server.logger.Info("metric stream opened", "backlogBatches", backlogCount)

	// Room for both, so that neither goroutine waits for a handler that has
	// returned.
	streamErrors := make(chan error, 2)
	server.streamWorkers.Go(func() { streamErrors <- stream.receiveFrom(hub) })
	server.streamWorkers.Go(func() {
		if sendError := stream.sendTo(hub); sendError != nil {
			streamErrors <- sendError
		}
	})

	select {
	case <-stream.endSignal:
		server.logger.Info("metric stream ended", "cause", streamReplaced)
		return status.Error(codes.Aborted, "the hub opened a newer metric stream")
	case <-server.stopSignal:
		server.logger.Info("metric stream ended", "cause", streamAgentStopped)
		return status.Error(codes.Unavailable, "the agent is stopping")
	case streamError := <-streamErrors:
		if errors.Is(streamError, io.EOF) {
			server.logger.Info("metric stream ended", "cause", streamEndedByHub)
			return nil
		}
		server.logger.Info("metric stream ended", "cause", streamFailed, "error", streamError)
		// gRPC has already ended the call with the failure's own status, so
		// this one only says that the handler failed.
		return status.Error(codes.Unavailable, "the metric stream failed")
	}
}
