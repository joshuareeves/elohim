package demo

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"elohim/api"
	"elohim/internal/hub/live"
	"elohim/internal/hub/strictjson"
)

// stateFixturePath is the demo's state at fixtureTick, which the end-to-end
// screenshot test serves in place of the running hub's (whose state changes
// every second): the screenshots then show what the source makes, frozen.
const stateFixturePath = "../../../web/e2e/fixtures/demo-state.json"

var updateStateFixture = flag.Bool("update", false, "rewrite "+stateFixturePath)

// fixtureEnd is the moment of fixtureTick in the state fixture: the moment
// web/src/fixtures/metricSeries.ts ends every fixture series at, which the
// screenshot test sets the browser's clock to.
var fixtureEnd = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// fixtureTick is busy, and has a module event, so the screenshots show a
// problem banner, Warning tints and both kinds of Needs attention entry.
const fixtureTick = historyTicks + 25

// published is one Publish call.
type published struct {
	topic live.Topic
	data  any
}

// recordingPublisher records what's published, and signals each call.
type recordingPublisher struct {
	// mutex guards calls.
	mutex sync.Mutex
	calls []published
	// notify gets a value after each call, if there's room.
	notify chan struct{}
}

func newRecordingPublisher() *recordingPublisher {
	return &recordingPublisher{notify: make(chan struct{}, 1)}
}

func (publisher *recordingPublisher) Publish(topic live.Topic, data any) error {
	publisher.mutex.Lock()
	publisher.calls = append(publisher.calls, published{topic: topic, data: data})
	publisher.mutex.Unlock()
	select {
	case publisher.notify <- struct{}{}:
	default:
	}
	return nil
}

func (publisher *recordingPublisher) recorded() []published {
	publisher.mutex.Lock()
	defer publisher.mutex.Unlock()
	return append([]published(nil), publisher.calls...)
}

// fixedSource is a source whose tick 0 is start, on a clock stopped at now.
func fixedSource(publisher live.Publisher, start, now time.Time) *Source {
	return &Source{
		publisher: publisher,
		logger:    slog.New(slog.DiscardHandler),
		start:     start,
		interval:  tickInterval,
		now:       func() time.Time { return now },
	}
}

func cpuTopic() live.Topic {
	return live.Topic{Kind: live.MetricSamples, MachineID: MachineID, Series: cpuSeries}
}

// ui-shell AC-14: State is the source's state at the clock's tick, with
// five minutes of history ending at it.
func TestStateHoldsHistoryEndingNow(test *testing.T) {
	start := fixtureEnd.Add(-fixtureTick * tickInterval)
	state := fixedSource(nil, start, fixtureEnd.Add(tickInterval/2)).State()

	cpu := state.Metrics[0]
	if cpu.Name != cpuSeries || len(cpu.Points) != historyTicks {
		test.Fatalf("first series %s with %d points, want %s with %d", cpu.Name, len(cpu.Points), cpuSeries, historyTicks)
	}
	last := cpu.Points[len(cpu.Points)-1]
	if last[0] != float64(fixtureEnd.UnixMilli()) || last[1] != cpuAt(fixtureTick) {
		test.Errorf("latest CPU point %v, want time %d and value %v", last, fixtureEnd.UnixMilli(), cpuAt(fixtureTick))
	}
	if got := len(state.Metrics); got != 1+3*len(sensors) {
		test.Errorf("%d series, want the CPU and three per sensor (%d)", got, 1+3*len(sensors))
	}
	if len(state.Events) != eventsKept || state.Events[0].ID != "event-65" {
		test.Errorf("events %+v, want %d, newest first, from event-65", state.Events, eventsKept)
	}
}

