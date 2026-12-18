package agents

import (
	"log/slog"
	"maps"
	"sync"
	"time"

	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/encoding/proto"
	"google.golang.org/grpc/mem"

	"elohim/internal/hub/history"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/repeatedevent"
)

// sizedBatch is a batch as it is decoded, with the size it arrived in. That
// can't be computed from the batch: of a label sent 100,000 times only the
// last is left.
type sizedBatch struct {
	message          agentprotocol.MetricBatch
	encodedByteCount int
}

// sizingCodec is gRPC's codec for protobuf messages, which can also decode
// into a sizedBatch.
type sizingCodec struct {
	encoding.CodecV2
}

func newSizingCodec() sizingCodec {
	return sizingCodec{CodecV2: encoding.GetCodecV2(proto.Name)}
}

// Unmarshal implements encoding.CodecV2.
func (codec sizingCodec) Unmarshal(encoded mem.BufferSlice, target any) error {
	batch, isSizedBatch := target.(*sizedBatch)
	if !isSizedBatch {
		return codec.CodecV2.Unmarshal(encoded, target)
	}
	batch.encodedByteCount = encoded.Len()
	return codec.CodecV2.Unmarshal(encoded, &batch.message)
}

// receivedBatch is one batch of a metric stream, already checked, as it waits
// for its turn to be stored.
type receivedBatch struct {
	// number is what the agent numbered it: it goes back in the
	// acknowledgement and means nothing else to the hub.
	number uint64
	// sampleCount is how many samples arrived, also in a rejected batch.
	sampleCount int
	// encodedByteCount is how many bytes it arrived in, before decoding.
	encodedByteCount int
	// rejection is why the batch isn't stored, "" if it is.
	rejection machines.MetricRejectionReason
	// samples is nil in a rejected batch, so that one takes no memory while
	// it waits.
	samples []*agentprotocol.MetricSample
}

// newReceivedBatch checks message, a batch as an agent sent it in
// encodedByteCount bytes.
func newReceivedBatch(message *agentprotocol.MetricBatch, encodedByteCount int) receivedBatch {
	batch := receivedBatch{
		number: message.GetBatchNumber(), sampleCount: len(message.GetSamples()), encodedByteCount: encodedByteCount,
		rejection: checkBatch(message),
	}
	if batch.rejection == "" {
		batch.samples = message.GetSamples()
	}
	return batch
}

// checkBatch returns why message is rejected, or "" if it may be stored: the
// hub's whole check of a batch's content, which is untrusted. Whatever it
// accepts holds 1 to agentprotocol.MaximumSamplesPerBatch samples that each
// keep to the protocol's limits.
func checkBatch(message *agentprotocol.MetricBatch) machines.MetricRejectionReason {
	if len(message.GetSamples()) == 0 {
		return machines.RejectionEmptyBatch
	}
	if len(message.GetSamples()) > agentprotocol.MaximumSamplesPerBatch {
		return machines.RejectionTooManySamples
	}
	for _, sample := range message.GetSamples() {
		if rejection := agentprotocol.CheckMetricSample(sample); rejection != "" {
			return machines.MetricRejectionReason(rejection)
		}
	}
	return ""
}

const (
	// maximumSamplesPerSecond is how many samples a second the hub takes in
	// from one machine, some 375 times what a machine with 80 series sends
	// live.
	maximumSamplesPerSecond = 2000
	// minimumChargedSamples is what a batch counts for at least, or a flood
	// of batches with one sample each would be 2,000 transactions a second.
	minimumChargedSamples = 80
)

// sampleLimiter spreads a machine's batches so that it stays within
// maximumSamplesPerSecond. The zero value is ready, with one second's worth
// saved up, the most it ever saves.
type sampleLimiter struct {
	// paidUntil is when the samples taken in so far would all have arrived,
	// had they come at the maximum rate. Setting the hub's clock back
	// doesn't prolong a wait: time.Now's readings are compared by their
	// monotonic part.
	paidUntil time.Time
}

// charge counts batch, which is to be handled now, and returns how long to
// wait before handling it: at most a second, if the wait before it was kept.
//
// The batch counts for its samples, but at least for minimumChargedSamples,
// and at least for its size: decoding takes work for the bytes that arrive,
// also if they are all one sample's labels. A batch as large as one may be
// counts for as many samples as one may hold. The samples of an honest agent
// are far smaller than that share, so its batches count for their samples.
func (limiter *sampleLimiter) charge(batch receivedBatch, now time.Time) time.Duration {
	sizeInSamples := batch.encodedByteCount * agentprotocol.MaximumSamplesPerBatch / agentprotocol.MaximumMetricBatchBytes
	// A batch of more than a second's worth is only ever rejected, and ends
	// its stream: it doesn't hold up the machine for longer than the largest
	// one that can be stored.
	chargedSamples := min(max(batch.sampleCount, minimumChargedSamples, sizeInSamples), maximumSamplesPerSecond)
	if savedFrom := now.Add(-time.Second); limiter.paidUntil.Before(savedFrom) {
		limiter.paidUntil = savedFrom
	}
	limiter.paidUntil = limiter.paidUntil.Add(time.Duration(chargedSamples) * time.Second / maximumSamplesPerSecond)
	return max(0, limiter.paidUntil.Sub(now))
}

