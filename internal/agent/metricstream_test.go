package agent

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/metrics-collection; AC numbers refer to it.

const (
	acceptedResult = agentprotocol.BatchResult_BATCH_RESULT_ACCEPTED
	rejectedResult = agentprotocol.BatchResult_BATCH_RESULT_REJECTED
	// resultOfANewerHub is a result this agent doesn't know.
	resultOfANewerHub = agentprotocol.BatchResult(3)
)

// metricHubStream is the hub's side of a metric stream.
type metricHubStream = grpc.BidiStreamingClient[agentprotocol.BatchAcknowledgement, agentprotocol.MetricBatch]

// metricAgent is an enrolled agent serving its buffer's metrics, with an
// injected clock, and the hub it is pinned to.
type metricAgent struct {
	runningServer
	hub    testHub
	clock  *testClock
	buffer *MetricBuffer
	output *synchronizedBuffer
}

// newMetricServer returns an enrolled agent's server on buffer and clock.
func newMetricServer(test *testing.T, hub testHub, buffer *MetricBuffer, clock *testClock) *Server {
	test.Helper()
	server, serverError := NewServer(
		enrolledState(test, hub.pin), test.TempDir(), testMachineDetails(), neverLimited(), buffer, idleUpdater(), noModules(test), func() {}, clock.now,
		buffer.logger)
	if serverError != nil {
		test.Fatal(serverError)
	}
	return server
}

// startMetricAgent serves an enrolled agent until the test ends.
func startMetricAgent(test *testing.T) metricAgent {
	test.Helper()
	clock := newTestClock()
	buffer, output := newTestBuffer(clock)
	hub := newTestHub(test)
	return metricAgent{
		runningServer: serveUntilTestEnds(test, newMetricServer(test, hub, buffer, clock)),
		hub:           hub, clock: clock, buffer: buffer, output: output,
	}
}

// collect adds a collection of two series taken now to the buffer, then
// moves the clock on to the next. It returns the collection.
func (agent metricAgent) collect() []*agentprotocol.MetricSample {
	collection := typicalCollection(2, agent.clock.now())
	agent.buffer.Add(collection)
	agent.clock.advance(collectionInterval)
	return collection
}

// dial returns a client for the agent as the hub, with the real TLS policy
// and dial options, and what closes its connection. Its flow-control windows
// are gRPC's smallest and fixed, so how much the agent can send to a hub that
// reads nothing is too.
func (agent metricAgent) dial(test *testing.T) (agentprotocol.AgentClient, func()) {
	test.Helper()
	const windowBytes = 64 * 1024
	dialOptions := append(agentprotocol.HubDialOptions(),
		grpc.WithTransportCredentials(credentials.NewTLS(hubTLSConfig(test, agent.hub.presented(), nil))),
		grpc.WithInitialWindowSize(windowBytes), grpc.WithInitialConnWindowSize(windowBytes))
	connection, dialError := grpc.NewClient(agent.address, dialOptions...)
	if dialError != nil {
		test.Fatal(dialError)
	}
	return agentprotocol.NewAgentClient(connection), func() {
		if closeError := connection.Close(); closeError != nil {
			test.Errorf("closing the connection to the agent: %v", closeError)
		}
	}
}

// openMetricStream opens a metric stream that lasts at most testTimeout, so
// a batch that never arrives fails the test.
func openMetricStream(test *testing.T, client agentprotocol.AgentClient) metricHubStream {
	test.Helper()
	streamContext, endStream := context.WithTimeout(context.Background(), testTimeout)
	test.Cleanup(endStream)
	stream, openError := client.StreamMetrics(streamContext)
	if openError != nil {
		test.Fatal(openError)
	}
	return stream
}

