package agents

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/types/known/emptypb"

	"elohim/internal/hub/history"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/metrics-store; AC numbers refer to it. They run one
// metric stream after another against an agent that does what the test says,
// each in a synctest bubble (metric_helpers_test.go).

const (
	openingMessage     = "opening a metric stream"
	endedMessage       = "the metric stream ended"
	storeFailedMessage = "storing a metric batch failed; the agent will send it again"
)

// loggedStreamEnds counts the streams logged as ended for cause with code.
func (hub streamingHub) loggedStreamEnds(cause streamEndCause, code codes.Code) int {
	count := 0
	for line := range strings.Lines(hub.logs.String()) {
		if strings.Contains(line, `"msg":"`+endedMessage+`"`) && strings.Contains(line, `"cause":"`+string(cause)+`"`) &&
			strings.Contains(line, `"code":"`+code.String()+`"`) {
			count++
		}
	}
	return count
}

// AC-2, AC-3 (settled: acknowledgements): every batch is answered, in the
// order the batches arrived and with whatever number each carried. A rejected
// one is answered as rejected, stored in no part, logged and counted by its
// reason; the batches around it are stored, as the connection's machine's.
// Dropped samples don't reject their batch, and are counted.
func TestBatchesAreStoredOrRejectedAndAnsweredInOrder(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		store := &fakeMetricsStore{drops: history.Drops{RepeatedCount: 2, TooOldCount: 1}}
		samplesByReason := flawedSamples()
		answerOutcome := make(chan error, 1)
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			answerOutcome <- func() error {
				// All sent before the first answer is read.
				numbers := []uint64{0, 9, 9, math.MaxUint64}
				for batchIndex, samples := range [][]*agentprotocol.MetricSample{
					collectionAt(3, time.Now()), append(collectionAt(3, time.Now()), samplesByReason["labelValueForbiddenCharacter"]), {}, collectionAt(4, time.Now()),
				} {
					if sendError := sendBatch(stream, numbers[batchIndex], samples); sendError != nil {
						return sendError
					}
				}
				return errors.Join(receiveAnswer(stream, 0, acceptedResult), receiveAnswer(stream, 9, rejectedResult),
					receiveAnswer(stream, 9, rejectedResult), receiveAnswer(stream, math.MaxUint64, acceptedResult))
			}()
			return untilHubEnds(stream)
		}}
		hub := startStreaming(test, fake, store)
		if answerError := <-answerOutcome; answerError != nil {
			test.Fatal(answerError)
		}
		synctest.Wait()

		writes := store.recordedWrites()
		if len(writes) != 2 || len(writes[0].samples) != 3 || len(writes[1].samples) != 4 {
			test.Fatalf("stored %v, want the first batch and the last", writes)
		}
		for _, write := range writes {
			if write.machineID != testMachineID {
				test.Errorf("a batch is stored as machine %s's, want %s's", write.machineID, testMachineID)
			}
		}
		now := time.Now()
		wantCounts(test, hub.dialer.MetricCounts()[testMachineID],
			map[machines.MetricRejectionReason]machines.MetricCount{
				"labelValueForbiddenCharacter": {Count: 1, LastAt: now}, "emptyBatch": {Count: 1, LastAt: now},
			},
			map[machines.MetricDropReason]machines.MetricCount{"repeated": {Count: 4, LastAt: now}, "tooOld": {Count: 2, LastAt: now}})
		for _, reason := range []string{"labelValueForbiddenCharacter", "emptyBatch"} {
			if !strings.Contains(hub.logs.String(), `"msg":"rejecting metric batches","machine":"`+testMachineID+`","reason":"`+reason+`","batches":1`) {
				test.Errorf("the rejection for %s isn't logged:\n%s", reason, hub.logs.String())
			}
		}
		if strings.Contains(hub.logs.String(), "eth0") {
			test.Errorf("the log holds what the agent sent:\n%s", hub.logs.String())
		}
	})
}

