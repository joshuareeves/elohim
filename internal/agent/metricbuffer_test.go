package agent

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/metrics-collection; AC numbers refer to it.

// collectionInterval is how often the collectors add to the buffer.
const collectionInterval = 15 * time.Second

// typicalCollection returns one collection of seriesCount series, named and
// labeled as a core collector's are, with one timestamp, collectedAt. The
// values tell the series apart.
func typicalCollection(seriesCount int, collectedAt time.Time) []*agentprotocol.MetricSample {
	samples := make([]*agentprotocol.MetricSample, 0, seriesCount)
	for seriesIndex := range seriesCount {
		samples = append(samples, &agentprotocol.MetricSample{
			Namespace: "core", Name: "network_transmit_bytes_per_second",
			Labels:                    map[string]string{"interface": fmt.Sprintf("enp%ds0", seriesIndex)},
			TimestampUnixMilliseconds: collectedAt.UnixMilli(), Value: float64(seriesIndex) + 0.5,
		})
	}
	return samples
}

// largestCollection returns one collection of seriesCount series whose
// namespace, name and labels are all as long as they may be. No two
// generations have a series in common.
func largestCollection(seriesCount, generation int, collectedAt time.Time) []*agentprotocol.MetricSample {
	samples := make([]*agentprotocol.MetricSample, 0, seriesCount)
	for seriesIndex := range seriesCount {
		labels := make(map[string]string, agentprotocol.MaximumLabelsPerSeries)
		for labelIndex := range agentprotocol.MaximumLabelsPerSeries {
			labelName := fmt.Sprintf("label_%0*d", agentprotocol.MaximumLabelNameBytes-len("label_"), labelIndex)
			labels[labelName] = fmt.Sprintf("%0*d", agentprotocol.MaximumLabelValueBytes, seriesIndex)
		}
		samples = append(samples, &agentprotocol.MetricSample{
			Namespace:                 strings.Repeat("n", agentprotocol.MaximumNamespaceBytes),
			Name:                      fmt.Sprintf("metric_%0*d", agentprotocol.MaximumMetricNameBytes-len("metric_"), generation),
			Labels:                    labels,
			TimestampUnixMilliseconds: collectedAt.UnixMilli(), Value: float64(seriesIndex) + 0.5,
		})
	}
	return samples
}

// loggedLine is the part of a JSON log line these tests read.
type loggedLine struct {
	Level          string `json:"level"`
	Message        string `json:"msg"`
	Batches        int    `json:"batches"`
	BacklogBatches *int   `json:"backlogBatches"`
	Cause          string `json:"cause"`
	Error          string `json:"error"`
	Result         int    `json:"result"`
}

// logLines returns the lines written to output so far.
func logLines(test *testing.T, output *synchronizedBuffer) []loggedLine {
	test.Helper()
	var lines []loggedLine
	for text := range strings.Lines(output.String()) {
		var line loggedLine
		if decodeError := json.Unmarshal([]byte(text), &line); decodeError != nil {
			test.Fatalf("log line %q isn't JSON: %v", text, decodeError)
		}
		lines = append(lines, line)
	}
	return lines
}

// wantLogged checks that output holds exactly these lines: a level, a
// message and a number of batches each.
func wantLogged(test *testing.T, output *synchronizedBuffer, want ...loggedLine) {
	test.Helper()
	if lines := logLines(test, output); !slices.Equal(lines, want) {
		test.Errorf("logged %+v, want %+v", lines, want)
	}
}

// newTestBuffer returns an empty buffer on clock and what it logs.
func newTestBuffer(clock *testClock) (*MetricBuffer, *synchronizedBuffer) {
	output := &synchronizedBuffer{}
	return NewMetricBuffer(clock.now, slog.New(slog.NewJSONHandler(output, nil))), output
}

// bufferedTimes returns the times of the batches in buffer, in its order.
func bufferedTimes(buffer *MetricBuffer) []int64 {
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	times := make([]int64, 0, buffer.batches.Len())
	for element := buffer.batches.Front(); element != nil; element = element.Next() {
		times = append(times, batchIn(element).timestampUnixMilliseconds)
	}
	return times
}