// receiveBatch returns the next batch on stream, checked to be numbered
// wantNumber and to hold exactly wantSamples.
func receiveBatch(test *testing.T, stream metricHubStream, wantNumber uint64, wantSamples []*agentprotocol.MetricSample) {
	test.Helper()
	batch, receiveError := stream.Recv()
	if receiveError != nil {
		test.Fatalf("receiving batch %d: %v", wantNumber, receiveError)
	}
	if want := (&agentprotocol.MetricBatch{BatchNumber: wantNumber, Samples: wantSamples}); !proto.Equal(batch, want) {
		test.Fatalf("received %v, want %v", batch, want)
	}
}

// acknowledge has the hub answer batch batchNumber with result.
func acknowledge(test *testing.T, stream metricHubStream, batchNumber uint64, result agentprotocol.BatchResult) {
	test.Helper()
	if sendError := stream.Send(&agentprotocol.BatchAcknowledgement{BatchNumber: batchNumber, Result: result}); sendError != nil {
		test.Fatalf("acknowledging batch %d: %v", batchNumber, sendError)
	}
}

// waitUntil waits until isReached holds, and fails the test with what it
// waited for if it never does.
func waitUntil(test *testing.T, awaited string, isReached func() bool) {
	test.Helper()
	deadline := time.Now().Add(testTimeout)
	for !isReached() {
		if time.Now().After(deadline) {
			test.Fatalf("never happened: %s", awaited)
		}
		time.Sleep(time.Millisecond)
	}
}

// batchCount returns how many batches buffer holds.
func batchCount(buffer *MetricBuffer) int {
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	return buffer.batches.Len()
}

// sentCount returns how many batches were picked to be sent on the buffer's
// open stream, 0 without one.
func sentCount(buffer *MetricBuffer) uint64 {
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	if buffer.stream == nil {
		return 0
	}
	return buffer.stream.lastBatchNumber
}

// AC-12: hub and agent over the real mTLS, with the agent's clock injected.
// Samples stream; the connection is cut, leaving one batch received but
// unacknowledged, and stays down for an hour of collections; after the hub
// reconnects every sample from that batch on arrives, oldest first. Live
// batches added meanwhile arrive at once, before the rest of the backfill.
func TestSamplesOfAnOutageArriveAfterReconnecting(test *testing.T) {
	agent := startMetricAgent(test)
	firstCollection := agent.collect()
	client, cutConnection := agent.dial(test)
	stream := openMetricStream(test, client)
	receiveBatch(test, stream, 1, firstCollection)
	acknowledge(test, stream, 1, acceptedResult)
	for batchNumber := uint64(2); batchNumber <= 4; batchNumber++ {
		receiveBatch(test, stream, batchNumber, agent.collect())
		acknowledge(test, stream, batchNumber, acceptedResult)
	}
	waitUntil(test, "acknowledged batches leave the buffer", func() bool { return batchCount(agent.buffer) == 0 })

	unacknowledgedCollection := agent.collect()
	receiveBatch(test, stream, 5, unacknowledgedCollection)
	cutConnection()
	const collectionsPerHour = 60 * 60 / 15
	backlog := make([][]*agentprotocol.MetricSample, 0, 1+collectionsPerHour)
	backlog = append(backlog, unacknowledgedCollection)
	for range collectionsPerHour {
		backlog = append(backlog, agent.collect())
	}

	client, closeConnection := agent.dial(test)
	defer closeConnection()
	stream = openMetricStream(test, client)
	batchNumber := uint64(0)
	for backlogIndex, collection := range backlog {
		batchNumber++
		backfillNumber := batchNumber
		receiveBatch(test, stream, backfillNumber, collection)
		if backlogIndex%10 == 0 {
			// The backfill batch isn't acknowledged yet, so what arrives next
			// was sent without waiting for it.
			live := agent.collect()
			batchNumber++
			receiveBatch(test, stream, batchNumber, live)
			acknowledge(test, stream, batchNumber, acceptedResult)
		}
		acknowledge(test, stream, backfillNumber, acceptedResult)
	}
	waitUntil(test, "the buffer is empty once everything was acknowledged", func() bool { return batchCount(agent.buffer) == 0 })
	wantEstimateRight(test, agent.buffer)

	var backlogs []int
	for _, line := range logLines(test, agent.output) {
		if line.Message == "metric stream opened" && line.Level == "INFO" && line.BacklogBatches != nil {
			backlogs = append(backlogs, *line.BacklogBatches)
		}
	}
	if len(backlogs) != 2 || backlogs[0] != 1 || backlogs[1] != len(backlog) {
		test.Errorf("backlogs logged at opening: %v, want 1 and %d", backlogs, len(backlog))
	}
}

