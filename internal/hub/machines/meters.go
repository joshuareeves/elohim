package machines

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"elohim/internal/hub/history"
	"elohim/internal/shared/metrics"
)

// The marks of the meters that have them, as ratios: a meter that reaches one
// is past it. They are constants until alert rules replace them (M3), and the
// only copy: the UI gets them from GET /api/v1/metrics/thresholds. A sensor
// brings its own marks, and the CPU has none, since a busy one is normal.
const (
	MemoryWarningRatio  = 0.90
	MemoryCriticalRatio = 0.95
	// The disk marks are for each mount.
	DiskWarningRatio  = 0.80
	DiskCriticalRatio = 0.90
)

const (
	// metricsTimeout is how long reading the machines' metrics may take until
	// they are listed without meters. A page asks every 15 seconds.
	metricsTimeout = 2 * time.Second
	// maximumValueAge is how much older than a machine's newest sample a value
	// may be and still count as current.
	maximumValueAge = time.Minute
	// maximumMeterConditions is how many meters past a mark are conditions of
	// their own, since an agent may send hundreds. One more counts the others.
	maximumMeterConditions = 10
	// maximumReasonNameLength is how many characters of a mount or sensor name
	// a reason shows.
	maximumReasonNameLength = 40
	// Temperatures outside these bounds, in °C, are those of inputs that
	// nothing is connected to.
	minimumTemperature = -40
	maximumTemperature = 125
	// maximumWholeNumber is the largest up to which every whole number is
	// exact in a float64, and so in JSON.
	maximumWholeNumber = 1<<53 - 1
)

// meterLabels has the metrics that meters, the uptime and the total memory
// come from, each with the only label its series have, or "" for none. A series
// with any other labels doesn't count: an agent can send anything.
var meterLabels = map[string]string{
	metrics.CPUUsageRatio:              "",
	metrics.MemoryUsedBytes:            "",
	metrics.MemoryTotalBytes:           "",
	metrics.UptimeSeconds:              "",
	metrics.DiskUsedBytes:              "mount",
	metrics.DiskTotalBytes:             "mount",
	metrics.TemperatureCelsius:         "sensor",
	metrics.TemperatureHighCelsius:     "sensor",
	metrics.TemperatureCriticalCelsius: "sensor",
}

// MeterKind says what a meter measures.
type MeterKind string

// The kinds of meter, in the order their conditions are listed in.
const (
	MeterCPU         MeterKind = "cpu"
	MeterMemory      MeterKind = "memory"
	MeterDisk        MeterKind = "disk"
	MeterTemperature MeterKind = "temperature"
)

// Meter is a current value of a machine with its state.
type Meter struct {
	Kind MeterKind
	// Value is a ratio from 0 to 1, or °C for MeterTemperature.
	Value float64
	// State is HealthHealthy, or HealthWarning or HealthCritical past that mark.
	State Health
	// Name is the disk's mount or the sensor's name, "" for the other kinds.
	// It's agent data: untrusted, to be shown as text only.
	Name string
}

// Meters are the ones shown for a machine, each nil if it has no current value.
type Meters struct {
	CPU, Memory, FullestDisk *Meter
	// WorstSensor is the sensor in the worst state, by its own marks, and the
	// hottest of those in the same state.
	WorstSensor *Meter
	// HottestSensor is the one with the highest temperature, whatever its marks.
	HottestSensor *Meter
}

// readLatestSamples returns the newest samples of the metrics in meterLabels, by
// machine: of the one with machineID, or of all if it's "". It gives up after
// the registry's metricsTimeout.
func (registry *Registry) readLatestSamples(ctx context.Context, machineID string) (map[string][]history.LatestSample, error) {
	timeoutContext, cancel := context.WithTimeout(ctx, registry.metricsTimeout)
	defer cancel()
	names := make([]string, 0, len(meterLabels))
	for name := range meterLabels {
		names = append(names, name)
	}
	samples, readError := registry.metricsStore.ReadLatest(timeoutContext,
		history.LatestQuery{MachineID: machineID, Namespace: metrics.CoreNamespace, Names: names})
	if readError != nil {
		return nil, readError
	}
	samplesByMachine := map[string][]history.LatestSample{}
	for _, sample := range samples {
		samplesByMachine[sample.MachineID] = append(samplesByMachine[sample.MachineID], sample)
	}
	return samplesByMachine, nil
}

