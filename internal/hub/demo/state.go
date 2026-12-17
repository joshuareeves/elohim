package demo

import "fmt"

// State is everything the demo screen shows, as GET /api/v1/demo serves it
// (api/openapi.yaml, DemoState): each panel's binding picks its part with a
// JSON pointer, and the metrics panels read Metrics as the metrics store
// will answer them.
type State struct {
	Fleet Fleet `json:"fleet"`
	// Banner is set only while the made-up machine is busy.
	Banner         *Banner   `json:"banner,omitempty"`
	Hosts          []Host    `json:"hosts"`
	NeedsAttention []Problem `json:"needsAttention"`
	HotSpots       HotSpots  `json:"hotSpots"`
	// Events are the latest module events, newest first.
	Events  []Event  `json:"events"`
	Metrics []Series `json:"metrics"`
}

// Fleet counts the hosts by state.
type Fleet struct {
	Total    int `json:"total"`
	Down     int `json:"down"`
	Critical int `json:"critical"`
	Warning  int `json:"warning"`
}

// Banner is a problem to show at the top of the page.
type Banner struct {
	Message  string `json:"message"`
	Severity string `json:"severity"`
}

// Host is one host of the made-up fleet. The ratios and the temperature are
// zero, and so left out, for a host with no live data (a paused one).
type Host struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	State           string  `json:"state"`
	Reason          string  `json:"reason,omitempty"`
	Hardware        string  `json:"hardware"`
	OS              string  `json:"os"`
	CPU             float64 `json:"cpu,omitempty"`
	Memory          float64 `json:"memory,omitempty"`
	Disk            float64 `json:"disk,omitempty"`
	DiskState       string  `json:"diskState,omitempty"`
	Temperature     float64 `json:"temperature,omitempty"`
	UpdateAvailable bool    `json:"updateAvailable,omitempty"`
	ChipColor       string  `json:"chipColor"`
}

// Problem is one entry of Needs attention.
type Problem struct {
	Severity  string `json:"severity"`
	Reason    string `json:"reason"`
	Host      string `json:"host"`
	ChipColor string `json:"chipColor"`
	MachineID string `json:"machineId"`
}

// HotSpots are the busiest CPU, the fullest disk and the hottest sensor.
type HotSpots struct {
	CPU         HotSpot `json:"cpu"`
	Disk        HotSpot `json:"disk"`
	Temperature HotSpot `json:"temperature"`
}

// HotSpot is one of HotSpots: the value and the host it's on.
type HotSpot struct {
	Value     float64 `json:"value"`
	Host      string  `json:"host"`
	ChipColor string  `json:"chipColor"`
}

// Event is one module event, as the events table and code panel show it.
type Event struct {
	ID      string `json:"id"`
	Module  string `json:"module"`
	Event   string `json:"event"`
	Summary string `json:"summary"`
	// Time is when it happened, as Unix milliseconds.
	Time int64 `json:"time"`
}

// Series is one metric series of the made-up machine: its name, labels, and
// points as the metrics store returns them ([time, average, minimum,
// maximum], oldest first). A raw sample has all three values equal.
type Series struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
	Points [][4]float64      `json:"points"`
}

// The made-up machine's host entry, without what changes with the tick.
const (
	demoChipColor = "aqua"
	demoHardware  = "Made-up machine · 4 cores · 8 GiB"
	demoMemory    = 0.41
	demoDisk      = 0.37
)

// otherHosts are the rest of the made-up fleet, which never change: one of
// each kind of state a tile can show beside the made-up machine's.
var otherHosts = []Host{
	{
		ID: "nas", Name: "nas", State: "healthy", Hardware: "TrueNAS Mini · 4 cores · 16 GiB", OS: "TrueNAS SCALE 25.04",
		CPU: 0.12, Memory: 0.62, Disk: 0.71, Temperature: 44, ChipColor: "pink",
	},
	{
		ID: "docker1", Name: "docker1", State: "critical", Reason: "/var 93% full", Hardware: "Intel NUC · 8 cores · 32 GiB", OS: "Debian 13",
		CPU: 0.22, Memory: 0.55, Disk: 0.93, DiskState: "critical", Temperature: 48, UpdateAvailable: true, ChipColor: "violet",
	},
	{
		ID: "backup", Name: "backup", State: "off", Reason: "Paused since 3 March", Hardware: "Raspberry Pi 4 · 4 cores · 4 GiB", OS: "Raspberry Pi OS 13",
		ChipColor: "teal",
	},
}