// wantNext checks that the stream sends the batch collected at wantTime
// next, numbered wantNumber.
func wantNext(test *testing.T, stream *metricStream, wantNumber uint64, wantTime time.Time) {
	test.Helper()
	batch := stream.next()
	if batch == nil {
		test.Fatalf("there is nothing to send, want the batch of %v", wantTime)
	}
	sentTime := batch.GetSamples()[0].GetTimestampUnixMilliseconds()
	if batch.GetBatchNumber() != wantNumber || sentTime != wantTime.UnixMilli() {
		test.Fatalf("batch %d of %v is next, want %d of %v", batch.GetBatchNumber(), time.UnixMilli(sentTime).UTC(), wantNumber, wantTime)
	}
}

// wantNothingNext checks that the stream has nothing to send now.
func wantNothingNext(test *testing.T, stream *metricStream) {
	test.Helper()
	if batch := stream.next(); batch != nil {
		test.Fatalf("batch %d is next, want nothing to send", batch.GetBatchNumber())
	}
}

// answer hands the stream the hub's answer to a batch.
func answer(stream *metricStream, batchNumber uint64, result agentprotocol.BatchResult) {
	stream.acknowledge(&agentprotocol.BatchAcknowledgement{BatchNumber: batchNumber, Result: result})
}

// collectTimes adds collectionCount collections of one series to the buffer,
// a collection interval apart, and returns their times.
func collectTimes(buffer *MetricBuffer, clock *testClock, collectionCount int) []time.Time {
	times := make([]time.Time, 0, collectionCount)
	for range collectionCount {
		times = append(times, clock.now())
		buffer.Add(typicalCollection(1, clock.now()))
		clock.advance(collectionInterval)
	}
	return times
}

// wantBuffered checks that the buffer holds the batches of these times, in
// this order.
func wantBuffered(test *testing.T, buffer *MetricBuffer, want ...time.Time) {
	test.Helper()
	times := bufferedTimes(buffer)
	isSame := len(times) == len(want)
	for timeIndex := 0; isSame && timeIndex < len(want); timeIndex++ {
		isSame = times[timeIndex] == want[timeIndex].UnixMilli()
	}
	if !isSame {
		test.Errorf("the buffer holds the batches of %v, want %v", times, want)
	}
	wantEstimateRight(test, buffer)
}

// AC-11: live batches go out at once, all of them, while only one backfill
// batch at a time awaits its acknowledgement, oldest first. A batch leaves
// the buffer when acknowledged, accepted or rejected, wherever in the buffer
// it is. What wasn't acknowledged is sent again on the next stream, oldest
// first and numbered from 1.
func TestLiveBatchesGoBeforeTheBackfill(test *testing.T) {
	clock := newTestClock()
	buffer, _ := newTestBuffer(clock)
	backfill := collectTimes(buffer, clock, 3)
	stream, _ := buffer.openStream()
	wantNext(test, stream, 1, backfill[0])
	wantNothingNext(test, stream)

	live := collectTimes(buffer, clock, 3)
	wantNext(test, stream, 2, live[0])
	wantNext(test, stream, 3, live[1])
	wantNext(test, stream, 4, live[2])
	wantNothingNext(test, stream)

	answer(stream, 3, acceptedResult)
	wantNothingNext(test, stream) // it was live, so the backfill still waits
	wantBuffered(test, buffer, backfill[0], backfill[1], backfill[2], live[0], live[2])
	answer(stream, 1, rejectedResult)
	wantBuffered(test, buffer, backfill[1], backfill[2], live[0], live[2])
	wantNext(test, stream, 5, backfill[1])
	answer(stream, 5, acceptedResult)
	wantNext(test, stream, 6, backfill[2])
	answer(stream, 6, acceptedResult)
	wantNothingNext(test, stream)
	wantBuffered(test, buffer, live[0], live[2])

	buffer.closeStream(stream)
	answer(stream, 2, acceptedResult)
	wantNothingNext(test, stream)
	wantBuffered(test, buffer, live[0], live[2])
	stream, backlogCount := buffer.openStream()
	if backlogCount != 2 {
		test.Errorf("%d batches wait for the next stream, want 2", backlogCount)
	}
	wantNext(test, stream, 1, live[0])
	answer(stream, 1, acceptedResult)
	wantNext(test, stream, 2, live[2])
	answer(stream, 2, acceptedResult)
	wantBuffered(test, buffer)
}

