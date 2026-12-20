// Package demo is the fake live source behind the demo screen
// (docs/specs/m1/ui-shell.md AC 14): a made-up machine whose CPU,
// temperatures, health and module events change every second, published on
// the live channel like real changes are, and readable whole over
// GET /api/v1/demo for a page's first values and the refetch after a
// reconnect.
//
// It's development-only, like the fixture pages: the hub runs it only when
// started with ELOHIM_DEMO=1, and it's removed (with the fixture pages)
// before the first deployment in M2. Start from NewSource.
package demo

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"elohim/internal/hub/live"
)

// MachineID is the made-up machine every demo topic is about.
const MachineID = "demo"

const (
	// tickInterval is how often the made-up machine changes.
	tickInterval = time.Second
	// historyTicks is how many samples of each series State holds: five
	// minutes, about one point per two pixels of the widest chart.
	historyTicks = 300
	// maxTicksPerWake caps how many missed ticks one wake-up publishes, so a
	// hub resumed after a laptop's sleep doesn't flood its clients.
	maxTicksPerWake = 5
	// eventEveryTicks is how often a module event happens.
	eventEveryTicks = 5
	// eventsKept is how many of the latest module events State holds.
	eventsKept = 10
	// cycleTicks is the length of one healthy-then-busy cycle; the machine
	// is busy (Warning) for the last busyTicks of it.
	cycleTicks = 30
	busyTicks  = 10
)

// Series the demo publishes, as live topics name them.
const (
	cpuSeries                 = "core.cpu_usage_ratio"
	temperatureSeries         = "core.temperature_celsius"
	temperatureHighSeries     = "core.temperature_high_celsius"
	temperatureCriticalSeries = "core.temperature_critical_celsius"
)

// Source is the fake live source. Its whole state is a function of the
// tick, the number of tickIntervals since start, so what State returns and
// what Run publishes always agree. It's safe for concurrent use: nothing in
// it changes after NewSource.
type Source struct {
	publisher live.Publisher
	logger    *slog.Logger
	// start is tick 0. NewSource puts it historyTicks before now, so the
	// first State already has five minutes of history.
	start time.Time
	// interval is tickInterval; tests lower it.
	interval time.Duration
	// now reads the clock; tests fix it.
	now func() time.Time
}

// NewSource returns a fake source that publishes through publisher, once
// Run is called. Call it only when the demo was asked for (ELOHIM_DEMO).
func NewSource(publisher live.Publisher, logger *slog.Logger) *Source {
	return &Source{
		publisher: publisher,
		logger:    logger,
		start:     time.Now().Add(-historyTicks * tickInterval),
		interval:  tickInterval,
		now:       time.Now,
	}
}

// Run publishes each tick's changes as it comes, until ctx ends: the CPU
// and temperature samples every tick, the machine's state when it changes,
// and a module event every few ticks. It returns once ctx has ended; the
// caller runs it in a goroutine and waits for it.
func (source *Source) Run(ctx context.Context) {
	ticker := time.NewTicker(source.interval)
	defer ticker.Stop()
	lastPublishedTick := source.tickAt(source.now())
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		// The ticker doesn't fire on tick boundaries, so a wake-up can find
		// no new tick, or (late) more than one.
		currentTick := source.tickAt(source.now())
		for tick := max(lastPublishedTick+1, currentTick-maxTicksPerWake+1); tick <= currentTick; tick++ {
			source.publishTick(tick)
		}
		lastPublishedTick = max(lastPublishedTick, currentTick)
	}
}

// State returns the made-up machine and fleet as they are now, in the shape
// GET /api/v1/demo serves.
func (source *Source) State() State {
	return source.stateAt(source.tickAt(source.now()))
}

func (source *Source) tickAt(moment time.Time) int {
	return int(moment.Sub(source.start) / source.interval)
}

// timeOf returns a tick's moment as Unix milliseconds, as samples carry it.
func (source *Source) timeOf(tick int) int64 {
	return source.start.Add(time.Duration(tick) * source.interval).UnixMilli()
}