// metricValues are values of one machine, by metric and then by the value of
// the series' only label, or "" without one, which no label's value is.
type metricValues map[string]map[string]float64

// metricValuesOf returns the values of one machine's newest samples: all that
// count, whatever their age, and those that are current. Their times are the
// agent's, so they are compared only with each other.
func metricValuesOf(samples []history.LatestSample) (latest, current metricValues) {
	latest, current = make(metricValues, len(meterLabels)), make(metricValues, len(meterLabels))
	newestTime := int64(math.MinInt64)
	for _, sample := range samples {
		newestTime = max(newestTime, sample.Time)
	}
	for _, sample := range samples {
		labelValue, hasWantedLabels := "", len(sample.Labels) == 0
		if labelName := meterLabels[sample.Name]; labelName != "" {
			labelValue, hasWantedLabels = sample.Labels[labelName]
			hasWantedLabels = hasWantedLabels && len(sample.Labels) == 1
		}
		if !hasWantedLabels {
			continue
		}
		latest.add(sample.Name, labelValue, sample.Value)
		if sample.Time >= newestTime-maximumValueAge.Milliseconds() {
			current.add(sample.Name, labelValue, sample.Value)
		}
	}
	return latest, current
}

func (values metricValues) add(metric, labelValue string, value float64) {
	if values[metric] == nil {
		values[metric] = map[string]float64{}
	}
	values[metric][labelValue] = value
}

// wholeNumber returns the value of a metric without labels as a whole number,
// rounded down, or nil if there is none of at least minimum.
func (values metricValues) wholeNumber(metric string, minimum float64) *int64 {
	value, hasValue := values[metric][""]
	if !hasValue || value < minimum || value > maximumWholeNumber {
		return nil
	}
	return new(int64(value))
}

// meters returns every meter that values give, by kind and then by name.
func (values metricValues) meters() []Meter {
	mounts := slices.Sorted(maps.Keys(values[metrics.DiskUsedBytes]))
	sensors := slices.Sorted(maps.Keys(values[metrics.TemperatureCelsius]))
	meters := make([]Meter, 0, 2+len(mounts)+len(sensors))
	if usage, hasUsage := values[metrics.CPUUsageRatio][""]; hasUsage {
		meters = append(meters, Meter{Kind: MeterCPU, Value: shareOf(usage, 1), State: HealthHealthy})
	}
	used, hasUsed := values[metrics.MemoryUsedBytes][""]
	// A total that is missing reads as 0, which is no better.
	if total := values[metrics.MemoryTotalBytes][""]; hasUsed && total > 0 {
		share := shareOf(used, total)
		meters = append(meters, Meter{Kind: MeterMemory, Value: share, State: stateOfValue(share, MemoryWarningRatio, MemoryCriticalRatio)})
	}
	for _, mount := range mounts {
		if total := values[metrics.DiskTotalBytes][mount]; total > 0 {
			share := shareOf(values[metrics.DiskUsedBytes][mount], total)
			meters = append(meters, Meter{Kind: MeterDisk, Value: share, State: stateOfValue(share, DiskWarningRatio, DiskCriticalRatio), Name: mount})
		}
	}
	for _, sensor := range sensors {
		temperature, hasTemperature := values.temperature(metrics.TemperatureCelsius, sensor)
		if !hasTemperature {
			continue
		}
		high, hasHigh := values.temperature(metrics.TemperatureHighCelsius, sensor)
		if !hasHigh {
			high = math.Inf(1)
		}
		critical, hasCritical := values.temperature(metrics.TemperatureCriticalCelsius, sensor)
		if !hasCritical {
			critical = math.Inf(1)
		}
		meters = append(meters, Meter{Kind: MeterTemperature, Value: temperature, State: stateOfValue(temperature, high, critical), Name: sensor})
	}
	return meters
}

// temperature returns a sensor's value of one of the temperature metrics, if
// it has one that can be true.
func (values metricValues) temperature(metric, sensor string) (temperature float64, isPlausible bool) {
	temperature, hasTemperature := values[metric][sensor]
	return temperature, hasTemperature && temperature >= minimumTemperature && temperature <= maximumTemperature
}

// shareOf returns how much of total, which is above 0, part is: from 0 to 1,
// whatever an agent says.
func shareOf(part, total float64) float64 {
	return max(0, min(1, part/total))
}