// AC-3 (settled: the acknowledgement goes out after the commit): while a
// batch is being stored nothing is answered and nothing is counted.
func TestBatchIsAnsweredOnlyOnceStored(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		releaseSignal := make(chan struct{})
		store := &fakeMetricsStore{
			beforeWrite: func(context.Context) error { <-releaseSignal; return nil }, drops: history.Drops{TooOldCount: 1},
		}
		var isAnswered atomic.Bool
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			if exchangeError := exchange(stream, 1, collectionAt(2, time.Now()), acceptedResult); exchangeError != nil {
				test.Error(exchangeError)
			}
			isAnswered.Store(true)
			return untilHubEnds(stream)
		}}
		hub := startStreaming(test, fake, store)
		synctest.Wait()
		if isAnswered.Load() || len(hub.dialer.MetricCounts()) != 0 {
			test.Error("a batch that isn't stored yet was answered or counted")
		}
		close(releaseSignal)
		synctest.Wait()
		if !isAnswered.Load() || len(hub.dialer.MetricCounts()) != 1 {
			test.Error("the stored batch wasn't answered and counted")
		}
	})
}

// AC-3 (settled: more than 2,000 samples): such a batch is rejected, which
// the agent still hears, and the hub then closes its side of the stream.
// What the agent sends after it is never looked at. Another stream follows,
// after a wait.
func TestOversizedBatchIsRejectedAndEndsTheStream(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		store := &fakeMetricsStore{}
		startedAt := time.Now()
		streamEnds := make(chan error, 2)
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			streamEnds <- func() error {
				for number, sampleCount := range []int{1, 500_000, 1} {
					if sendError := sendBatch(stream, uint64(number), make([]*agentprotocol.MetricSample, sampleCount)); sendError != nil {
						return sendError
					}
				}
				if answerError := errors.Join(receiveAnswer(stream, 0, rejectedResult), receiveAnswer(stream, 1, rejectedResult)); answerError != nil {
					return answerError
				}
				if _, receiveError := stream.Recv(); !errors.Is(receiveError, io.EOF) {
					return fmt.Errorf("after the oversized batch was rejected: %w, want the hub to close its side", receiveError)
				}
				return nil
			}()
			return nil
		}}
		hub := startStreaming(test, fake, store)
		for range 2 {
			if streamError := <-streamEnds; streamError != nil {
				test.Fatal(streamError)
			}
		}
		if reopenedAfter := time.Since(startedAt); reopenedAfter < time.Second {
			test.Errorf("another stream had ended after %v, want the hub to wait a second before it", reopenedAfter)
		}
		synctest.Wait()
		rejectionCounts := hub.dialer.MetricCounts()[testMachineID].RejectedBatches
		if rejectionCounts["tooManySamples"].Count != 2 || rejectionCounts["namespaceInvalid"].Count != 2 || len(rejectionCounts) != 2 {
			test.Errorf("rejected batches %v, want the first two of both streams", rejectionCounts)
		}
		if endCount := hub.loggedStreamEnds(streamBatchTooLarge, codes.OK); endCount != 2 || len(store.recordedWrites()) != 0 {
			test.Errorf("%d streams ended for their size and %d batches were stored, want 2 and none:\n%s", endCount, len(store.recordedWrites()), hub.logs.String())
		}
	})
}

// AC-3 (settled: a store that can't write): the hub ends the stream without
// answering the batch, logs it, counts nothing, and opens another after a
// wait that doubles from 1 s to 60 s, by up to a fifth shorter. The agent
// sends the batch again each time, until it is stored.
func TestFailedStoreEndsTheStreamUnanswered(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		const failingStreamCount = 9
		writeCount := 0
		store := &fakeMetricsStore{beforeWrite: func(context.Context) error {
			if writeCount++; writeCount <= failingStreamCount {
				return errors.New("the disk is full")
			}
			return nil
		}}
		openings := make(chan time.Time, failingStreamCount+1)
		storedSignal := make(chan struct{})
		sample := collectionAt(1, time.Now())
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			openings <- time.Now()
			if sendError := sendBatch(stream, 1, sample); sendError != nil {
				return sendError
			}
			acknowledgement, receiveError := stream.Recv()
			if receiveError == nil {
				if acknowledgement.GetResult() != acceptedResult {
					test.Errorf("the hub answered %v, want nothing or that the batch is accepted", acknowledgement)
				}
				close(storedSignal)
				return untilHubEnds(stream)
			}
			if !errors.Is(receiveError, io.EOF) {
				test.Errorf("the stream ended with %v, want the hub to close its side", receiveError)
			}
			return nil
		}}
		hub := startStreaming(test, fake, store)
		<-storedSignal
		synctest.Wait()

		previouslyOpenedAt := <-openings
		for _, longestWait := range []time.Duration{
			time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second,
			60 * time.Second, 60 * time.Second, 60 * time.Second,
		} {
			openedAt := <-openings
			shortestWait := max(time.Second, longestWait*8/10)
			if wait := openedAt.Sub(previouslyOpenedAt); wait < shortestWait || wait > longestWait {
				test.Errorf("another stream after %v, want %v to %v", wait, shortestWait, longestWait)
			}
			previouslyOpenedAt = openedAt
		}
		if len(store.recordedWrites()) != 1 || len(hub.dialer.MetricCounts()) != 0 {
			test.Errorf("%d batches stored and counts %v, want one and none", len(store.recordedWrites()), hub.dialer.MetricCounts())
		}
		if failureCount := strings.Count(hub.logs.String(), storeFailedMessage); failureCount != failingStreamCount ||
			hub.loggedStreamEnds(streamStoreFailed, codes.OK) != failingStreamCount {
			test.Errorf("the failed writes are logged %d times, want once a stream, with its end:\n%s", failureCount, hub.logs.String())
		}
	})
}