// publishTick publishes what changed at tick.
func (source *Source) publishTick(tick int) {
	sampleTime := source.timeOf(tick)
	source.publish(live.Topic{Kind: live.MetricSamples, MachineID: MachineID, Series: cpuSeries},
		live.MetricSamplesData{Samples: []live.MetricSample{{Labels: map[string]string{}, Time: sampleTime, Value: cpuAt(tick)}}})

	temperatures := make([]live.MetricSample, 0, len(sensors))
	for _, sensor := range sensors {
		temperatures = append(temperatures, live.MetricSample{Labels: sensor.labels(), Time: sampleTime, Value: sensor.temperatureAt(tick)})
	}
	source.publish(live.Topic{Kind: live.MetricSamples, MachineID: MachineID, Series: temperatureSeries},
		live.MetricSamplesData{Samples: temperatures})

	if isBusy(tick) != isBusy(tick-1) {
		source.publish(live.Topic{Kind: live.MachineState, MachineID: MachineID}, live.ChangeData{})
	}

	if tick%eventEveryTicks == 0 {
		event := source.eventAt(tick / eventEveryTicks)
		source.publish(live.Topic{Kind: live.ModuleEvents, MachineID: MachineID},
			ModuleEventData{Module: event.Module, Event: event.Event, Time: event.Time, Summary: event.Summary})
	}
}

func (source *Source) publish(topic live.Topic, data any) {
	if publishError := source.publisher.Publish(topic, data); publishError != nil {
		// The data types here always encode as objects, so this is a bug;
		// the demo carries on with the next change.
		source.logger.Error("the demo couldn't publish a change", "kind", string(topic.Kind), "error", publishError)
	}
}

// ModuleEventData is a moduleEvents event's data (api/live.schema.json).
type ModuleEventData struct {
	Module  string `json:"module"`
	Event   string `json:"event"`
	Time    int64  `json:"time"`
	Summary string `json:"summary"`
}

// busyReason is why the made-up machine is in Warning while it's busy.
const busyReason = "CPU above 80% for the last few seconds"

// isBusy reports whether the made-up machine is busy (in Warning) at tick.
func isBusy(tick int) bool {
	return tick%cycleTicks >= cycleTicks-busyTicks
}

// cpuAt is the made-up machine's CPU use at tick: a few slow waves, which
// look like noise without needing a random source, and a jump while busy.
func cpuAt(tick int) float64 {
	tickPosition := float64(tick)
	usage := 0.32 + 0.08*math.Sin(tickPosition/23) + 0.05*math.Sin(tickPosition/5.3) + 0.03*math.Sin(tickPosition/1.7)
	if isBusy(tick) {
		usage += 0.5
	}
	return rounded(min(usage, 1))
}

// sensor is one of the made-up machine's temperature sensors.
type sensor struct {
	name, group                 string
	typical, high, critical     float64
	busyRise, waveOffsetRadians float64
}

var sensors = []sensor{
	{name: "Package id 0", group: "cpu", typical: 52, high: 80, critical: 100, busyRise: 15, waveOffsetRadians: 0},
	{name: "Core 0", group: "cpu", typical: 49, high: 80, critical: 100, busyRise: 13, waveOffsetRadians: 1.3},
	{name: "nvme0", group: "storage", typical: 41, high: 70, critical: 85, busyRise: 0, waveOffsetRadians: 2.1},
}

func (sensor sensor) labels() map[string]string {
	return map[string]string{"sensor": sensor.name, "group": sensor.group}
}

func (sensor sensor) temperatureAt(tick int) float64 {
	tickPosition := float64(tick)
	temperature := sensor.typical + 3*math.Sin(tickPosition/31+sensor.waveOffsetRadians) + math.Sin(tickPosition/4.1+sensor.waveOffsetRadians)
	if isBusy(tick) {
		temperature += sensor.busyRise
	}
	return rounded(temperature)
}

// rounded keeps three decimals: plenty for a percentage or a temperature,
// and the same on every platform (some fuse multiply-adds, which changes the
// last bits), so the state in web/e2e/fixtures matches what any build makes.
func rounded(value float64) float64 {
	return math.Round(value*1000) / 1000
}

// eventKinds are the module events the demo takes turns at; each summary
// takes the event's number.
var eventKinds = []struct{ module, event, summary string }{
	{"backup", "snapshot_taken", "Snapshot %d of /srv taken"},
	{"docker", "image_pulled", "Image pull %d finished"},
	{"updates", "check_finished", "Update check %d found nothing new"},
}

// eventAt returns the module event numbered number, which happens at tick
// number × eventEveryTicks.
func (source *Source) eventAt(number int) Event {
	kind := eventKinds[number%len(eventKinds)]
	return Event{
		ID:      fmt.Sprintf("event-%d", number),
		Module:  kind.module,
		Event:   kind.event,
		Summary: fmt.Sprintf(kind.summary, number),
		Time:    source.timeOf(number * eventEveryTicks),
	}
}