// AC-10, AC-11 (settled: one buffer): the limits hold while a stream is open
// too, also for batches already sent. A dropped batch isn't sent, its late
// acknowledgement is ignored, and a backfill batch that was awaiting one
// makes way for the next.
func TestLimitsDropBatchesUnderAnOpenStream(test *testing.T) {
	clock := newTestClock()
	buffer, _ := newTestBuffer(clock)
	backfill := collectTimes(buffer, clock, 4)
	stream, _ := buffer.openStream()
	live := collectTimes(buffer, clock, 3)
	wantNext(test, stream, 1, live[0])
	wantNext(test, stream, 2, live[1])
	wantNext(test, stream, 3, live[2])
	wantNext(test, stream, 4, backfill[0])

	// The batch in flight and the one that would be next are too old.
	clock.advance(backfill[2].Add(maximumMetricAge).Sub(clock.now()))
	wantNext(test, stream, 5, backfill[2])
	wantBuffered(test, buffer, backfill[2], backfill[3], live[0], live[1], live[2])
	answer(stream, 4, acceptedResult)
	wantNothingNext(test, stream)
	wantBuffered(test, buffer, backfill[2], backfill[3], live[0], live[1], live[2])

	// Now the rest of the backfill, what was sent, and the first of two live
	// batches that weren't.
	unsentTimes := collectTimes(buffer, clock, 2)
	clock.advance(unsentTimes[1].Add(maximumMetricAge).Sub(clock.now()))
	wantNext(test, stream, 6, unsentTimes[1])
	wantNothingNext(test, stream)
	for batchNumber := range uint64(6) {
		answer(stream, batchNumber, acceptedResult)
	}
	wantBuffered(test, buffer, unsentTimes[1])
	answer(stream, 6, acceptedResult)
	wantBuffered(test, buffer)
	if len(stream.unacknowledgedBatches) != 0 {
		test.Errorf("%d acknowledgements are still awaited, want none", len(stream.unacknowledgedBatches))
	}
}

// AC-11: a batch's number means nothing on the next stream. Dropping a batch
// that the last stream sent as 1 leaves alone what this one sent as 1.
func TestBatchNumbersDoNotOutliveTheirStream(test *testing.T) {
	clock := newTestClock()
	buffer, _ := newTestBuffer(clock)
	backfill := collectTimes(buffer, clock, 1)
	stream, _ := buffer.openStream()
	wantNext(test, stream, 1, backfill[0])

	stream, _ = buffer.openStream()
	live := collectTimes(buffer, clock, 1)
	wantNext(test, stream, 1, live[0])
	clock.advance(live[0].Add(maximumMetricAge).Sub(clock.now()))
	wantNothingNext(test, stream) // the backfill batch is too old by now
	wantBuffered(test, buffer, live[0])
	answer(stream, 1, acceptedResult)
	wantBuffered(test, buffer)
}