// wantEstimateRight checks the buffer's running totals against its content:
// that it knows exactly the series its samples belong to, with the right
// number of samples each, that its estimate is the sum of its parts, and
// that the estimate is within the limit.
func wantEstimateRight(test *testing.T, buffer *MetricBuffer) {
	test.Helper()
	buffer.mutex.Lock()
	defer buffer.mutex.Unlock()
	estimatedBytes := 0
	sampleCounts := map[*storedSeries]int{}
	for element := buffer.batches.Front(); element != nil; element = element.Next() {
		estimatedBytes += batchIn(element).estimatedBytes()
		for _, sample := range batchIn(element).samples {
			sampleCounts[sample.series]++
		}
	}
	if len(sampleCounts) != len(buffer.series) {
		test.Errorf("the buffer holds %d series, but its samples belong to %d", len(buffer.series), len(sampleCounts))
	}
	for series, sampleCount := range sampleCounts {
		estimatedBytes += series.estimatedBytes
		if series.sampleCount != sampleCount || buffer.series[series.key] != series {
			test.Errorf("series %q counts %d samples, want %d, and itself in the buffer's series", series.name, series.sampleCount, sampleCount)
		}
	}
	if buffer.estimatedBytes != estimatedBytes {
		test.Errorf("the buffer's estimate is %d bytes, but its content comes to %d", buffer.estimatedBytes, estimatedBytes)
	}
	if buffer.estimatedBytes > maximumMetricBufferBytes {
		test.Errorf("the buffer's estimate is %d bytes, over its limit", buffer.estimatedBytes)
	}
}

// heapGrowth runs fill and returns how much more memory is in use after it,
// not counting garbage.
func heapGrowth(fill func()) uint64 {
	collectAndMeasure := func() uint64 {
		// The second collection frees what the first one finalized.
		runtime.GC()
		runtime.GC()
		var statistics runtime.MemStats
		runtime.ReadMemStats(&statistics)
		return statistics.HeapAlloc
	}
	before := collectAndMeasure()
	fill()
	after := collectAndMeasure()
	return after - min(before, after)
}

// AC-10: without a stream, 24 hours of collections of 80 series fit in the
// buffer, and in 16 MiB of real memory. From then on each collection drops
// the oldest one, which is older than 24 hours. One of exactly 24 hours is
// kept.
func TestBufferHoldsADayOfEightySeries(test *testing.T) {
	const collectionsPerDay = 24 * 60 * 60 / 15
	clock := newTestClock()
	firstCollection := clock.now()
	buffer, output := newTestBuffer(clock)

	memoryBytes := heapGrowth(func() {
		for range collectionsPerDay {
			buffer.Add(typicalCollection(80, clock.now()))
			clock.advance(collectionInterval)
		}
	})
	test.Logf("24 hours of 80 series: estimated at %d bytes, %d bytes of memory", buffer.estimatedBytes, memoryBytes)
	if memoryBytes > maximumMetricBufferBytes {
		test.Errorf("24 hours of 80 series take %d bytes of memory, over 16 MiB", memoryBytes)
	}

	buffer.Add(typicalCollection(80, clock.now()))
	times := bufferedTimes(buffer)
	if len(times) != collectionsPerDay+1 || times[0] != firstCollection.UnixMilli() {
		test.Fatalf("%d batches after exactly 24 hours, the first from %d; want %d, none dropped", len(times), times[0], collectionsPerDay+1)
	}
	wantEstimateRight(test, buffer)
	wantLogged(test, output)

	clock.advance(collectionInterval)
	buffer.Add(typicalCollection(80, clock.now()))
	times = bufferedTimes(buffer)
	if len(times) != collectionsPerDay+1 || times[0] != firstCollection.Add(collectionInterval).UnixMilli() {
		test.Errorf("%d batches a collection later, the first from %d; want only the oldest dropped", len(times), times[0])
	}
	wantEstimateRight(test, buffer)
	wantLogged(test, output, loggedLine{Level: "WARN", Message: "dropping metric batches that are older than 24 hours", Batches: 1})
}

