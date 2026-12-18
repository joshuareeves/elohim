package agents

import (
	"log/slog"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"elohim/internal/hub/history"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/metrics-store; AC numbers refer to it.

var batchTime = time.Date(2026, time.March, 14, 15, 33, 21, 0, time.UTC)

// sampleWith is a sample that keeps to every limit, changed by change.
func sampleWith(change func(sample *agentprotocol.MetricSample)) *agentprotocol.MetricSample {
	sample := collectionAt(1, batchTime)[0]
	change(sample)
	return sample
}

// flawedSamples holds, for each reason but the two that are about the number
// of samples, a sample that is rejected for it.
func flawedSamples() map[machines.MetricRejectionReason]*agentprotocol.MetricSample {
	tooManyLabels := map[string]string{}
	for labelName := 'a'; labelName < 'a'+agentprotocol.MaximumLabelsPerSeries+1; labelName++ {
		tooManyLabels[string(labelName)] = "value"
	}
	return map[machines.MetricRejectionReason]*agentprotocol.MetricSample{
		"namespaceTooLong": sampleWith(func(sample *agentprotocol.MetricSample) { sample.Namespace = strings.Repeat("n", 33) }),
		"namespaceInvalid": sampleWith(func(sample *agentprotocol.MetricSample) { sample.Namespace = "Core" }),
		"nameTooLong":      sampleWith(func(sample *agentprotocol.MetricSample) { sample.Name = strings.Repeat("n", 129) }),
		"nameInvalid":      sampleWith(func(sample *agentprotocol.MetricSample) { sample.Name = "cpu-usage" }),
		"tooManyLabels":    sampleWith(func(sample *agentprotocol.MetricSample) { sample.Labels = tooManyLabels }),
		"labelNameTooLong": sampleWith(func(sample *agentprotocol.MetricSample) {
			sample.Labels = map[string]string{strings.Repeat("n", 65): "value"}
		}),
		"labelNameInvalid":  sampleWith(func(sample *agentprotocol.MetricSample) { sample.Labels = map[string]string{"": "value"} }),
		"labelValueEmpty":   sampleWith(func(sample *agentprotocol.MetricSample) { sample.Labels = map[string]string{"mount": ""} }),
		"labelValueTooLong": sampleWith(func(sample *agentprotocol.MetricSample) { sample.Labels["interface"] = strings.Repeat("v", 257) }),
		"labelValueForbiddenCharacter": sampleWith(func(sample *agentprotocol.MetricSample) {
			sample.Labels["interface"] = "eth0\n"
		}),
		"valueNotFinite": sampleWith(func(sample *agentprotocol.MetricSample) { sample.Value = math.NaN() }),
	}
}

// AC-3: a batch is accepted with 1 to 2,000 samples that each keep to the
// limits, and otherwise rejected whole, with the reason: also when only its
// last sample is at fault. A rejected batch that waits keeps no samples.
func TestBatchIsRejectedForWhatItsContentDecides(test *testing.T) {
	for _, testCase := range []struct {
		name    string
		samples []*agentprotocol.MetricSample
		want    machines.MetricRejectionReason
	}{
		{"no samples", nil, "emptyBatch"},
		{"one sample", collectionAt(1, batchTime), ""},
		{"2,000 samples", collectionAt(2000, batchTime), ""},
		{"2,001 samples", collectionAt(2001, batchTime), "tooManySamples"},
		{"2,001 empty samples", make([]*agentprotocol.MetricSample, 2001), "tooManySamples"},
	} {
		batch := newReceivedBatch(&agentprotocol.MetricBatch{BatchNumber: 7, Samples: testCase.samples}, 0)
		if batch.rejection != testCase.want || batch.number != 7 || batch.sampleCount != len(testCase.samples) {
			test.Errorf("%s: rejected for %q as number %d with %d samples, want %q", testCase.name, batch.rejection, batch.number, batch.sampleCount, testCase.want)
		}
		if wantKept := testCase.want == ""; (batch.samples != nil) != wantKept {
			test.Errorf("%s: %d samples are kept, want them only if the batch is accepted", testCase.name, len(batch.samples))
		}
	}
	for want, flawedSample := range flawedSamples() {
		samples := append(collectionAt(1999, batchTime), flawedSample)
		if rejection := checkBatch(&agentprotocol.MetricBatch{Samples: samples}); rejection != want {
			test.Errorf("a batch whose last sample is at fault is rejected for %q, want %q", rejection, want)
		}
	}
}

// AC-3: whatever bytes an agent sends as a batch, the hub either can't decode
// them, which ends the stream, or decides about them without a panic: it
// accepts exactly the batches of 1 to 2,000 samples that each pass the check
// shared with the agent.
func FuzzMetricBatch(fuzz *testing.F) {
	addBatch := func(samples ...*agentprotocol.MetricSample) {
		encoded, encodeError := proto.Marshal(&agentprotocol.MetricBatch{BatchNumber: math.MaxUint64, Samples: samples})
		if encodeError != nil {
			fuzz.Fatal(encodeError)
		}
		fuzz.Add(encoded)
	}
	addBatch()
	addBatch(collectionAt(3, batchTime)...)
	addBatch(sampleWith(func(sample *agentprotocol.MetricSample) { sample.TimestampUnixMilliseconds = math.MinInt64 }))
	for _, flawedSample := range flawedSamples() {
		addBatch(append(collectionAt(1, batchTime), flawedSample)...)
	}
	// An empty sample takes two bytes.
	fuzz.Add(slices.Repeat([]byte{0x12, 0x00}, 2000))
	fuzz.Add(slices.Repeat([]byte{0x12, 0x00}, 2001))
	// A namespace that isn't UTF-8, a length past the end, a field no version
	// has, and a label map with the same name twice.
	fuzz.Add([]byte{0x12, 0x03, 0x0a, 0x01, 0xff})
	fuzz.Add([]byte{0x12, 0xff, 0xff, 0xff, 0xff, 0x0f})
	fuzz.Add([]byte{0xfa, 0x3f, 0x01, 0x00})
	fuzz.Add([]byte("\x12\x1a\x0a\x01c\x12\x01n\x1a\x06\x0a\x01a\x12\x01b\x1a\x06\x0a\x01a\x12\x01c"))

	fuzz.Fuzz(func(test *testing.T, encoded []byte) {
		var message agentprotocol.MetricBatch
		if decodeError := proto.Unmarshal(encoded, &message); decodeError != nil {
			return
		}
		wantAccepted := len(message.GetSamples()) >= 1 && len(message.GetSamples()) <= 2000
		for _, sample := range message.GetSamples() {
			wantAccepted = wantAccepted && agentprotocol.CheckMetricSample(sample) == ""
		}
		batch := newReceivedBatch(&message, len(encoded))
		if isAccepted := batch.rejection == ""; isAccepted != wantAccepted {
			test.Errorf("a batch of %d samples is rejected for %q, want it accepted: %v", len(message.GetSamples()), batch.rejection, wantAccepted)
		}
		if batch.rejection != "" && batch.samples != nil {
			test.Error("a rejected batch keeps its samples")
		}
	})
}

// AC-6 (settled: the rate limit): 2,000 samples a second, with one second's
// worth saved up at most, and at least 80 counted for each batch. A batch of
// more than 2,000 counts as 2,000.
func TestSampleLimiterSpreadsBatches(test *testing.T) {
	now := batchTime
	limiter := &sampleLimiter{}
	charge := func(sampleCount int, want time.Duration) {
		test.Helper()
		if delay := limiter.charge(receivedBatch{sampleCount: sampleCount}, now); delay != want {
			test.Errorf("a batch of %d samples waits %v, want %v", sampleCount, delay, want)
		}
	}
	charge(1500, 0)
	charge(500, 0)
	charge(1, 40*time.Millisecond) // counted as 80
	charge(0, 80*time.Millisecond)
	charge(2000, 1080*time.Millisecond)
	now = now.Add(1080 * time.Millisecond)
	charge(80, 40*time.Millisecond)

	// A day without samples saves up no more than a second does.
	now = now.Add(24 * time.Hour)
	charge(2000, 0)
	charge(400_000, time.Second)
	now = now.Add(time.Second)
	charge(100, 50*time.Millisecond)
}

// AC-6 (settled: the rate limit): a batch also counts for its size, the
// largest for a second's worth. A collection of a machine with 80 series,
// with names and labels of the usual length, still counts for its samples.
func TestSampleLimiterCountsTheSizeOfABatch(test *testing.T) {
	collection := &agentprotocol.MetricBatch{Samples: collectionAt(80, batchTime)}
	for _, testCase := range []struct {
		name  string
		batch receivedBatch
		want  time.Duration
	}{
		{"one sample in 1 MiB", receivedBatch{sampleCount: 1, encodedByteCount: 1024 * 1024}, time.Second},
		{"one sample in 256 KiB", receivedBatch{sampleCount: 1, encodedByteCount: 256 * 1024}, 250 * time.Millisecond},
		{"2,000 samples in 1 MiB", receivedBatch{sampleCount: 2000, encodedByteCount: 1024 * 1024}, time.Second},
		{"a collection", newReceivedBatch(collection, proto.Size(collection)), 40 * time.Millisecond},
	} {
		limiter := &sampleLimiter{paidUntil: batchTime}
		if delay := limiter.charge(testCase.batch, batchTime); delay != testCase.want {
			test.Errorf("%s waits %v, want %v", testCase.name, delay, testCase.want)
		}
	}
}

// AC-7: what wasn't stored is counted per machine and reason, with the time
// it happened last. A reason that hasn't happened has no count, and a machine
// with none isn't in the snapshot, which later changes don't reach.
func TestMetricCountersCountByMachineAndReason(test *testing.T) {
	counters := newMetricCounters()
	later := batchTime.Add(time.Minute)
	counters.countBatch("sound", "", history.Drops{}, batchTime)
	counters.countBatch("first", "", history.Drops{TooOldCount: 1, TooFarAheadCount: 2, OverSeriesLimitCount: 3, RepeatedCount: 4, TooFrequentCount: 5}, batchTime)
	counters.countBatch("first", "", history.Drops{RepeatedCount: 80}, later)
	counters.countBatch("first", machines.RejectionEmptyBatch, history.Drops{}, batchTime)
	counters.countBatch("second", machines.RejectionEmptyBatch, history.Drops{}, batchTime)
	counters.countBatch("second", machines.RejectionEmptyBatch, history.Drops{}, later)
	snapshot := counters.snapshot()
	counters.countBatch("first", machines.RejectionEmptyBatch, history.Drops{RepeatedCount: 1}, later)

	if len(snapshot) != 2 {
		test.Fatalf("counts of %d machines, want 2", len(snapshot))
	}
	wantCounts(test, snapshot["first"],
		map[machines.MetricRejectionReason]machines.MetricCount{"emptyBatch": {Count: 1, LastAt: batchTime}},
		map[machines.MetricDropReason]machines.MetricCount{
			"tooOld": {Count: 1, LastAt: batchTime}, "tooFarAhead": {Count: 2, LastAt: batchTime}, "overSeriesLimit": {Count: 3, LastAt: batchTime},
			"repeated": {Count: 84, LastAt: later}, "tooFrequent": {Count: 5, LastAt: batchTime},
		})
	wantCounts(test, snapshot["second"],
		map[machines.MetricRejectionReason]machines.MetricCount{"emptyBatch": {Count: 2, LastAt: later}}, nil)
}

// AC-3 (settled: logging): a reason is logged when it starts, counted at most
// once a minute while it goes on, and once when it has ended, whatever other
// reasons occur meanwhile.
func TestRejectionsAreLoggedAtMostOnceAMinutePerReason(test *testing.T) {
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	memory := newMetricMemory()
	now := batchTime
	for range 8 { // two minutes
		memory.logRejections("nameInvalid", now, logger)
		memory.logRejections("emptyBatch", now, logger)
		now = now.Add(15 * time.Second)
	}
	for range 4 {
		memory.logRejections("", now, logger)
		memory.logRejections("nameInvalid", now, logger)
		now = now.Add(15 * time.Second)
	}
	for _, reason := range []string{"nameInvalid", "emptyBatch"} {
		wantEndCount := 0
		if reason == "emptyBatch" {
			wantEndCount = 1
		}
		for message, wantLineCount := range map[string]int{
			"rejecting metric batches": 1, "still rejecting metric batches": 2 - wantEndCount, "no longer rejecting metric batches": wantEndCount,
		} {
			lineCount := 0
			for line := range strings.Lines(logs.String()) {
				if strings.Contains(line, `"msg":"`+message+`"`) && strings.Contains(line, `"reason":"`+reason+`"`) {
					lineCount++
				}
			}
			if lineCount != wantLineCount {
				test.Errorf("%q is logged %d times for %s, want %d:\n%s", message, lineCount, reason, wantLineCount, logs.String())
			}
		}
	}
}

// countingHandler counts the loggers that are made from it with an attribute.
type countingHandler struct {
	slog.Handler
	loggerCount *int
}

func (handler countingHandler) WithAttrs([]slog.Attr) slog.Handler {
	*handler.loggerCount++
	return handler
}

// AC-3 (settled: logging): a batch that leads to no line costs no logger,
// whatever was rejected before it. Every batch of a flood comes by here.
func TestBatchWithoutAnythingToLogMakesNoLogger(test *testing.T) {
	loggerCount := 0
	logger := slog.New(countingHandler{Handler: slog.DiscardHandler, loggerCount: &loggerCount})
	memory := newMetricMemory()
	for range 3 {
		memory.logRejections("nameInvalid", batchTime, logger)
		memory.logRejections("emptyBatch", batchTime, logger)
		memory.logRejections("", batchTime, logger)
	}
	if loggerCount != 2 {
		test.Errorf("%d loggers were made, want one for each of the two reasons' first lines", loggerCount)
	}
}
