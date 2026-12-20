package agents

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"elohim/api"
	"elohim/internal/hub/history"
	"elohim/internal/hub/live"
	"elohim/internal/hub/strictjson"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/host-screens, "Live updates (d)": what of the stored
// samples is published, and when.

// publishedEvent is one event a recordingPublisher was given.
type publishedEvent struct {
	topic live.Topic
	data  any
}

// recordingPublisher is a live.Publisher that remembers its events. Set
// beforePublish before it is used.
type recordingPublisher struct {
	// beforePublish, when it isn't nil, runs first in every Publish, which
	// fails with its error.
	beforePublish func() error

	mutex  sync.Mutex // guards events
	events []publishedEvent
}

func (publisher *recordingPublisher) Publish(topic live.Topic, data any) error {
	if publisher.beforePublish != nil {
		if publishError := publisher.beforePublish(); publishError != nil {
			return publishError
		}
	}
	publisher.mutex.Lock()
	defer publisher.mutex.Unlock()
	publisher.events = append(publisher.events, publishedEvent{topic: topic, data: data})
	return nil
}

// recorded returns the events published so far.
func (publisher *recordingPublisher) recorded() []publishedEvent {
	publisher.mutex.Lock()
	defer publisher.mutex.Unlock()
	return slices.Clone(publisher.events)
}

// sampleTimes returns the times of the samples published so far, in order.
func (publisher *recordingPublisher) sampleTimes() []int64 {
	var times []int64
	for _, event := range publisher.recorded() {
		for _, sample := range event.data.(live.MetricSamplesData).Samples {
			times = append(times, sample.Time)
		}
	}
	return times
}

// loadSample is a sample of core.load_average, which has no labels.
func loadSample(sampleTime time.Time) *agentprotocol.MetricSample {
	return &agentprotocol.MetricSample{
		Namespace: "core", Name: "load_average", TimestampUnixMilliseconds: sampleTime.UnixMilli(), Value: 1.5,
	}
}

// What is new is published once it is stored, and before the agent is told:
// here storing and publishing take a second each, and the answer comes after
// both. Nothing is published of a batch that is rejected or whose write fails.
func TestSamplesArePublishedBetweenStoringAndAcknowledging(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		startedAt := time.Now()
		var storeError error
		store := &fakeMetricsStore{beforeWrite: func(context.Context) error {
			time.Sleep(time.Second)
			return storeError
		}}
		publisher := &recordingPublisher{beforePublish: func() error {
			if len(store.recordedWrites()) != 1 {
				test.Error("samples are published that aren't stored yet")
			}
			time.Sleep(time.Second)
			return nil
		}}
		readySignal := make(chan struct{})
		outcome := make(chan error, 2)
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			<-readySignal
			if storeError != nil {
				return untilHubEnds(stream) // the stream after the failed write
			}
			outcome <- errors.Join(
				exchange(stream, 1, nil, rejectedResult),
				exchange(stream, 2, []*agentprotocol.MetricSample{loadSample(startedAt)}, acceptedResult),
			)
			if elapsed := time.Since(startedAt); elapsed != 2*time.Second {
				test.Errorf("the batch was acknowledged after %v, want 2s: once it is stored and published", elapsed)
			}
			storeError = errors.New("the disk is full")
			outcome <- sendBatch(stream, 3, []*agentprotocol.MetricSample{loadSample(time.Now())})
			return untilHubEnds(stream)
		}}
		hub := startStreaming(test, fake, store)
		hub.dialer.samplePublisher = newSamplePublisher(publisher)
		close(readySignal)
		if streamError := errors.Join(<-outcome, <-outcome); streamError != nil {
			test.Fatal(streamError)
		}
		time.Sleep(time.Minute)

		want := []publishedEvent{{
			topic: live.Topic{Kind: live.MetricSamples, MachineID: testMachineID, Series: "core.load_average"},
			data:  live.MetricSamplesData{Samples: []live.MetricSample{{Labels: map[string]string{}, Time: startedAt.UnixMilli(), Value: 1.5}}},
		}}
		if events := publisher.recorded(); !reflect.DeepEqual(events, want) {
			test.Errorf("published %+v, want %+v", events, want)
		}
	})
}

