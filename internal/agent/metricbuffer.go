package agent

import (
	"container/list"
	"encoding/binary"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/repeatedevent"
)

// The limits on what the buffer holds (spec m1/metrics-collection, AC 10).
const (
	// maximumMetricAge is the age past which a batch is dropped. The hub
	// refuses older samples.
	maximumMetricAge = 24 * time.Hour
	// maximumMetricBufferBytes is the most the buffer's estimate of its own
	// memory may reach.
	maximumMetricBufferBytes = 16 * 1024 * 1024
)

// The fixed costs the buffer's estimate of its memory counts, on a 64-bit
// machine. Go rounds each allocation up, so the real memory can be an eighth
// more at worst.
const (
	// storedSampleBytes is one storedSample.
	storedSampleBytes = 16
	// storedBatchBytes is one storedBatch with its list element, the entry of
	// unacknowledgedBatches it can have, and some of the rounding.
	storedBatchBytes = 256
	// storedSeriesBytes is one storedSeries with its label map and its entry
	// of the buffer's series. Its text is counted on top: a fixed cost that
	// covered the longest text a series may have, about 3 KB, would count
	// the usual one forty times over.
	storedSeriesBytes = 512
)

// batchNumberBytes is the most the batch number takes in an encoded
// MetricBatch. It isn't known when a collection is split.
var batchNumberBytes = protowire.SizeTag(1) + protowire.SizeVarint(math.MaxUint64)

// storedSeries is a series that samples in the buffer belong to, held once
// however many there are. What identifies the series never changes, so it
// may be read without the buffer's lock.
type storedSeries struct {
	// key is the series' key in the buffer's map.
	key             string
	namespace, name string
	// labels is shared by every message a sample of the series is sent in.
	labels map[string]string
	// estimatedBytes is the series' share of the buffer's estimate.
	estimatedBytes int
	// sampleCount is how many samples in the buffer refer to the series,
	// which leaves the buffer with the last one. Guarded by the buffer's
	// mutex.
	sampleCount int
}

// storedSample is one sample in the buffer. Its time is its batch's.
type storedSample struct {
	series *storedSeries
	value  float64
}

// storedBatch is a batch in the buffer: the samples of one collection, or of
// a part of one that was too large to send whole. Its samples and timestamp
// never change, so they may be read without the buffer's lock.
type storedBatch struct {
	samples                   []storedSample
	timestampUnixMilliseconds int64
	// sequenceNumber counts the batches in the order they were added. It
	// never leaves the agent.
	sequenceNumber uint64
	// batchNumber is the batch's number on the open stream while the hub's
	// acknowledgement is awaited, and 0 otherwise. Guarded by the buffer's
	// mutex.
	batchNumber uint64
}

// message returns the batch as it is sent under batchNumber. The message
// shares the series' labels, so it may be sent but not changed.
func (batch *storedBatch) message(batchNumber uint64) *agentprotocol.MetricBatch {
	samples := make([]*agentprotocol.MetricSample, 0, len(batch.samples))
	for _, sample := range batch.samples {
		samples = append(samples, &agentprotocol.MetricSample{
			Namespace: sample.series.namespace, Name: sample.series.name, Labels: sample.series.labels,
			TimestampUnixMilliseconds: batch.timestampUnixMilliseconds, Value: sample.value,
		})
	}
	return &agentprotocol.MetricBatch{BatchNumber: batchNumber, Samples: samples}
}

// MetricBuffer holds the agent's metric samples in memory until the hub has
// acknowledged them. Every collection goes through it, whether or not the
// hub has a stream open: an open stream is sent each batch at once, and a
// batch leaves the buffer when the hub acknowledges it or when a limit drops
// it. It holds at most 24 hours of samples and 16 MiB; past either, the
// oldest batches are dropped and the drop is logged.
//
// Make one with NewMetricBuffer, hand it to NewServer, and Add to it from
// the collectors, also before the agent is enrolled. It is safe for
// concurrent use.
type MetricBuffer struct {
	now    func() time.Time
	logger *slog.Logger

	// mutex guards every field below, and the fields of the open stream, the
	// batches and the series that say so. It is never held while sending or
	// logging.
	mutex sync.Mutex
	// batches holds a *storedBatch per element, in the order they were
	// added. A list, because an acknowledgement removes a batch from anywhere
	// in it.
	batches *list.List
	// series are the series of the samples in batches, by appendSeriesKey's
	// key.
	series map[string]*storedSeries
	// estimatedBytes is the estimate of the memory batches and series take.
	estimatedBytes int
	// lastSequenceNumber is the sequenceNumber of the batch added last.
	lastSequenceNumber uint64
	// stream is the stream the hub has open, nil when there is none.
	stream *metricStream
	// ageDrops, sizeDrops and rejections are what is logged of the batches
	// that left the buffer without being accepted.
	ageDrops, sizeDrops, rejections repeatedevent.Event
	// unknownResultLogged is true once an acknowledgement's unknown result
	// has been logged. Once per run, so a hub that sends nothing else can't
	// flood the log.
	unknownResultLogged bool
}