// AC-11 (settled: acknowledgements): one for a number that isn't awaited
// changes nothing. A result this agent doesn't know keeps the batch for the
// next stream, holds up nothing on this one, and is logged once, not per
// batch or stream.
func TestSenselessAcknowledgementsChangeNothing(test *testing.T) {
	clock := newTestClock()
	buffer, output := newTestBuffer(clock)
	times := collectTimes(buffer, clock, 3)
	stream, _ := buffer.openStream()
	wantNext(test, stream, 1, times[0])
	for _, batchNumber := range []uint64{0, 2, math.MaxUint64} {
		answer(stream, batchNumber, acceptedResult)
		answer(stream, batchNumber, rejectedResult)
		answer(stream, batchNumber, resultOfANewerHub)
	}
	wantBuffered(test, buffer, times...)
	wantNothingNext(test, stream)

	answer(stream, 1, resultOfANewerHub)
	answer(stream, 1, acceptedResult) // no longer awaited
	wantBuffered(test, buffer, times...)
	wantNext(test, stream, 2, times[1])
	answer(stream, 2, acceptedResult)
	answer(stream, 2, acceptedResult)
	wantNext(test, stream, 3, times[2])
	answer(stream, 3, agentprotocol.BatchResult_BATCH_RESULT_UNSPECIFIED)
	wantNothingNext(test, stream)
	wantBuffered(test, buffer, times[0], times[2])

	stream, _ = buffer.openStream()
	wantNext(test, stream, 1, times[0])
	answer(stream, 1, resultOfANewerHub)
	lines := logLines(test, output)
	if len(lines) != 1 || lines[0].Level != "WARN" || lines[0].Result != int(resultOfANewerHub) {
		test.Errorf("want one warning with the unknown result: %s", output.String())
	}
}

// AC-11 (settled: logging): rejections are logged like drops, as a warning
// when they start, at most once a minute after, and once when they have
// stopped, also if the hub is gone by then.
func TestRejectionsAreLoggedAtMostOnceAMinute(test *testing.T) {
	clock := newTestClock()
	buffer, output := newTestBuffer(clock)
	stream, _ := buffer.openStream()
	for batchNumber := uint64(1); batchNumber <= 5; batchNumber++ {
		wantNext(test, stream, batchNumber, collectTimes(buffer, clock, 1)[0])
		answer(stream, batchNumber, rejectedResult)
	}
	wantBuffered(test, buffer)
	start := loggedLine{Level: "WARN", Message: "the hub is rejecting metric batches", Batches: 1}
	count := loggedLine{Level: "WARN", Message: "the hub is still rejecting metric batches", Batches: 4}
	wantLogged(test, output, start, count)
	buffer.closeStream(stream)
	collectTimes(buffer, clock, 4)
	wantLogged(test, output, start, count)
	collectTimes(buffer, clock, 1)
	wantLogged(test, output, start, count, loggedLine{Level: "INFO", Message: "the hub is no longer rejecting metric batches", Batches: 5})
}

// AC-10, AC-11 (settled: no acknowledgements): a hub that reads everything
// and acknowledges nothing costs no more than the limits allow.
func TestHubThatNeverAcknowledgesIsBounded(test *testing.T) {
	const collectionsPerDay = 24 * 60 * 60 / 15
	clock := newTestClock()
	buffer, _ := newTestBuffer(clock)
	stream, _ := buffer.openStream()
	for range collectionsPerDay + 100 {
		collected := collectTimes(buffer, clock, 1)
		wantNext(test, stream, sentCount(buffer)+1, collected[0])
	}
	if bufferedCount, awaitedCount := batchCount(buffer), len(stream.unacknowledgedBatches); bufferedCount > collectionsPerDay+1 || awaitedCount != bufferedCount {
		test.Errorf("%d batches are kept and %d awaited, want a day of them at most, and the same ones", bufferedCount, awaitedCount)
	}
	wantEstimateRight(test, buffer)
}