// Only what the store says it stored is published, and only that counts as the
// newest published: a dropped sample with a later time doesn't hold back the
// stored one after it.
func TestDroppedSamplesArentPublished(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		now := time.Now()
		store := &fakeMetricsStore{drops: history.Drops{TooFarAheadCount: 1}}
		publisher := &recordingPublisher{}
		readySignal := make(chan struct{})
		outcome := make(chan error, 1)
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			<-readySignal
			outcome <- errors.Join(
				exchange(stream, 1, []*agentprotocol.MetricSample{loadSample(now.Add(50 * time.Second))}, acceptedResult),
				exchange(stream, 2, []*agentprotocol.MetricSample{loadSample(now.Add(40 * time.Second)), loadSample(now)}, acceptedResult),
			)
			return untilHubEnds(stream)
		}}
		hub := startStreaming(test, fake, store)
		hub.dialer.samplePublisher = newSamplePublisher(publisher)
		close(readySignal)
		if streamError := <-outcome; streamError != nil {
			test.Fatal(streamError)
		}

		if times := publisher.sampleTimes(); !slices.Equal(times, []int64{now.UnixMilli()}) {
			test.Errorf("published samples of %v, want the stored one of %d", times, now.UnixMilli())
		}
	})
}

// A failure to publish holds up neither the batch nor its acknowledgement, and
// is logged once for the batch, however many events it had.
func TestFailureToPublishHoldsUpNoBatch(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		store := &fakeMetricsStore{}
		readySignal := make(chan struct{})
		outcome := make(chan error, 1)
		fake := &fakeAgent{streamMetrics: func(stream agentMetricStream) error {
			<-readySignal
			samples := append(collectionAt(1, time.Now()), loadSample(time.Now()))
			outcome <- exchange(stream, 1, samples, acceptedResult)
			return untilHubEnds(stream)
		}}
		hub := startStreaming(test, fake, store)
		hub.dialer.samplePublisher = newSamplePublisher(&recordingPublisher{beforePublish: func() error { return live.ErrClosed }})
		close(readySignal)
		if streamError := <-outcome; streamError != nil {
			test.Fatal(streamError)
		}
		if count := strings.Count(hub.logs.String(), "publishing new metric samples failed"); count != 1 {
			test.Errorf("the failure is logged %d times, want once:\n%s", count, hub.logs.String())
		}
	})
}

// Which stored samples are new: those no older than the newest one published
// before their batch, and taken in the last minute by the machine's clock.
func TestOnlyNewSamplesArePublished(test *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	// Each batch is given as the ages of its samples by the hub's clock.
	for name, testCase := range map[string]struct {
		clockOffset time.Duration
		batches     [][]time.Duration
		wantAges    []time.Duration
	}{
		"a collection in two batches":       {batches: [][]time.Duration{{0}, {0}}, wantAges: []time.Duration{0, 0}},
		"two collections in one batch":      {batches: [][]time.Duration{{15 * time.Second, 0}}, wantAges: []time.Duration{15 * time.Second, 0}},
		"the newer one first in a batch":    {batches: [][]time.Duration{{0, 15 * time.Second}}, wantAges: []time.Duration{0, 15 * time.Second}},
		"an older one in a later batch":     {batches: [][]time.Duration{{0}, {time.Millisecond}, {0}}, wantAges: []time.Duration{0, 0}},
		"a minute old":                      {batches: [][]time.Duration{{time.Minute}}, wantAges: []time.Duration{time.Minute}},
		"a millisecond over a minute old":   {batches: [][]time.Duration{{time.Minute + time.Millisecond}}},
		"a backfill, oldest first":          {batches: [][]time.Duration{{time.Hour, 2 * time.Minute}, {30 * time.Second}}, wantAges: []time.Duration{30 * time.Second}},
		"a clock that is behind":            {clockOffset: -time.Hour, batches: [][]time.Duration{{time.Hour + time.Minute}}, wantAges: []time.Duration{time.Hour + time.Minute}},
		"a clock that is behind, too old":   {clockOffset: -time.Hour, batches: [][]time.Duration{{time.Hour + time.Minute + time.Millisecond}}},
		"a clock that is ahead, too old":    {clockOffset: 50 * time.Second, batches: [][]time.Duration{{11 * time.Second}}},
		"a clock that is ahead, just taken": {clockOffset: 50 * time.Second, batches: [][]time.Duration{{-50 * time.Second}}, wantAges: []time.Duration{-50 * time.Second}},
	} {
		test.Run(name, func(test *testing.T) {
			recorder := &recordingPublisher{}
			publisher := newSamplePublisher(recorder)
			publisher.setClockOffset(testMachineID, testCase.clockOffset.Milliseconds())
			// Another machine's samples don't count for this one.
			publisher.publish("machine-2", []*agentprotocol.MetricSample{loadSample(now.Add(time.Minute))}, now, slog.New(slog.DiscardHandler))
			publishedBeforeCount := len(recorder.sampleTimes())
			for _, ages := range testCase.batches {
				batch := make([]*agentprotocol.MetricSample, 0, len(ages))
				for _, age := range ages {
					batch = append(batch, loadSample(now.Add(-age)))
				}
				publisher.publish(testMachineID, batch, now, slog.New(slog.DiscardHandler))
			}

			wantTimes := make([]int64, 0, len(testCase.wantAges))
			for _, age := range testCase.wantAges {
				wantTimes = append(wantTimes, now.Add(-age).UnixMilli())
			}
			if times := recorder.sampleTimes()[publishedBeforeCount:]; !slices.Equal(times, wantTimes) {
				test.Errorf("published samples of %v, want %v", times, wantTimes)
			}
		})
	}
}