// NewMetricBuffer returns an empty buffer. now is the agent's clock, the one
// that stamps the samples and that NewServer is given: time.Now outside
// tests.
func NewMetricBuffer(now func() time.Time, logger *slog.Logger) *MetricBuffer {
	return &MetricBuffer{
		now: now, logger: logger, batches: list.New(), series: make(map[string]*storedSeries),
		ageDrops: repeatedevent.Event{
			StartMessage:    "dropping metric batches that are older than 24 hours",
			ContinueMessage: "still dropping metric batches that are older than 24 hours",
			EndMessage:      "no longer dropping metric batches that are older than 24 hours",
		},
		sizeDrops: repeatedevent.Event{
			StartMessage:    "dropping the oldest metric batches: the buffer is full",
			ContinueMessage: "still dropping the oldest metric batches: the buffer is full",
			EndMessage:      "no longer dropping the oldest metric batches: the buffer has room",
		},
		rejections: repeatedevent.Event{
			StartMessage:    "the hub is rejecting metric batches",
			ContinueMessage: "the hub is still rejecting metric batches",
			EndMessage:      "the hub is no longer rejecting metric batches",
		},
	}
}

// Add puts the samples of one collection in the buffer, as one batch or, if
// that would be larger than a message may be, as several. Call it once per
// collection: the samples of a call are sent and acknowledged together, and
// dropped together when a limit is reached. It never waits for the hub, and
// an empty collection adds nothing.
//
// The caller has already checked the samples: each passes
// agentprotocol.CheckMetricSample with its namespace set, there are at most
// agentprotocol.MaximumSeriesPerAgent, and all carry the one timestamp at
// which they were collected, by the buffer's clock. The buffer copies what
// it keeps, so the caller may use the samples again.
func (buffer *MetricBuffer) Add(samples []*agentprotocol.MetricSample) {
	parts := splitCollection(samples)

	buffer.mutex.Lock()
	for _, part := range parts {
		buffer.store(part)
	}
	now := buffer.now()
	lines := buffer.applyLimits(now)
	// Here too, since a hub that has gone sends nothing that would show that
	// its rejections have ended.
	lines = append(lines, buffer.rejections.Record(0, now)...)
	stream := buffer.stream
	buffer.mutex.Unlock()

	repeatedevent.WriteLines(buffer.logger, lines)
	if stream != nil {
		stream.wake()
	}
}

// splitCollection cuts samples, in order, into parts that each fit a
// MetricBatch of at most MaximumMetricBatchBytes: usually one, and none for
// no samples.
func splitCollection(samples []*agentprotocol.MetricSample) [][]*agentprotocol.MetricSample {
	var parts [][]*agentprotocol.MetricSample
	partStart := 0
	partBytes := batchNumberBytes
	for sampleIndex, sample := range samples {
		sampleBytes := protowire.SizeTag(2) + protowire.SizeBytes(proto.Size(sample))
		if partBytes+sampleBytes > agentprotocol.MaximumMetricBatchBytes {
			parts = append(parts, samples[partStart:sampleIndex])
			partStart = sampleIndex
			partBytes = batchNumberBytes
		}
		partBytes += sampleBytes
	}
	if partStart < len(samples) {
		parts = append(parts, samples[partStart:])
	}
	return parts
}