// blockSender opens a stream that the hub doesn't read, and adds batches
// until the agent's sender is blocked on it: the first is larger than the
// flow-control window, so once the sender has gone on to a second one, that
// send can't return.
func (agent metricAgent) blockSender(test *testing.T, client agentprotocol.AgentClient) metricHubStream {
	test.Helper()
	agent.buffer.mutex.Lock()
	previousStream := agent.buffer.stream
	agent.buffer.mutex.Unlock()
	stream := openMetricStream(test, client)
	waitUntil(test, "the agent serves the new stream", func() bool {
		agent.buffer.mutex.Lock()
		defer agent.buffer.mutex.Unlock()
		return agent.buffer.stream != previousStream && agent.buffer.stream != nil
	})
	for range 2 {
		agent.buffer.Add(largestCollection(300, 0, agent.clock.now()))
		agent.clock.advance(collectionInterval)
	}
	waitUntil(test, "the agent goes on to a second batch", func() bool { return sentCount(agent.buffer) >= 2 })
	return stream
}

// wantStreamEnd reads stream to its end and checks the status the agent
// ended it with.
func wantStreamEnd(test *testing.T, stream metricHubStream, wantCode codes.Code, wantMessage string) {
	test.Helper()
	for {
		_, receiveError := stream.Recv()
		if receiveError == nil {
			continue
		}
		if status.Code(receiveError) != wantCode || status.Convert(receiveError).Message() != wantMessage {
			test.Errorf("the stream ended with %v, want %v: %s", receiveError, wantCode, wantMessage)
		}
		return
	}
}

// AC-11 (settled: the newest stream wins): a second stream ends the first
// and is sent what the first left unacknowledged, even while the agent is
// blocked sending on the first to a hub that doesn't read.
func TestNewestStreamWinsWhileTheFirstIsBlocked(test *testing.T) {
	agent := startMetricAgent(test)
	client, closeConnection := agent.dial(test)
	defer closeConnection()
	firstStream := agent.blockSender(test, client)

	secondStream := openMetricStream(test, client)
	for batchNumber := uint64(1); batchNumber <= 2; batchNumber++ {
		batch, receiveError := secondStream.Recv()
		if receiveError != nil {
			test.Fatal(receiveError)
		}
		if batch.GetBatchNumber() != batchNumber || len(batch.GetSamples()) != 300 {
			test.Errorf("batch %d with %d samples, want %d with 300", batch.GetBatchNumber(), len(batch.GetSamples()), batchNumber)
		}
		acknowledge(test, secondStream, batchNumber, acceptedResult)
	}
	waitUntil(test, "the buffer is empty", func() bool { return batchCount(agent.buffer) == 0 })
	wantStreamEnd(test, firstStream, codes.Aborted, "the hub opened a newer metric stream")

	// The first stream's end hasn't disturbed the second.
	receiveBatch(test, secondStream, 3, agent.collect())
}

// AC-11: a hub that keeps opening streams and reads none can't make the
// agent hold what it sent on ever more of them: past the limit on calls per
// connection, the next one has to wait.
func TestUnreadStreamsAreBounded(test *testing.T) {
	agent := startMetricAgent(test)
	client, closeConnection := agent.dial(test)
	defer closeConnection()
	for range maximumConcurrentCalls {
		agent.blockSender(test, client)
	}
	// Green whatever the machine's load: with the limit the call can't begin.
	shortContext, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, openError := client.StreamMetrics(shortContext); status.Code(openError) != codes.DeadlineExceeded {
		test.Errorf("one more stream: error %v, want it to wait (DeadlineExceeded)", openError)
	}
}

// AC-11: the hub can end a stream by closing its side, which loses nothing:
// the next stream is sent what it left.
func TestHubEndsTheStream(test *testing.T) {
	agent := startMetricAgent(test)
	client, closeConnection := agent.dial(test)
	defer closeConnection()
	stream := openMetricStream(test, client)
	collection := agent.collect()
	receiveBatch(test, stream, 1, collection)
	if closeError := stream.CloseSend(); closeError != nil {
		test.Fatal(closeError)
	}
	if _, receiveError := stream.Recv(); !errors.Is(receiveError, io.EOF) {
		test.Errorf("the stream ended with %v, want io.EOF", receiveError)
	}
	receiveBatch(test, openMetricStream(test, client), 1, collection)
}