// AC-10: the limit is 16 MiB of estimated memory. An agent with as many
// series as allowed passes it after about 8 hours; from then on the oldest
// batches are dropped, and only those.
func TestBufferDropsTheOldestWhenFull(test *testing.T) {
	if maximumMetricBufferBytes != 16<<20 {
		test.Errorf("the limit is %d bytes, want 16 MiB", maximumMetricBufferBytes)
	}
	const keptHours = 8
	const collectionCount = (keptHours + 1) * 60 * 60 / 15
	clock := newTestClock()
	buffer, output := newTestBuffer(clock)
	collection := typicalCollection(agentprotocol.MaximumSeriesPerAgent, clock.now())
	for range collectionCount {
		for _, sample := range collection {
			sample.TimestampUnixMilliseconds = clock.now().UnixMilli()
		}
		buffer.Add(collection)
		clock.advance(collectionInterval)
	}

	times := bufferedTimes(buffer)
	if len(times) < keptHours*60*60/15 || len(times) >= collectionCount {
		test.Errorf("%d batches of %d kept, want at least 8 hours of them but not all", len(times), collectionCount)
	}
	newest := clock.now().Add(-collectionInterval).UnixMilli()
	for timeIndex, batchTime := range times {
		if want := newest - int64(len(times)-1-timeIndex)*collectionInterval.Milliseconds(); batchTime != want {
			test.Fatalf("batch %d of %d is from %d, want %d: the newest ones without a gap", timeIndex+1, len(times), batchTime, want)
		}
	}
	wantEstimateRight(test, buffer)
	if lines := logLines(test, output); len(lines) == 0 ||
		lines[0] != (loggedLine{Level: "WARN", Message: "dropping the oldest metric batches: the buffer is full", Batches: 1}) {
		test.Errorf("want the first drop logged as a warning with its reason: %s", output.String())
	}
}

// AC-10: series count too, by the text they hold. Collections that have no
// series in common, each with texts as long as allowed, stay within the limit
// in real memory too, give or take Go's rounding, and a series leaves with
// its last sample.
func TestBufferBoundsTheMemoryOfSeries(test *testing.T) {
	clock := newTestClock()
	buffer, _ := newTestBuffer(clock)
	memoryBytes := heapGrowth(func() {
		for generation := range 400 {
			buffer.Add(largestCollection(10, generation, clock.now()))
			clock.advance(collectionInterval)
		}
	})
	test.Logf("the longest series: estimated at %d bytes, %d bytes of memory", buffer.estimatedBytes, memoryBytes)
	if memoryBytes > maximumMetricBufferBytes*9/8 {
		test.Errorf("a full buffer takes %d bytes of memory, far over 16 MiB", memoryBytes)
	}
	if batchCount := len(bufferedTimes(buffer)); batchCount == 0 || batchCount == 400 {
		test.Errorf("%d batches of 400 are kept, want the limit reached", batchCount)
	}
	wantEstimateRight(test, buffer)

	// A day later all of them are too old, and nothing is left behind.
	clock.advance(maximumMetricAge)
	buffer.Add(nil)
	if batchCount := len(bufferedTimes(buffer)); batchCount != 0 || buffer.estimatedBytes != 0 || len(buffer.series) != 0 {
		test.Errorf("%d batches, %d series and an estimate of %d bytes are left, want nothing", batchCount, len(buffer.series), buffer.estimatedBytes)
	}
}