// AC-2, AC-3 (settled: the wait before reopening): however a stream ends, the
// hub waits before the next, and only one that stayed open for 15 seconds
// starts the wait over. What can't be decoded ends the stream, is logged by
// its code only, and isn't in the counts.
func TestHubWaitsBeforeItReopensAStream(test *testing.T) {
	// undecodable is sent as a batch: a sample whose namespace isn't UTF-8.
	undecodable := &emptypb.Empty{}
	undecodable.ProtoReflect().SetUnknown([]byte{0x12, 0x03, 0x0a, 0x01, 0xff})
	tooLarge := &agentprotocol.MetricBatch{Samples: []*agentprotocol.MetricSample{{Name: strings.Repeat("n", agentprotocol.MaximumMetricBatchBytes)}}}
	for name, testCase := range map[string]struct {
		// endStream ends a stream that has been open for a while.
		endStream func(stream agentMetricStream) error
		wantCode  codes.Code
	}{
		"the agent ends it":            {func(agentMetricStream) error { return nil }, codes.OK},
		"the agent fails it":           {func(agentMetricStream) error { return status.Error(codes.DataLoss, reportSecret) }, codes.DataLoss},
		"undecodable batch":            {func(stream agentMetricStream) error { return stream.SendMsg(undecodable) }, codes.Internal},
		"batch over the message limit": {func(stream agentMetricStream) error { return stream.SendMsg(tooLarge) }, codes.ResourceExhausted},
	} {
		test.Run(name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				openDurations := []time.Duration{0, 0, 15*time.Second - time.Millisecond, 15 * time.Second, 0}
				// The longest wait after each: shorter by up to a fifth, and
				// never under a second.
				longestWaits := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, time.Second, 2 * time.Second}
				openings := make(chan time.Time, len(openDurations)+1)
				streamIndex := -1
				fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
					openings <- time.Now()
					if streamIndex++; streamIndex >= len(openDurations) {
						return untilHubEnds(stream)
					}
					time.Sleep(openDurations[streamIndex])
					return testCase.endStream(stream)
				}}
				hub := startStreaming(test, fake, &fakeMetricsStore{})
				previouslyOpenedAt := <-openings
				for waitIndex, longestWait := range longestWaits {
					openedAt := <-openings
					wait := openedAt.Sub(previouslyOpenedAt) - openDurations[waitIndex]
					if shortestWait := max(time.Second, longestWait*8/10); wait < shortestWait || wait > longestWait {
						test.Errorf("stream %d is followed after %v, want %v to %v", waitIndex+1, wait, shortestWait, longestWait)
					}
					previouslyOpenedAt = openedAt
				}
				if endCount := hub.loggedStreamEnds(streamEndedByAgent, testCase.wantCode); endCount != len(openDurations) {
					test.Errorf("%d ends are logged with %v, want %d:\n%s", endCount, testCase.wantCode, len(openDurations), hub.logs.String())
				}
				if len(hub.dialer.MetricCounts()) != 0 {
					test.Errorf("counts %v, want none", hub.dialer.MetricCounts())
				}
				if strings.Contains(hub.logs.String(), reportSecret) {
					test.Errorf("the log holds the agent's status text:\n%s", hub.logs.String())
				}
			})
		})
	}
}