// AC-11 (settled: stopping): stopping the agent ends an open stream at once,
// with the agent's own status, where a stop that waited out the grace would
// cut the connection. Serve returns only once the stream's goroutines have
// ended.
func TestStoppingEndsTheStreamAtOnce(test *testing.T) {
	hub := newTestHub(test)
	clock := newTestClock()
	buffer, output := newTestBuffer(clock)
	server := newMetricServer(test, hub, buffer, clock)
	listener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if listenError != nil {
		test.Fatal(listenError)
	}
	serveContext, stopServing := context.WithCancel(context.Background())
	defer stopServing()
	served := make(chan error, 1)
	go func() { served <- server.Serve(serveContext, listener) }()
	client := dialAgent(test, listener.Addr().String(), hubTLSConfig(test, hub.presented(), nil), agentprotocol.HubDialOptions()...)
	stream := openMetricStream(test, client)
	waitUntil(test, "the stream is open", func() bool { return len(logLines(test, output)) == 1 })

	stopServing()
	wantStreamEnd(test, stream, codes.Unavailable, "the agent is stopping")
	if serveError := <-served; serveError != nil {
		test.Errorf("Serve: %v", serveError)
	}
	wantNoOpenStream(test, server, output, streamAgentStopped)
}

// wantNoOpenStream checks, after Serve has returned, that the server's one
// stream ended for wantCause and that nothing of it is left.
func wantNoOpenStream(test *testing.T, server *Server, output *synchronizedBuffer, wantCause streamEndCause) {
	test.Helper()
	server.streamWorkers.Wait()
	if server.metricBuffer.stream != nil {
		test.Error("the buffer still has an open stream")
	}
	lines := logLines(test, output)
	if len(lines) != 2 || lines[1].Level != "INFO" || lines[1].Message != "metric stream ended" || lines[1].Cause != string(wantCause) {
		test.Errorf("want the stream's opening and, at INFO, its end for %q logged: %s", wantCause, output.String())
	}
}

// AC-11 (settled: stopping): when the listener fails, Serve returns the
// error, and no stream outlives it.
func TestFailedListenerEndsTheStream(test *testing.T) {
	hub := newTestHub(test)
	clock := newTestClock()
	buffer, output := newTestBuffer(clock)
	server := newMetricServer(test, hub, buffer, clock)
	listener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if listenError != nil {
		test.Fatal(listenError)
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(context.Background(), listener) }()
	client := dialAgent(test, listener.Addr().String(), hubTLSConfig(test, hub.presented(), nil), agentprotocol.HubDialOptions()...)
	stream := openMetricStream(test, client)
	waitUntil(test, "the stream is open", func() bool { return len(logLines(test, output)) == 1 })

	if closeError := listener.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	if serveError := <-served; !errors.Is(serveError, net.ErrClosed) {
		test.Errorf("Serve: %v, want the listener's error", serveError)
	}
	wantStreamEnd(test, stream, codes.Unavailable, "the agent is stopping")
	wantNoOpenStream(test, server, output, streamAgentStopped)
}

// AC-11: the run command's agent serves metric streams from its buffer. The
// buffer is empty here, except on Windows, which has no host root: there it holds
// the machine's own metrics. So what shows it is that a second stream ends the
// first.
func TestRunServesMetricStreams(test *testing.T) {
	hub := newTestHub(test)
	stateDirectory := test.TempDir()
	if saveError := SaveState(stateDirectory, enrolledState(test, hub.pin)); saveError != nil {
		test.Fatal(saveError)
	}
	address := startRun(test, stateDirectory)
	client := dialAgent(test, address, hubTLSConfig(test, hub.presented(), nil), agentprotocol.HubDialOptions()...)
	streams := []metricHubStream{openMetricStream(test, client), openMetricStream(test, client)}
	// gRPC may start the two handlers in either order.
	ends := make(chan error, len(streams))
	for _, stream := range streams {
		go func() {
			var receiveError error
			for receiveError == nil {
				_, receiveError = stream.Recv()
			}
			ends <- receiveError
		}()
	}
	if endError := <-ends; status.Code(endError) != codes.Aborted {
		test.Errorf("the replaced stream ended with %v, want Aborted", endError)
	}
	// Closing the hub's side of the stream that has ended does nothing.
	for _, stream := range streams {
		if closeError := stream.CloseSend(); closeError != nil {
			test.Error(closeError)
		}
	}
	if endError := <-ends; !errors.Is(endError, io.EOF) {
		test.Errorf("the other stream ended with %v, want io.EOF once the hub closed its side", endError)
	}
}