// The machine's clock is known from its first answered heartbeat, before its
// metrics are: the first samples of a machine whose clock is an hour behind are
// published.
func TestClockOffsetOfAHeartbeatCountsForSamples(test *testing.T) {
	hub := startTestHub(test)
	listener, port := listenLoopback(test)
	issued := hub.register(test, "127.0.0.1", port)
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, issued.Token)
	agentNow := func() time.Time { return hub.clock.now().Add(-time.Hour) }
	running := serveAgentWith(test, stateDirectory, listener, testMachineDetails, agentNow)

	running.metrics.Add([]*agentprotocol.MetricSample{loadSample(agentNow())})

	hub.eventually(test, "the sample is published", func() bool {
		return slices.Equal(hub.livePublisher.sampleTimes(), []int64{agentNow().UnixMilli()})
	})
	if machineID := hub.livePublisher.recorded()[0].topic.MachineID; machineID != issued.MachineID {
		test.Errorf("published for machine %s, want %s", machineID, issued.MachineID)
	}
}

// A batch has one event for each series name, with at most 256 samples; every
// one is what live.schema.json has for it.
func TestBatchHasOneEventForEachSeriesName(test *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	recorder := &recordingPublisher{}
	batch := slices.Concat(
		[]*agentprotocol.MetricSample{loadSample(now.Add(-time.Second))}, collectionAt(600, now), []*agentprotocol.MetricSample{loadSample(now)})

	newSamplePublisher(recorder).publish(testMachineID, batch, now, slog.New(slog.DiscardHandler))

	type eventSize struct {
		series      string
		sampleCount int
	}
	sizes := make([]eventSize, 0, 4)
	for _, event := range recorder.recorded() {
		sizes = append(sizes, eventSize{event.topic.Series, len(event.data.(live.MetricSamplesData).Samples)})
		checkAgainstLiveSchema(test, event)
	}
	const networkSeries = "core.network_transmit_bytes_per_second"
	want := []eventSize{{"core.load_average", 2}, {networkSeries, 256}, {networkSeries, 256}, {networkSeries, 88}}
	if !slices.Equal(sizes, want) {
		test.Errorf("the events are %v, want %v", sizes, want)
	}
}

// checkAgainstLiveSchema checks event, as the live channel sends it, against
// live.schema.json's ServerMessage.
func checkAgainstLiveSchema(test *testing.T, event publishedEvent) {
	test.Helper()
	document, parseError := strictjson.Parse(api.LiveSchema())
	if parseError != nil {
		test.Fatal(parseError)
	}
	compiler := jsonschema.NewCompiler()
	if addError := compiler.AddResource("urn:live.schema.json", document); addError != nil {
		test.Fatal(addError)
	}
	serverMessage, compileError := compiler.Compile("urn:live.schema.json#/$defs/ServerMessage")
	if compileError != nil {
		test.Fatal(compileError)
	}
	encoded, marshalError := json.Marshal(map[string]any{"type": "event", "topic": event.topic, "data": event.data})
	if marshalError != nil {
		test.Fatal(marshalError)
	}
	instance, decodeError := strictjson.Parse(encoded)
	if decodeError != nil {
		test.Fatal(decodeError)
	}
	if schemaError := serverMessage.Validate(instance); schemaError != nil {
		test.Errorf("an event of %s doesn't match the live schema: %v", event.topic.Series, schemaError)
	}
}