// AC-2 (settled: no version handshake yet): an agent without metric streams
// isn't asked again.
func TestAgentWithoutMetricStreamsIsAskedOnce(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		hub := startStreaming(test, &fakeAgent{}, &fakeMetricsStore{})
		time.Sleep(time.Hour)
		if openCount := strings.Count(hub.logs.String(), openingMessage); openCount != 1 {
			test.Errorf("the hub asked for a stream %d times in an hour, want once:\n%s", openCount, hub.logs.String())
		}
	})
}

// AC-6 (settled: the next one opens only once the old one is over): an agent
// that doesn't end its call after the hub closed its side, and sends on, is
// cut off after 5 seconds, and only then is there another stream.
func TestStreamTheAgentDoesNotEndIsCancelled(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		store := &fakeMetricsStore{beforeWrite: func(context.Context) error { return errors.New("the disk is full") }}
		var openStreamCount atomic.Int32
		openings := make(chan time.Time, 2)
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			if openStreamCount.Add(1) > 1 {
				test.Error("two streams are open at once")
			}
			defer openStreamCount.Add(-1)
			select {
			case openings <- time.Now():
			default:
			}
			for {
				if sendError := sendBatch(stream, 1, collectionAt(1, time.Now())); sendError != nil {
					return sendError
				}
				select {
				case <-stream.Context().Done():
					return stream.Context().Err()
				case <-time.After(10 * time.Millisecond):
				}
			}
		}}
		hub := startStreaming(test, fake, store)
		firstOpenedAt := <-openings
		if reopenedAfter := (<-openings).Sub(firstOpenedAt); reopenedAfter != 6*time.Second {
			test.Errorf("another stream after %v, want 5 s for the agent to end it and then 1 s", reopenedAfter)
		}
		if hub.loggedStreamEnds(streamStoreFailed, codes.Canceled) != 1 {
			test.Errorf("the end isn't logged as cancelled:\n%s", hub.logs.String())
		}
	})
}

// floodStream has the agent send samples without waiting for an answer, as
// batches numbered from 1, until the stream ends. It counts the batches sent
// in sentCount.
func floodStream(stream agentMetricStream, samples func() []*agentprotocol.MetricSample, sentCount *atomic.Uint64) error {
	for {
		if sendError := sendBatch(stream, sentCount.Load()+1, samples()); sendError != nil {
			return sendError
		}
		sentCount.Add(1)
	}
}

// AC-6 (settled: the queue): while the store is busy with one batch the hub
// takes in six, one in the store, four in the queue and one in hand, and then
// stops reading, which stops the agent. What waits is never stored once the
// stream has ended.
func TestBusyStoreHoldsTheAgentBack(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		store := &fakeMetricsStore{beforeWrite: func(ctx context.Context) error { <-ctx.Done(); return nil }}
		// Larger than what gRPC holds unread for the hub, so that no batch
		// fits there.
		large := collectionAt(2000, time.Now())
		for _, sample := range large {
			sample.Labels["padding"] = strings.Repeat("p", 200)
		}
		var sentCount atomic.Uint64
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			return floodStream(stream, func() []*agentprotocol.MetricSample { return large }, &sentCount)
		}}
		hub := startStreaming(test, fake, store)
		synctest.Wait()
		// gRPC takes one or two more off the agent's hands before a send waits.
		if batchCount := sentCount.Load(); batchCount < 6 || batchCount > 8 {
			test.Errorf("the agent could send %d batches while the store was busy, want 6 to 8", batchCount)
		}
		hub.stop()
		if writeCount := len(store.recordedWrites()); writeCount != 1 {
			test.Errorf("%d batches were stored, want only the one under way", writeCount)
		}
	})
}

// AC-6 (settled: the queue): batches that wait when the agent ends the stream
// are discarded, since the agent sends them again.
func TestWaitingBatchesOfAnEndedStreamAreDiscarded(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		busySignal, releaseSignal := make(chan struct{}), make(chan struct{})
		store := &fakeMetricsStore{beforeWrite: func(context.Context) error {
			close(busySignal) // a second write would panic
			<-releaseSignal
			return nil
		}}
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			for number := range uint64(4) {
				if number == 1 {
					<-busySignal // with the first
				}
				if sendError := sendBatch(stream, number, collectionAt(1, time.Now())); sendError != nil {
					return sendError
				}
			}
			return status.Error(codes.Unavailable, "the agent is stopping")
		}}
		hub := startStreaming(test, fake, store)
		synctest.Wait()
		close(releaseSignal)
		synctest.Wait()
		if writeCount := len(store.recordedWrites()); writeCount != 1 || hub.loggedStreamEnds(streamEndedByAgent, codes.Unavailable) != 1 {
			test.Errorf("%d batches were stored, want only the one under way when the stream ended:\n%s", writeCount, hub.logs.String())
		}
	})
}