// AC-11 (settled: logging): when the hub cancels the call, the log says at
// info that the stream ended, why, and which of the two directions failed.
func TestCancelledStreamIsLogged(test *testing.T) {
	agent := startMetricAgent(test)
	client, closeConnection := agent.dial(test)
	defer closeConnection()
	streamContext, cancelStream := context.WithTimeout(context.Background(), testTimeout)
	defer cancelStream()
	stream, openError := client.StreamMetrics(streamContext)
	if openError != nil {
		test.Fatal(openError)
	}
	receiveBatch(test, stream, 1, agent.collect())

	cancelStream()
	waitUntil(test, "the agent logs the stream's end", func() bool { return len(logLines(test, agent.output)) == 2 })
	// The sender is waiting for a batch, so it's the receiver that fails.
	if end := logLines(test, agent.output)[1]; end.Level != "INFO" || end.Message != "metric stream ended" ||
		end.Cause != string(streamFailed) || !strings.HasPrefix(end.Error, "receiving an acknowledgement: ") {
		test.Errorf("the end is logged as %+v, want INFO, %q and that receiving failed", end, streamFailed)
	}
}

// AC-11: with collections, replaced streams and partial acknowledgements all
// at once, every sample arrives at least once and the buffer ends up empty.
func TestEverySampleArrivesUnderConcurrentUse(test *testing.T) {
	const collectionCount = 300
	agent := startMetricAgent(test)
	client, closeConnection := agent.dial(test)
	defer closeConnection()
	firstCollection := agent.clock.now()
	collectingDone := make(chan struct{})
	go func() {
		defer close(collectingDone)
		for range collectionCount {
			agent.collect()
		}
	}()

	arrivedTimes := make(map[int64]struct{}, collectionCount)
	for range 10 {
		stream := openMetricStream(test, client)
		for batchNumber := uint64(1); batchNumber <= 2; batchNumber++ {
			batch, receiveError := stream.Recv()
			if receiveError != nil {
				test.Fatal(receiveError)
			}
			arrivedTimes[batch.GetSamples()[0].GetTimestampUnixMilliseconds()] = struct{}{}
			if batchNumber == 1 {
				acknowledge(test, stream, batchNumber, acceptedResult)
			}
		}
		// Left open with a batch unacknowledged: the next stream ends it.
	}

	lastStream := openMetricStream(test, client)
	receivingDone := make(chan struct{})
	go func() {
		defer close(receivingDone)
		for {
			batch, receiveError := lastStream.Recv()
			if receiveError != nil {
				return // the agent ended the stream, below
			}
			arrivedTimes[batch.GetSamples()[0].GetTimestampUnixMilliseconds()] = struct{}{}
			if sendError := lastStream.Send(&agentprotocol.BatchAcknowledgement{
				BatchNumber: batch.GetBatchNumber(), Result: acceptedResult,
			}); sendError != nil {
				test.Errorf("acknowledging: %v", sendError)
			}
		}
	}()
	<-collectingDone
	waitUntil(test, "the buffer is empty", func() bool { return batchCount(agent.buffer) == 0 })
	if closeError := lastStream.CloseSend(); closeError != nil {
		test.Error(closeError)
	}
	<-receivingDone
	for collectionIndex := range collectionCount {
		collectedAt := firstCollection.Add(time.Duration(collectionIndex) * collectionInterval)
		if _, hasArrived := arrivedTimes[collectedAt.UnixMilli()]; !hasArrived {
			test.Errorf("collection %d never arrived", collectionIndex)
		}
	}
}