// ui-shell AC-14: while the made-up machine is busy, every panel that
// shows its health says so; otherwise only the fleet's standing problem
// shows.
func TestStateFollowsTheMachinesHealth(test *testing.T) {
	source := fixedSource(nil, fixtureEnd, fixtureEnd)
	busyTick, healthyTick := cycleTicks-1, cycleTicks
	if !isBusy(busyTick) || isBusy(healthyTick) {
		test.Fatal("the cycle's last tick should be busy and the next healthy")
	}

	busy := source.stateAt(busyTick)
	if busy.Banner == nil || len(busy.Overview.NeedsAttention) != 2 ||
		busy.Hosts[0].Health != stateWarning || busy.Hosts[0].HealthCause.Reason != busyReason {
		test.Errorf("busy state %+v, want a banner, two problems and the demo host in warning", busy)
	}
	if busiest := busy.Overview.HotSpots.CPU.Meter.Value; busiest != cpuAt(busyTick) || busiest < 0.8 {
		test.Errorf("busy CPU hot spot %v (CPU %v), want the CPU, above 80%%", busiest, cpuAt(busyTick))
	}

	healthy := source.stateAt(healthyTick)
	if healthy.Banner != nil || len(healthy.Overview.NeedsAttention) != 1 || healthy.Hosts[0].Health != stateHealthy || healthy.Hosts[0].HealthCause != nil {
		test.Errorf("healthy state %+v, want no banner, one problem and the demo host healthy", healthy)
	}
	for _, state := range []State{busy, healthy} {
		counted := Counts{Total: len(state.Hosts)}
		for _, host := range state.Hosts {
			switch host.Health {
			case stateCritical:
				counted.Critical++
			case stateWarning:
				counted.Warning++
			case stateInformational:
				counted.Informational++
			case stateHealthy:
				counted.Healthy++
			}
		}
		if state.Overview.Counts != counted {
			test.Errorf("counts %+v, want those of the hosts, %+v", state.Overview.Counts, counted)
		}
	}
}

// ui-shell AC-14: each tick publishes the CPU and temperature samples it
// adds to State, the machine's state when it changes, and every few ticks
// a module event, in the payloads api/live.schema.json defines.
func TestPublishTickPublishesWhatChanged(test *testing.T) {
	publisher := newRecordingPublisher()
	source := fixedSource(publisher, fixtureEnd, fixtureEnd)
	firstBusyTick := cycleTicks - busyTicks
	source.publishTick(firstBusyTick)

	calls := publisher.recorded()
	kinds := make([]live.TopicKind, 0, len(calls))
	for _, call := range calls {
		kinds = append(kinds, call.topic.Kind)
	}
	// The first busy tick is also a module event's (it's a multiple of eventEveryTicks).
	want := []live.TopicKind{live.MetricSamples, live.MetricSamples, live.MachineState, live.ModuleEvents}
	if len(kinds) != len(want) {
		test.Fatalf("published %v, want %v", kinds, want)
	}
	for kindIndex, kind := range want {
		if kinds[kindIndex] != kind {
			test.Fatalf("published %v, want %v", kinds, want)
		}
	}

	cpu, isSamples := calls[0].data.(live.MetricSamplesData)
	stateAtTick := source.stateAt(firstBusyTick)
	latest := stateAtTick.Metrics[0].Points[historyTicks-1]
	if !isSamples || calls[0].topic != cpuTopic() || cpu.Samples[0].Value != latest[1] || float64(cpu.Samples[0].Time) != latest[0] {
		test.Errorf("CPU sample %+v on %+v, want State's latest point %v", calls[0].data, calls[0].topic, latest)
	}
	if calls[2].data != (live.ChangeData{}) {
		test.Errorf("the change of state carries %+v, want nothing: the page refetches", calls[2].data)
	}
	if event, isEvent := calls[3].data.(ModuleEventData); !isEvent || event.Summary != stateAtTick.Events[0].Summary {
		test.Errorf("module event %+v, want State's newest, %+v", calls[3].data, stateAtTick.Events[0])
	}

	// A tick that changes neither state nor has an event publishes samples only.
	source.publishTick(firstBusyTick + 1)
	if got := len(publisher.recorded()) - len(calls); got != 2 {
		test.Errorf("a quiet tick published %d messages, want the 2 sample batches", got)
	}

	checkAgainstLiveSchema(test, publisher.recorded())
}