// AC-10 (settled: age): a batch's age is the clock now against its own
// timestamp, judged from the oldest batch on. After the clock was set back,
// a batch that is too old waits behind an earlier one that isn't.
func TestBufferJudgesAgeFromTheOldestBatchOn(test *testing.T) {
	clock := newTestClock()
	start := clock.now()
	buffer, _ := newTestBuffer(clock)
	buffer.Add(typicalCollection(1, start))
	clock.advance(-10 * time.Hour)
	buffer.Add(typicalCollection(1, clock.now()))

	clock.advance(30 * time.Hour) // the second batch is 30 hours old, the first 20
	buffer.Add(nil)
	if times := bufferedTimes(buffer); len(times) != 2 {
		test.Errorf("%d batches are left, want 2: the oldest is recent enough", len(times))
	}
	clock.advance(5 * time.Hour)
	buffer.Add(nil)
	if times := bufferedTimes(buffer); len(times) != 0 {
		test.Errorf("%d batches are left, want none", len(times))
	}
}

// AC-10 (settled: logging): dropping logs one warning when it starts, a
// count at most once a minute while it goes on, and one line when it has
// stopped, all by the injected clock.
func TestRepeatedEventIsLoggedAtMostOnceAMinute(test *testing.T) {
	clock := newTestClock()
	output := &synchronizedBuffer{}
	logger := slog.New(slog.NewJSONHandler(output, nil))
	event := repeatedEvent{startMessage: "start", continueMessage: "continue", endMessage: "end"}
	record := func(batchCount int) { writeLines(logger, event.record(batchCount, clock.now())) }
	start := loggedLine{Level: "WARN", Message: "start", Batches: 2}
	firstCount := loggedLine{Level: "WARN", Message: "continue", Batches: 4}
	end := loggedLine{Level: "INFO", Message: "end", Batches: 7}

	record(0)
	wantLogged(test, output)
	record(2)
	wantLogged(test, output, start)
	for range 3 { // 45 seconds
		clock.advance(collectionInterval)
		record(1)
	}
	wantLogged(test, output, start)
	clock.advance(collectionInterval)
	record(1)
	wantLogged(test, output, start, firstCount)

	// One collection without it isn't its end, so it doesn't start again.
	clock.advance(collectionInterval)
	record(0)
	clock.advance(collectionInterval)
	record(1)
	clock.advance(repeatedEventInterval - time.Second)
	record(0)
	wantLogged(test, output, start, firstCount)
	clock.advance(time.Second)
	record(0)
	record(0)
	wantLogged(test, output, start, firstCount, end)

	clock.advance(time.Second)
	record(2)
	wantLogged(test, output, start, firstCount, end, start)
}

// AC-11 (settled: one collection is one batch): a collection is split only
// if it would be larger than a message may be, here one of as many series as
// allowed, each as long as allowed. Every part fits, also with the largest
// batch number, and no sample is lost or moved.
func TestOnlyAnOversizedCollectionIsSplit(test *testing.T) {
	clock := newTestClock()
	for name, testCase := range map[string]struct {
		collection    []*agentprotocol.MetricSample
		wantPartCount int
	}{
		"empty":            {nil, 0},
		"usual":            {typicalCollection(80, clock.now()), 1},
		"most usual ones":  {typicalCollection(agentprotocol.MaximumSeriesPerAgent, clock.now()), 1},
		"most of the most": {largestCollection(agentprotocol.MaximumSeriesPerAgent, 0, clock.now()), 2},
	} {
		test.Run(name, func(test *testing.T) {
			for _, sample := range testCase.collection {
				if rejection := agentprotocol.CheckMetricSample(sample); rejection != "" {
					test.Fatalf("the hub would reject the sample: %s", rejection)
				}
			}
			buffer, _ := newTestBuffer(clock)
			buffer.Add(testCase.collection)
			if partCount := len(bufferedTimes(buffer)); partCount != testCase.wantPartCount {
				test.Errorf("the collection became %d batches, want %d", partCount, testCase.wantPartCount)
			}

			arrivedBatch := &agentprotocol.MetricBatch{}
			for element := buffer.batches.Front(); element != nil; element = element.Next() {
				part := batchIn(element).message(1<<64 - 1)
				if encodedBytes := proto.Size(part); encodedBytes > agentprotocol.MaximumMetricBatchBytes {
					test.Errorf("a part is %d bytes, over the limit", encodedBytes)
				}
				arrivedBatch.Samples = append(arrivedBatch.Samples, part.GetSamples()...)
			}
			if !proto.Equal(arrivedBatch, &agentprotocol.MetricBatch{Samples: testCase.collection}) {
				test.Error("the parts together aren't the collection")
			}
		})
	}
}