// stateAt builds the State at tick.
func (source *Source) stateAt(tick int) State {
	busy := isBusy(tick)
	demoHost := Host{
		ID: MachineID, Name: MachineID, State: "healthy", Hardware: demoHardware, OS: "Debian 13",
		CPU: cpuAt(tick), Memory: demoMemory, Disk: demoDisk, Temperature: sensors[0].temperatureAt(tick), ChipColor: demoChipColor,
	}
	state := State{
		Fleet:          Fleet{Total: len(otherHosts) + 1, Critical: 1},
		Hosts:          make([]Host, 0, len(otherHosts)+1),
		NeedsAttention: []Problem{{Severity: "critical", Reason: "/var 93% full", Host: "docker1", ChipColor: "violet", MachineID: "docker1"}},
		HotSpots: HotSpots{
			// The made-up machine always works hardest and runs hottest.
			CPU:         HotSpot{Value: demoHost.CPU, Host: MachineID, ChipColor: demoChipColor},
			Disk:        HotSpot{Value: 0.93, Host: "docker1", ChipColor: "violet"},
			Temperature: HotSpot{Value: demoHost.Temperature, Host: MachineID, ChipColor: demoChipColor},
		},
		Events:  source.eventsUpTo(tick),
		Metrics: source.seriesUpTo(tick),
	}
	if busy {
		demoHost.State, demoHost.Reason = "warning", busyReason
		state.Fleet.Warning = 1
		state.Banner = &Banner{Message: fmt.Sprintf("%s is busy: %s.", MachineID, busyReason), Severity: "warning"}
		state.NeedsAttention = append(state.NeedsAttention,
			Problem{Severity: "warning", Reason: busyReason, Host: MachineID, ChipColor: demoChipColor, MachineID: MachineID})
	}
	state.Hosts = append(state.Hosts, demoHost)
	state.Hosts = append(state.Hosts, otherHosts...)
	return state
}

// eventsUpTo returns the latest eventsKept module events at tick, newest
// first.
func (source *Source) eventsUpTo(tick int) []Event {
	latestEventNumber := tick / eventEveryTicks
	events := make([]Event, 0, eventsKept)
	for number := latestEventNumber; number > latestEventNumber-eventsKept && number >= 0; number-- {
		events = append(events, source.eventAt(number))
	}
	return events
}

// seriesUpTo returns the made-up machine's series at tick: historyTicks
// samples of the CPU and of each sensor, and each sensor's high and
// critical marks, which never change, as one point at tick.
func (source *Source) seriesUpTo(tick int) []Series {
	firstTick := tick - historyTicks + 1
	cpu := Series{Name: cpuSeries, Labels: map[string]string{}, Points: make([][4]float64, 0, historyTicks)}
	for sampleTick := firstTick; sampleTick <= tick; sampleTick++ {
		cpu.Points = append(cpu.Points, source.point(sampleTick, cpuAt(sampleTick)))
	}
	allSeries := make([]Series, 0, 1+3*len(sensors))
	allSeries = append(allSeries, cpu)
	for _, sensor := range sensors {
		temperatures := Series{Name: temperatureSeries, Labels: sensor.labels(), Points: make([][4]float64, 0, historyTicks)}
		for sampleTick := firstTick; sampleTick <= tick; sampleTick++ {
			temperatures.Points = append(temperatures.Points, source.point(sampleTick, sensor.temperatureAt(sampleTick)))
		}
		allSeries = append(allSeries,
			temperatures,
			Series{Name: temperatureHighSeries, Labels: sensor.labels(), Points: [][4]float64{source.point(tick, sensor.high)}},
			Series{Name: temperatureCriticalSeries, Labels: sensor.labels(), Points: [][4]float64{source.point(tick, sensor.critical)}},
		)
	}
	return allSeries
}

// point is a raw sample as a metrics point: average, minimum and maximum
// all the value.
func (source *Source) point(tick int, value float64) [4]float64 {
	return [4]float64{float64(source.timeOf(tick)), value, value, value}
}
