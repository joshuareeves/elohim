package demo

import "fmt"

// State is everything the demo screen shows, as GET /api/v1/demo serves it
// (api/openapi.yaml, DemoState): each panel's binding picks its part with a
// JSON pointer, and the metrics panels read Metrics as the metrics store
// will answer them.
type State struct {
	Overview Overview `json:"overview"`
	// Banner is set only while the made-up machine is busy.
	Banner *Banner `json:"banner,omitempty"`
	Hosts  []Host  `json:"hosts"`
	// Events are the latest module events, newest first.
	Events  []Event  `json:"events"`
	Metrics []Series `json:"metrics"`
}

// Overview sums up the made-up fleet, as the API's Overview does.
type Overview struct {
	Counts         Counts    `json:"counts"`
	NeedsAttention []Problem `json:"needsAttention"`
	HotSpots       HotSpots  `json:"hotSpots"`
	// MetricsUnavailable is always false: nothing made up is ever missing.
	MetricsUnavailable bool `json:"metricsUnavailable"`
}

// Counts are the hosts by state.
type Counts struct {
	Total         int `json:"total"`
	Down          int `json:"down"`
	Critical      int `json:"critical"`
	Warning       int `json:"warning"`
	Informational int `json:"informational"`
	Healthy       int `json:"healthy"`
}

// Banner is a problem to show at the top of the page.
type Banner struct {
	Message  string `json:"message"`
	Severity string `json:"severity"`
}

// Host is one host of the made-up fleet, with the fields of the API's Machine
// that the host list shows.
type Host struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Address     string `json:"address"`
	Platform    string `json:"platform"`
	ChipColor   string `json:"chipColor"`
	Icon        string `json:"icon"`
	Health      string `json:"health"`
	// HealthCause is nil for a healthy host.
	HealthCause      *HealthCause `json:"healthCause,omitempty"`
	Agent            AgentReport  `json:"agent"`
	TotalMemoryBytes int64        `json:"totalMemoryBytes"`
	Meters           Meters       `json:"meters"`
	// Update is nil for a host whose agent is up to date.
	Update *Update `json:"update,omitempty"`
}

// HealthCause is why a host isn't healthy.
type HealthCause struct {
	// Code is set for a host whose state has words of its own.
	Code   string `json:"code,omitempty"`
	Reason string `json:"reason"`
}

// AgentReport is what a host's agent says about its machine.
type AgentReport struct {
	HardwareModel string `json:"hardwareModel"`
	CPUCoreCount  int    `json:"cpuCoreCount"`
	OSID          string `json:"osId"`
	OSVersion     string `json:"osVersion"`
}

// Meters are a host's current values; all nil for a host with no live data.
type Meters struct {
	CPU         *Meter `json:"cpu,omitempty"`
	Memory      *Meter `json:"memory,omitempty"`
	Disk        *Meter `json:"disk,omitempty"`
	Temperature *Meter `json:"temperature,omitempty"`
}

// Meter is one of Meters: a ratio, or a temperature in °C.
type Meter struct {
	Value float64 `json:"value"`
	State string  `json:"state"`
	// Name is the disk or the sensor.
	Name string `json:"name,omitempty"`
}

// Update says that an agent update is available.
type Update struct {
	State         string `json:"state"`
	TargetVersion string `json:"targetVersion"`
}

// HostReference is a host where another object points at it.
type HostReference struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	ChipColor   string `json:"chipColor"`
}

// Problem is one entry of Needs attention.
type Problem struct {
	Host      HostReference `json:"machine"`
	Condition Condition     `json:"condition"`
}

// Condition is what needs attention.
type Condition struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Reason   string `json:"reason"`
}

// HotSpots are the busiest CPU, the fullest disk and the hottest sensor.
type HotSpots struct {
	CPU         HotSpot `json:"cpu"`
	Disk        HotSpot `json:"disk"`
	Temperature HotSpot `json:"temperature"`
}