// store adds samples, at least one, as the newest batch. The caller holds
// the mutex.
func (buffer *MetricBuffer) store(samples []*agentprotocol.MetricSample) {
	buffer.lastSequenceNumber++
	batch := &storedBatch{
		samples:                   make([]storedSample, 0, len(samples)),
		timestampUnixMilliseconds: samples[0].GetTimestampUnixMilliseconds(),
		sequenceNumber:            buffer.lastSequenceNumber,
	}
	var key []byte
	for _, sample := range samples {
		key = appendSeriesKey(key[:0], sample)
		series, found := buffer.series[string(key)]
		if !found {
			series = newStoredSeries(string(key), sample)
			buffer.series[series.key] = series
			buffer.estimatedBytes += series.estimatedBytes
		}
		series.sampleCount++
		batch.samples = append(batch.samples, storedSample{series: series, value: sample.GetValue()})
	}
	buffer.estimatedBytes += batch.estimatedBytes()
	element := buffer.batches.PushBack(batch)
	if buffer.stream != nil && buffer.stream.nextLiveElement == nil {
		buffer.stream.nextLiveElement = element
	}
}

// estimatedBytes is the batch's share of the buffer's estimate, without its
// series.
func (batch *storedBatch) estimatedBytes() int {
	return storedBatchBytes + len(batch.samples)*storedSampleBytes
}

// appendSeriesKey appends to key what tells sample's series from any other:
// its namespace, name and labels, the labels in the order of their names,
// each text preceded by its length.
func appendSeriesKey(key []byte, sample *agentprotocol.MetricSample) []byte {
	key = appendText(key, sample.GetNamespace())
	key = appendText(key, sample.GetName())
	labelNames := make([]string, 0, len(sample.GetLabels()))
	for labelName := range sample.GetLabels() {
		labelNames = append(labelNames, labelName)
	}
	slices.Sort(labelNames)
	for _, labelName := range labelNames {
		key = appendText(key, labelName)
		key = appendText(key, sample.GetLabels()[labelName])
	}
	return key
}

// appendText appends text to key, preceded by its length.
func appendText(key []byte, text string) []byte {
	return append(binary.AppendUvarint(key, uint64(len(text))), text...)
}

// newStoredSeries returns sample's series, with no sample counted yet. It
// copies the texts: the sample's may be small parts of large strings, such
// as a file the collector read, which would stay in memory uncounted.
func newStoredSeries(key string, sample *agentprotocol.MetricSample) *storedSeries {
	labels := make(map[string]string, len(sample.GetLabels()))
	for labelName, labelValue := range sample.GetLabels() {
		labels[strings.Clone(labelName)] = strings.Clone(labelValue)
	}
	return &storedSeries{
		key: key, namespace: strings.Clone(sample.GetNamespace()), name: strings.Clone(sample.GetName()), labels: labels,
		// Twice the text: once in the key, once in the fields.
		estimatedBytes: storedSeriesBytes + 2*len(key),
	}
}

// applyLimits drops batches, the oldest first, until the buffer is within
// both limits at now, and returns what to log of it. Age is judged from the
// oldest batch on, up to the first that is recent enough: after the clock
// was set back, a batch can be older than the one added before it, and it
// waits its turn. The caller holds the mutex.
func (buffer *MetricBuffer) applyLimits(now time.Time) []repeatedevent.Line {
	oldestAllowed := now.Add(-maximumMetricAge).UnixMilli()
	agedCount := 0
	for element := buffer.batches.Front(); element != nil && batchIn(element).timestampUnixMilliseconds < oldestAllowed; element = buffer.batches.Front() {
		buffer.remove(element)
		agedCount++
	}
	excessCount := 0
	for buffer.estimatedBytes > maximumMetricBufferBytes {
		buffer.remove(buffer.batches.Front())
		excessCount++
	}
	return append(buffer.ageDrops.Record(agedCount, now), buffer.sizeDrops.Record(excessCount, now)...)
}

// remove takes a batch out of the buffer, and with it each series it held
// the last sample of. The caller holds the mutex.
func (buffer *MetricBuffer) remove(element *list.Element) {
	if buffer.stream != nil {
		buffer.stream.forget(element)
	}
	batch := batchIn(element)
	buffer.batches.Remove(element)
	buffer.estimatedBytes -= batch.estimatedBytes()
	for _, sample := range batch.samples {
		sample.series.sampleCount--
		if sample.series.sampleCount == 0 {
			delete(buffer.series, sample.series.key)
			buffer.estimatedBytes -= sample.series.estimatedBytes
		}
	}
}

// batchIn returns the batch an element of the buffer's list holds.
func batchIn(element *list.Element) *storedBatch {
	return element.Value.(*storedBatch)
}