// stateOfValue returns the state of a meter at value. The critical mark is
// checked first: a sensor's own can be below its warning mark.
func stateOfValue(value, warningMark, criticalMark float64) Health {
	if value >= criticalMark {
		return HealthCritical
	}
	if value >= warningMark {
		return HealthWarning
	}
	return HealthHealthy
}

// chooseMeters returns the meters that are shown of all a machine has. Of
// equal ones it's the first.
func chooseMeters(meters []Meter) Meters {
	var chosen Meters
	for _, meter := range meters {
		switch meter.Kind {
		case MeterCPU:
			chosen.CPU = &meter
		case MeterMemory:
			chosen.Memory = &meter
		case MeterDisk:
			if chosen.FullestDisk == nil || meter.Value > chosen.FullestDisk.Value {
				chosen.FullestDisk = &meter
			}
		case MeterTemperature:
			if chosen.HottestSensor == nil || meter.Value > chosen.HottestSensor.Value {
				chosen.HottestSensor = &meter
			}
			if chosen.WorstSensor == nil || meter.isWorseThan(*chosen.WorstSensor) {
				chosen.WorstSensor = &meter
			}
		}
	}
	return chosen
}

// isWorseThan compares two meters of one kind.
func (meter Meter) isWorseThan(other Meter) bool {
	if meter.State == other.State {
		return meter.Value > other.Value
	}
	return meter.State == HealthCritical || other.State == HealthHealthy
}

// meterConditions returns a condition for each of meters that is past a mark,
// worst first and then in their order. Those over maximumMeterConditions
// become one last condition, as severe as the worst of them.
func meterConditions(meters []Meter) []Condition {
	conditions := make([]Condition, 0, maximumMeterConditions+1)
	var others Condition
	otherCount := 0
	for _, severity := range []Health{HealthCritical, HealthWarning} {
		for _, meter := range meters {
			if meter.State != severity {
				continue
			}
			if len(conditions) < maximumMeterConditions {
				conditions = append(conditions, meter.condition())
				continue
			}
			if otherCount == 0 {
				others = Condition{Code: ConditionMoreMetersHigh, Severity: severity}
			}
			otherCount++
		}
	}
	switch otherCount {
	case 0:
		return conditions
	case 1:
		others.Reason = "1 more meter past its threshold"
	default:
		others.Reason = fmt.Sprintf("%d more meters past their thresholds", otherCount)
	}
	return append(conditions, others)
}

// condition returns the condition that a meter past a mark is. Its numbers are
// rounded down, so that they never claim a mark that wasn't reached.
func (meter Meter) condition() Condition {
	condition := Condition{Severity: meter.State}
	switch meter.Kind {
	case MeterMemory:
		condition.Code, condition.Reason = ConditionMemoryHigh, fmt.Sprintf("Memory %d%% used", wholePercentage(meter.Value))
	case MeterDisk:
		condition.Code = ConditionDiskHigh
		condition.Reason = fmt.Sprintf("%s %d%% full", shortName(meter.Name), wholePercentage(meter.Value))
	case MeterTemperature:
		condition.Code = ConditionTemperatureHigh
		condition.Reason = fmt.Sprintf("%s at %d °C", shortName(meter.Name), int(math.Floor(meter.Value)))
	case MeterCPU: // Never past a mark.
	}
	return condition
}

// wholePercentage returns ratio, from 0 to 1, as a percentage rounded down.
func wholePercentage(ratio float64) int {
	// Compared as ratios: multiplied by 100, one such as 0.57 ends up just
	// below its percentage.
	percentage := int(ratio*100) + 1
	for float64(percentage)/100 > ratio {
		percentage--
	}
	return percentage
}

// shortName returns name, an agent's name of a disk or sensor, with the middle
// left out if it's longer than maximumReasonNameLength: what tells two apart is
// often at the end. The name holds no character that could change how the text
// around it shows: the hub refuses labels with one (agentprotocol.CheckMetricSample).
func shortName(name string) string {
	characters := []rune(name)
	if len(characters) <= maximumReasonNameLength {
		return name
	}
	const startLength = maximumReasonNameLength / 2
	const endLength = maximumReasonNameLength - startLength - 1
	return fmt.Sprintf("%s…%s", string(characters[:startLength]), string(characters[len(characters)-endLength:]))
}