// HotSpot is one of HotSpots: the value and the host it's on.
type HotSpot struct {
	Host  HostReference `json:"machine"`
	Meter Meter         `json:"meter"`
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

// The states of hosts and meters the made-up fleet has.
const (
	stateHealthy       = "healthy"
	stateInformational = "informational"
	stateWarning       = "warning"
	stateCritical      = "critical"
)

const (
	demoChipColor = "aqua"
	gibibyte      = 1 << 30
)

// demoMachine is the made-up machine's host entry, without what changes with
// the tick.
var demoMachine = Host{
	ID: MachineID, DisplayName: MachineID, Address: "192.0.2.10", Platform: "linux", ChipColor: demoChipColor, Icon: "linuxServer",
	Health: stateHealthy,
	Agent:  AgentReport{HardwareModel: "Made-up machine", CPUCoreCount: 4, OSID: "debian", OSVersion: "13"}, TotalMemoryBytes: 8 * gibibyte,
	Meters: Meters{Memory: &Meter{Value: 0.41, State: stateHealthy}, Disk: &Meter{Value: 0.37, State: stateHealthy, Name: "/"}},
}

// otherHosts are the rest of the made-up fleet, which never change: one of
// each kind of state a tile can show beside the made-up machine's.
var otherHosts = []Host{
	{
		ID: "nas", DisplayName: "nas", Address: "192.0.2.11", Platform: "docker", ChipColor: "pink", Icon: "nas",
		Health: stateHealthy,
		Agent:  AgentReport{HardwareModel: "TrueNAS Mini", CPUCoreCount: 4, OSID: "debian", OSVersion: "12"}, TotalMemoryBytes: 16 * gibibyte,
		Meters: Meters{
			CPU: &Meter{Value: 0.12, State: stateHealthy}, Memory: &Meter{Value: 0.62, State: stateHealthy},
			Disk: &Meter{Value: 0.71, State: stateHealthy, Name: "/mnt/tank"}, Temperature: &Meter{Value: 44, State: stateHealthy, Name: "drivetemp"},
		},
	},
	{
		ID: "docker1", DisplayName: "docker1", Address: "192.0.2.12", Platform: "docker", ChipColor: "violet", Icon: "linuxServer",
		Health: stateCritical, HealthCause: &HealthCause{Reason: "/var 93% full"},
		Agent: AgentReport{HardwareModel: "Intel NUC", CPUCoreCount: 8, OSID: "debian", OSVersion: "13"}, TotalMemoryBytes: 32 * gibibyte,
		Meters: Meters{
			CPU: &Meter{Value: 0.22, State: stateHealthy}, Memory: &Meter{Value: 0.55, State: stateHealthy},
			Disk: &Meter{Value: 0.93, State: stateCritical, Name: "/var"}, Temperature: &Meter{Value: 48, State: stateHealthy, Name: "coretemp"},
		},
		Update: &Update{State: "available", TargetVersion: "v0.3.0"},
	},
	{
		ID: "backup", DisplayName: "backup", Address: "192.0.2.13", Platform: "linux", ChipColor: "teal", Icon: "raspberryPi",
		Health: stateInformational, HealthCause: &HealthCause{Code: "updating", Reason: "The agent is being updated."},
		Agent: AgentReport{HardwareModel: "Raspberry Pi 4", CPUCoreCount: 4, OSID: "debian", OSVersion: "13"}, TotalMemoryBytes: 4 * gibibyte,
	},
}

// stateAt builds the State at tick.
func (source *Source) stateAt(tick int) State {
	busy := isBusy(tick)
	demoHost := demoMachine
	demoHost.Meters.CPU = &Meter{Value: cpuAt(tick), State: stateHealthy}
	demoHost.Meters.Temperature = &Meter{Value: sensors[0].temperatureAt(tick), State: stateHealthy, Name: sensors[0].name}
	demoReference := HostReference{ID: MachineID, DisplayName: MachineID, ChipColor: demoChipColor}
	fullDiskHostReference := HostReference{ID: "docker1", DisplayName: "docker1", ChipColor: "violet"}
	state := State{
		Overview: Overview{
			Counts:         Counts{Total: len(otherHosts) + 1, Critical: 1, Informational: 1, Healthy: 2},
			NeedsAttention: []Problem{{Host: fullDiskHostReference, Condition: Condition{Code: "diskHigh", Severity: stateCritical, Reason: "/var 93% full"}}},
			HotSpots: HotSpots{
				// The machine itself always works hardest and runs hottest.
				CPU:         HotSpot{Host: demoReference, Meter: *demoHost.Meters.CPU},
				Disk:        HotSpot{Host: fullDiskHostReference, Meter: Meter{Value: 0.93, State: stateCritical, Name: "/var"}},
				Temperature: HotSpot{Host: demoReference, Meter: *demoHost.Meters.Temperature},
			},
		},
		Hosts:   make([]Host, 0, len(otherHosts)+1),
		Events:  source.eventsUpTo(tick),
		Metrics: source.seriesUpTo(tick),
	}
	if busy {
		demoHost.Health, demoHost.HealthCause = stateWarning, &HealthCause{Reason: busyReason}
		state.Overview.Counts.Warning = 1
		state.Overview.Counts.Healthy = 1
		state.Banner = &Banner{Message: fmt.Sprintf("%s is busy: %s.", MachineID, busyReason), Severity: "warning"}
		// The API has no condition for a busy CPU: the code is the nearest there is.
		state.Overview.NeedsAttention = append(state.Overview.NeedsAttention,
			Problem{Host: demoReference, Condition: Condition{Code: "moreMetersHigh", Severity: stateWarning, Reason: busyReason}})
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