// AC-2, AC-6: once its context is cancelled the hub stores none of the batches
// that wait, and doesn't wait for another, even before the stream has ended.
func TestCancelledStreamStoresNoWaitingBatches(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		store := &fakeMetricsStore{}
		dialer := newBubbleDialer(store, &lockedBuffer{})
		machine := storeBubbleMachine(test, dialer)
		memory := newMetricMemory()
		cancelledContext, cancel := context.WithCancel(context.Background())
		cancel()
		intake := &metricIntake{queue: make(chan receivedBatch, metricQueueLength), endSignal: make(chan struct{})}
		dialer.storeBatches(cancelledContext, intake, machine, &memory, dialer.logger)
		// Whether the cancellation or a waiting batch is seen first is chance.
		for range 50 {
			for len(intake.queue) < metricQueueLength {
				intake.queue <- receivedBatch{sampleCount: 1, samples: collectionAt(1, time.Now())}
			}
			dialer.storeBatches(cancelledContext, intake, machine, &memory, dialer.logger)
		}
		if writeCount := len(store.recordedWrites()); writeCount != 0 {
			test.Errorf("%d batches were stored after the cancellation", writeCount)
		}
	})
}

// AC-2, AC-3 (settled: logging): stopping the hub ends a stream at once,
// whether it was open or the hub was waiting for the agent to end it, and
// isn't logged as the agent's doing or as a failure.
func TestStoppingTheHubIsNoStreamEnd(test *testing.T) {
	for name, samples := range map[string][]*agentprotocol.MetricSample{
		"open": collectionAt(1, batchTime), "being ended": collectionAt(2001, batchTime),
	} {
		test.Run(name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
					if sendError := sendBatch(stream, 1, samples); sendError != nil {
						return sendError
					}
					<-stream.Context().Done()
					return stream.Context().Err()
				}}
				hub := startStreaming(test, fake, &fakeMetricsStore{})
				synctest.Wait()
				stoppedAt := time.Now()
				hub.stop()
				if stopDuration := time.Since(stoppedAt); stopDuration != 0 {
					test.Errorf("stopping took %v", stopDuration)
				}
				if logs := hub.logs.String(); strings.Contains(logs, endedMessage) || strings.Contains(logs, storeFailedMessage) {
					test.Errorf("the stop is logged as a stream's end or a failure:\n%s", logs)
				}
			})
		})
	}
}

// AC-6 (settled: the rate limit): batches are answered no faster than 2,000
// samples a second, rejected ones and small ones too, and neither another
// stream nor another connection gives the agent more.
func TestBatchesAreAnsweredNoFasterThanTheRate(test *testing.T) {
	for name, testCase := range map[string]struct {
		samples []*agentprotocol.MetricSample
		// wantPerSecond is how many such batches make up a second's worth.
		wantPerSecond int
	}{
		"as large as allowed": {collectionAt(2000, batchTime), 1},
		"usual":               {collectionAt(80, batchTime), 25},
		"one sample":          {collectionAt(1, batchTime), 25},
		"rejected":            {make([]*agentprotocol.MetricSample, 500), 4},
	} {
		test.Run(name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				var sentCount atomic.Uint64
				var answerCount atomic.Int64
				fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
					go func() {
						for {
							if _, receiveError := stream.Recv(); receiveError != nil {
								return // the stream has ended
							}
							answerCount.Add(1)
						}
					}()
					return floodStream(stream, func() []*agentprotocol.MetricSample { return testCase.samples }, &sentCount)
				}}
				dialer := newBubbleDialer(&fakeMetricsStore{}, &lockedBuffer{})
				machine := storeBubbleMachine(test, dialer)
				memory := newMetricMemory()
				for range 3 {
					// Every stream has a connection of its own.
					client := agentprotocol.NewAgentClient(connectInBubble(test, fake))
					streamContext, cancelStream := context.WithTimeout(context.Background(), 10*time.Second+time.Millisecond)
					dialer.streamMetrics(streamContext, client, machine, &memory, dialer.logger)
					cancelStream()
				}
				// 30 seconds, and the second's worth saved up at the start. A
				// batch that waits when its stream ends has been counted: one
				// per stream.
				want := int64(31 * testCase.wantPerSecond)
				if batchCount := answerCount.Load(); batchCount > want || batchCount < want-3 {
					test.Errorf("%d batches answered in 30 s, want %d", batchCount, want)
				}
			})
		})
	}
}