// checkAgainstLiveSchema checks every call, as the event the live channel
// would send for it, against api/live.schema.json's ServerMessage.
func checkAgainstLiveSchema(test *testing.T, calls []published) {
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
	for _, call := range calls {
		encoded, marshalError := json.Marshal(map[string]any{"type": "event", "topic": call.topic, "data": call.data})
		if marshalError != nil {
			test.Fatal(marshalError)
		}
		instance, decodeError := strictjson.Parse(encoded)
		if decodeError != nil {
			test.Fatal(decodeError)
		}
		if schemaError := serverMessage.Validate(instance); schemaError != nil {
			test.Errorf("%s doesn't match the live schema: %v", encoded, schemaError)
		}
	}
}

// ui-shell AC-14: Run publishes as the ticks pass and returns when its
// context ends. After the clock jumps (a laptop waking), it publishes only
// the latest few ticks rather than flood its clients with the rest.
func TestRunPublishesTheLatestTicksUntilStopped(test *testing.T) {
	publisher := newRecordingPublisher()
	// The first reading is tick 0; every later one is a thousand ticks on.
	var clockMutex sync.Mutex
	reading := time.Time{}
	source := fixedSource(publisher, fixtureEnd, fixtureEnd)
	source.interval = 10 * time.Millisecond
	source.now = func() time.Time {
		clockMutex.Lock()
		defer clockMutex.Unlock()
		if reading.IsZero() {
			reading = fixtureEnd
		} else {
			reading = reading.Add(1000 * source.interval)
		}
		return reading
	}

	runContext, stop := context.WithCancel(context.Background())
	defer stop()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		source.Run(runContext)
	}()
	select {
	case <-publisher.notify:
	case <-time.After(10 * time.Second):
		test.Fatal("Run published nothing within 10s")
	}
	stop()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		test.Fatal("Run didn't return within 10s of its context ending")
	}

	var cpuTimes []int64
	for _, call := range publisher.recorded() {
		if call.topic == cpuTopic() {
			cpuTimes = append(cpuTimes, call.data.(live.MetricSamplesData).Samples[0].Time)
		}
	}
	// The first wake-up reads tick 1000: it publishes ticks 996 to 1000 only.
	if len(cpuTimes) < maxTicksPerWake || cpuTimes[0] != source.timeOf(1000-maxTicksPerWake+1) ||
		cpuTimes[maxTicksPerWake-1] != source.timeOf(1000) {
		test.Errorf("CPU samples at %v, want the first wake-up's to be ticks %d to 1000", cpuTimes, 1000-maxTicksPerWake+1)
	}
}

// The state fixture the end-to-end screenshot test serves is the source's
// state at fixtureTick. Run with -update to rewrite it after changing what
// the source makes (then update the screenshot baselines too).
func TestStateFixtureIsCurrent(test *testing.T) {
	start := fixtureEnd.Add(-fixtureTick * tickInterval)
	encoded, marshalError := json.Marshal(fixedSource(nil, start, fixtureEnd).State())
	if marshalError != nil {
		test.Fatal(marshalError)
	}
	encoded = append(encoded, '\n')
	if *updateStateFixture {
		if writeError := os.WriteFile(stateFixturePath, encoded, 0o600); writeError != nil {
			test.Fatal(writeError)
		}
	}
	committed, readError := os.ReadFile(stateFixturePath)
	if readError != nil {
		test.Fatalf("reading the state fixture (go test ./internal/hub/demo -update writes it): %v", readError)
	}
	if !bytes.Equal(committed, encoded) {
		test.Errorf("%s is stale: run go test ./internal/hub/demo -update, then update the screenshot baselines", stateFixturePath)
	}
}