// metricMemory is what a machine's goroutine remembers about its metric
// streams from one to the next, so that neither a new stream nor a new
// connection gives an agent a fresh start. One stream at a time uses it.
type metricMemory struct {
	limiter sampleLimiter
	// rejections is what is logged of the machine's rejected batches, for
	// each reason that has occurred. There are 13 reasons, so an agent that
	// sends nothing but bad batches can cause about two dozen lines a
	// minute.
	rejections map[machines.MetricRejectionReason]*repeatedevent.Event
}

func newMetricMemory() metricMemory {
	return metricMemory{rejections: map[machines.MetricRejectionReason]*repeatedevent.Event{}}
}

// logRejections logs what there is to say after a batch was acknowledged:
// rejection is why it was rejected, "" if it was accepted.
func (memory *metricMemory) logRejections(rejection machines.MetricRejectionReason, now time.Time, logger *slog.Logger) {
	if _, isKnown := memory.rejections[rejection]; rejection != "" && !isKnown {
		memory.rejections[rejection] = &repeatedevent.Event{
			StartMessage:    "rejecting metric batches",
			ContinueMessage: "still rejecting metric batches",
			EndMessage:      "no longer rejecting metric batches",
		}
	}
	for reason, event := range memory.rejections {
		occurrences := 0
		if reason == rejection {
			occurrences = 1
		}
		if lines := event.Record(occurrences, now); len(lines) > 0 {
			repeatedevent.WriteLines(logger.With("reason", string(reason)), lines)
		}
	}
}

// metricCounters counts what the hub hasn't stored of each machine's metrics
// since it started. Make one with newMetricCounters. It is safe for
// concurrent use.
type metricCounters struct {
	mutex sync.Mutex // guards byMachine and the maps in it
	// byMachine has an entry for each machine that had anything rejected or
	// dropped.
	byMachine map[string]machines.MetricCounts
}

func newMetricCounters() *metricCounters {
	return &metricCounters{byMachine: map[string]machines.MetricCounts{}}
}

// countBatch counts one acknowledged batch of a machine: its rejection, or,
// when that is "", the samples dropped from it.
func (counters *metricCounters) countBatch(machineID string, rejection machines.MetricRejectionReason, drops history.Drops, now time.Time) {
	if rejection == "" && drops == (history.Drops{}) {
		return
	}
	counters.mutex.Lock()
	defer counters.mutex.Unlock()
	counts, hasCounts := counters.byMachine[machineID]
	if !hasCounts {
		counts = machines.MetricCounts{
			RejectedBatches: map[machines.MetricRejectionReason]machines.MetricCount{},
			DroppedSamples:  map[machines.MetricDropReason]machines.MetricCount{},
		}
		counters.byMachine[machineID] = counts
	}
	if rejection != "" {
		addCount(counts.RejectedBatches, rejection, 1, now)
		return
	}
	addCount(counts.DroppedSamples, machines.DropTooOld, drops.TooOldCount, now)
	addCount(counts.DroppedSamples, machines.DropTooFarAhead, drops.TooFarAheadCount, now)
	addCount(counts.DroppedSamples, machines.DropOverSeriesLimit, drops.OverSeriesLimitCount, now)
	addCount(counts.DroppedSamples, machines.DropRepeated, drops.RepeatedCount, now)
	addCount(counts.DroppedSamples, machines.DropTooFrequent, drops.TooFrequentCount, now)
}

// addCount adds addedCount to what counts holds for reason, if there is
// anything to add.
func addCount[TReason comparable](counts map[TReason]machines.MetricCount, reason TReason, addedCount int, now time.Time) {
	if addedCount > 0 {
		counts[reason] = machines.MetricCount{Count: counts[reason].Count + int64(addedCount), LastAt: now}
	}
}

// snapshot returns a copy of the counts of every machine that has any.
func (counters *metricCounters) snapshot() map[string]machines.MetricCounts {
	counters.mutex.Lock()
	defer counters.mutex.Unlock()
	copies := make(map[string]machines.MetricCounts, len(counters.byMachine))
	for machineID, counts := range counters.byMachine {
		copies[machineID] = machines.MetricCounts{
			RejectedBatches: maps.Clone(counts.RejectedBatches), DroppedSamples: maps.Clone(counts.DroppedSamples),
		}
	}
	return copies
}