// labelBatch returns a batch of nearly 1 MiB that is one sample with 94,000
// labels, named by labelName. It can repeat a name, which a map can't: the
// labels are encoded by hand, as a field the message doesn't know.
func labelBatch(number uint64, labelName func(labelIndex int) string) *agentprotocol.MetricBatch {
	const labelCount = 94_000
	var encodedSample []byte
	for labelIndex := range labelCount {
		name := labelName(labelIndex)
		// Field 1 of a label is its name, 2 its value; field 3 of a sample is
		// a label, and field 2 of a batch a sample.
		encodedLabel := protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), name)
		encodedLabel = protowire.AppendString(protowire.AppendTag(encodedLabel, 2, protowire.BytesType), "")
		encodedSample = protowire.AppendBytes(protowire.AppendTag(encodedSample, 3, protowire.BytesType), encodedLabel)
	}
	batch := &agentprotocol.MetricBatch{BatchNumber: number}
	batch.ProtoReflect().SetUnknown(protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), encodedSample))
	return batch
}

// AC-6 (settled: the rate limit): a batch that is large for its samples counts
// for its size, or an agent could have the hub decode 25 MiB a second as one
// sample each. It counts for the size it arrived in: one label name sent over
// and over leaves a single label once decoded.
func TestBatchOfLabelsIsChargedForItsSize(test *testing.T) {
	for name, labelName := range map[string]func(labelIndex int) string{
		"different labels": func(labelIndex int) string { return fmt.Sprintf("%05x", labelIndex) },
		"the same label":   func(int) string { return "label" },
	} {
		test.Run(name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				waits := make(chan time.Duration, 1)
				fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
					for number := range uint64(3) {
						sentAt := time.Now()
						if sendError := stream.Send(labelBatch(number, labelName)); sendError != nil {
							return sendError
						}
						if answerError := receiveAnswer(stream, number, rejectedResult); answerError != nil {
							return answerError
						}
						waits <- time.Since(sentAt)
					}
					return untilHubEnds(stream)
				}}
				startStreaming(test, fake, &fakeMetricsStore{})
				// The first takes what is saved up.
				for batchIndex, longestWait := range []time.Duration{0, time.Second, time.Second} {
					if wait := <-waits; wait > longestWait || wait < longestWait*95/100 {
						test.Errorf("batch %d was answered after %v, want nearly %v", batchIndex, wait, longestWait)
					}
				}
			})
		})
	}
}

// AC-6 (settled: the rate limit): an agent that ends its stream while a batch
// waits for its turn doesn't start afresh on the next one, and the batch that
// waited isn't stored.
func TestReopenedStreamKeepsTheRate(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		answeredAt := make(chan time.Time, 2)
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			if exchangeError := exchange(stream, 1, collectionAt(2000, time.Now()), acceptedResult); exchangeError != nil {
				return exchangeError
			}
			answeredAt <- time.Now()
			if sendError := sendBatch(stream, 2, collectionAt(2000, time.Now())); sendError != nil {
				return sendError
			}
			time.Sleep(500 * time.Millisecond)
			return status.Error(codes.Unavailable, "the agent ends the stream")
		}}
		startedAt := time.Now()
		store := &fakeMetricsStore{}
		startStreaming(test, fake, store)
		// The first batch takes the second's worth saved up, and the one that
		// waited when the stream ended counts too.
		if firstAfter, secondAfter := (<-answeredAt).Sub(startedAt), (<-answeredAt).Sub(startedAt); firstAfter != 0 || secondAfter != 2*time.Second {
			test.Errorf("answered after %v and %v, want at once and after 2 s", firstAfter, secondAfter)
		}
		if writeCount := len(store.recordedWrites()); writeCount != 2 {
			test.Errorf("%d batches were stored, want the two that were answered", writeCount)
		}
	})
}