// AC-11: a batch of exactly the limit isn't split, and one a byte larger is.
func TestCollectionIsSplitOnlyPastTheLimit(test *testing.T) {
	clock := newTestClock()
	collection := largestCollection(400, 0, clock.now())
	batch := &agentprotocol.MetricBatch{BatchNumber: 1<<64 - 1, Samples: collection}
	for proto.Size(batch) > agentprotocol.MaximumMetricBatchBytes {
		batch.Samples = batch.Samples[:len(batch.Samples)-1]
	}
	// One more sample that fills the batch to the byte.
	remainingBytes := agentprotocol.MaximumMetricBatchBytes - proto.Size(batch)
	filler := proto.CloneOf(collection[0])
	for labelName, labelValue := range filler.GetLabels() {
		if excessBytes := proto.Size(&agentprotocol.MetricBatch{Samples: []*agentprotocol.MetricSample{filler}}) - remainingBytes; excessBytes >= len(labelValue) {
			delete(filler.Labels, labelName)
		}
	}
	nameBytes := len(filler.GetName()) + remainingBytes - proto.Size(&agentprotocol.MetricBatch{Samples: []*agentprotocol.MetricSample{filler}})
	if nameBytes < 1 {
		test.Fatalf("the filling sample needs a name of %d bytes", nameBytes)
	}
	filler.Name = strings.Repeat("f", nameBytes)
	batch.Samples = append(batch.Samples, filler)
	if encodedBytes := proto.Size(batch); encodedBytes != agentprotocol.MaximumMetricBatchBytes {
		test.Fatalf("the batch is %d bytes, want the limit", encodedBytes)
	}

	if partCount := len(splitCollection(batch.GetSamples())); partCount != 1 {
		test.Errorf("a batch of exactly the limit was split into %d", partCount)
	}
	filler.Name += "f"
	if partCount := len(splitCollection(batch.GetSamples())); partCount != 2 {
		test.Errorf("a batch a byte over the limit became %d parts, want 2", partCount)
	}
}

// AC-10: series that differ in any part are kept apart, and the order of a
// label map isn't such a part. The buffer keeps nothing of the caller's.
func TestBufferTellsSeriesApart(test *testing.T) {
	clock := newTestClock()
	buffer, _ := newTestBuffer(clock)
	sample := func(namespace, name string, labels map[string]string) *agentprotocol.MetricSample {
		return &agentprotocol.MetricSample{
			Namespace: namespace, Name: name, Labels: labels, TimestampUnixMilliseconds: clock.now().UnixMilli(), Value: 1,
		}
	}
	collection := []*agentprotocol.MetricSample{
		sample("core", "ab", nil),
		sample("corea", "b", nil),
		sample("core", "a", map[string]string{"b": "c"}),
		sample("core", "a", map[string]string{"c": "b"}),
		sample("core", "a", map[string]string{"b": "cd", "e": "f"}),
		sample("core", "a", map[string]string{"b": "c", "de": "f"}),
	}
	want := proto.CloneOf(&agentprotocol.MetricBatch{BatchNumber: 1, Samples: collection})
	for range 20 { // so that every order of a map's labels comes up
		buffer.Add(collection)
	}
	if len(buffer.series) != len(collection) {
		test.Errorf("the buffer holds %d series, want %d", len(buffer.series), len(collection))
	}
	for _, addedSample := range collection {
		addedSample.Value = 2
		if addedSample.Labels != nil {
			addedSample.Labels["b"] = "changed"
		}
	}
	if message := batchIn(buffer.batches.Front()).message(1); !proto.Equal(message, want) {
		test.Errorf("the batch is %v, want it as it was added: %v", message, want)
	}
	wantEstimateRight(test, buffer)
}