// AC-6: an agent like ours, with a day of collections of 80 samples to catch
// up on, sends one of them at a time and live ones beside them. The day is
// stored within 5 minutes, and every live batch within a second.
func TestDayOfBacklogDrainsWithinMinutes(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		const collectionsPerDay = 24 * 60 * 60 / 15
		store := &fakeMetricsStore{}
		startedAt := time.Now()
		drainOutcome := make(chan error, 1)
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			drainOutcome <- func() error {
				// Live batches have odd numbers, the backlog's even ones.
				liveNumber, backlogNumber := uint64(1), uint64(0)
				liveSentAt := map[uint64]time.Time{}
				nextLiveAt := startedAt
				// Without labels, which would make up most of the test's time.
				samples := slices.Repeat([]*agentprotocol.MetricSample{{Namespace: "core", Name: "load_average"}}, 80)
				for range collectionsPerDay {
					if now := time.Now(); !now.Before(nextLiveAt) {
						if sendError := sendBatch(stream, liveNumber, samples); sendError != nil {
							return sendError
						}
						liveSentAt[liveNumber] = now
						liveNumber += 2
						nextLiveAt = nextLiveAt.Add(15 * time.Second)
					}
					backlogNumber += 2
					if sendError := sendBatch(stream, backlogNumber, samples); sendError != nil {
						return sendError
					}
					for answeredNumber := uint64(0); answeredNumber != backlogNumber; {
						acknowledgement, receiveError := stream.Recv()
						if receiveError != nil {
							return receiveError
						}
						answeredNumber = acknowledgement.GetBatchNumber()
						if sentAt, isLive := liveSentAt[answeredNumber]; isLive && time.Since(sentAt) > time.Second {
							return fmt.Errorf("live batch %d was stored after %v", answeredNumber, time.Since(sentAt))
						}
					}
				}
				return nil
			}()
			return untilHubEnds(stream)
		}}
		startStreaming(test, fake, store)
		if drainError := <-drainOutcome; drainError != nil {
			test.Fatal(drainError)
		}
		if drainedAfter := time.Since(startedAt); drainedAfter > 5*time.Minute {
			test.Errorf("a day's backlog took %v, want at most 5 minutes", drainedAfter)
		}
		if storedCount := store.sampleCount(); storedCount < collectionsPerDay*80 {
			test.Errorf("%d samples stored, want the day's %d", storedCount, collectionsPerDay*80)
		}
	})
}

// recordedReasons is every rejection reason in counts, for a comparison.
func recordedReasons(counts map[machines.MetricRejectionReason]machines.MetricCount) map[machines.MetricRejectionReason]int64 {
	reasons := make(map[machines.MetricRejectionReason]int64, len(counts))
	for reason, counted := range counts {
		reasons[reason] = counted.Count
	}
	return reasons
}

// AC-3, AC-7: every way a batch can break the limits is rejected over a real
// stream and counted under its own reason, and a good batch after them all is
// stored.
func TestEveryRejectionReasonIsCounted(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		store := &fakeMetricsStore{}
		want := map[machines.MetricRejectionReason]int64{}
		answerOutcome := make(chan error, 1)
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			answerOutcome <- func() error {
				number := uint64(0)
				for reason, flawedSample := range flawedSamples() {
					number++
					want[reason] = 1
					if exchangeError := exchange(stream, number, append(collectionAt(1, time.Now()), flawedSample), rejectedResult); exchangeError != nil {
						return fmt.Errorf("%s: %w", reason, exchangeError)
					}
				}
				return exchange(stream, number+1, collectionAt(1, time.Now()), acceptedResult)
			}()
			return untilHubEnds(stream)
		}}
		hub := startStreaming(test, fake, store)
		if answerError := <-answerOutcome; answerError != nil {
			test.Fatal(answerError)
		}
		synctest.Wait()
		if countsByReason := recordedReasons(hub.dialer.MetricCounts()[testMachineID].RejectedBatches); !maps.Equal(countsByReason, want) {
			test.Errorf("rejected batches %v, want %v", countsByReason, want)
		}
		if len(store.recordedWrites()) != 1 {
			test.Errorf("%d batches stored, want the good one", len(store.recordedWrites()))
		}
	})
}
