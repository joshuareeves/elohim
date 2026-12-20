package machines

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/history"
	"elohim/internal/shared/metrics"
)

// Tests for spec m1/host-screens; AC numbers refer to it.

// fakeMetricsStore answers from what a test sets. It returns the samples of
// every machine, whichever it's asked for.
type fakeMetricsStore struct {
	history.MetricsStore
	samples  []history.LatestSample
	averages map[string]float64
	// latestError and averagesError are what the two reads fail with, if set.
	latestError, averagesError error
	// hangs has both reads end only with their context.
	hangs bool
	// beforeRead, if set, runs first in each read.
	beforeRead func()
	// latestQueries and averageQueries are what it was asked.
	latestQueries  []history.LatestQuery
	averageQueries []history.AverageQuery
}

// waitToAnswer returns an error only if the store hangs.
func (store *fakeMetricsStore) waitToAnswer(ctx context.Context) error {
	if store.beforeRead != nil {
		store.beforeRead()
	}
	if !store.hangs {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

func (store *fakeMetricsStore) ReadLatest(ctx context.Context, query history.LatestQuery) ([]history.LatestSample, error) {
	store.latestQueries = append(store.latestQueries, query)
	if waitError := store.waitToAnswer(ctx); waitError != nil {
		return nil, waitError
	}
	return store.samples, store.latestError
}

func (store *fakeMetricsStore) ReadAverages(ctx context.Context, query history.AverageQuery) (map[string]float64, error) {
	store.averageQueries = append(store.averageQueries, query)
	if waitError := store.waitToAnswer(ctx); waitError != nil {
		return nil, waitError
	}
	return store.averages, store.averagesError
}

// testSampleTime is when the samples of these tests were taken, by a clock
// that is years off the hub's.
const testSampleTime = int64(1_700_000_000_000)

// coreSample is a sample with the labels that the collector gives it: the one
// its name in meterLabels has, with labelValue, or none.
func coreSample(name, labelValue string, value float64) history.LatestSample {
	labels := map[string]string{}
	if labelName := meterLabels[name]; labelName != "" {
		labels[labelName] = labelValue
	}
	return history.LatestSample{Name: name, Labels: labels, Time: testSampleTime, Value: value}
}

// diskSamples are those of a disk that is used to share of its size.
func diskSamples(mount string, share float64) []history.LatestSample {
	return []history.LatestSample{coreSample(metrics.DiskUsedBytes, mount, share*1000), coreSample(metrics.DiskTotalBytes, mount, 1000)}
}

func currentMeters(samples ...history.LatestSample) []Meter {
	_, current := metricValuesOf(samples)
	return current.meters()
}

// checkReasons compares conditions with want, each as "severity code: reason".
func checkReasons(test *testing.T, name string, conditions []Condition, want ...string) {
	test.Helper()
	got := make([]string, 0, len(conditions))
	for _, condition := range conditions {
		got = append(got, fmt.Sprintf("%s %s: %s", condition.Severity, condition.Code, condition.Reason))
	}
	if !slices.Equal(got, want) {
		test.Errorf("%s: the conditions are %q, want %q", name, got, want)
	}
}

// AC-3: each threshold on both sides, with the reason that a value past it
// gives: memory, a disk, and a sensor with both of its marks, one or none.
func TestMeterThresholds(test *testing.T) {
	memory := func(used, total float64) []history.LatestSample {
		return []history.LatestSample{coreSample(metrics.MemoryUsedBytes, "", used), coreSample(metrics.MemoryTotalBytes, "", total)}
	}
	disk := func(used, total float64) []history.LatestSample {
		return []history.LatestSample{coreSample(metrics.DiskUsedBytes, "/var", used), coreSample(metrics.DiskTotalBytes, "/var", total)}
	}
	type mark struct {
		metric string
		value  float64
	}
	high := func(value float64) mark { return mark{metrics.TemperatureHighCelsius, value} }
	critical := func(value float64) mark { return mark{metrics.TemperatureCriticalCelsius, value} }
	sensor := func(temperature float64, marks ...mark) []history.LatestSample {
		samples := make([]history.LatestSample, 0, 1+len(marks))
		samples = append(samples, coreSample(metrics.TemperatureCelsius, "nvme_composite", temperature))
		for _, mark := range marks {
			samples = append(samples, coreSample(mark.metric, "nvme_composite", mark.value))
		}
		return samples
	}
	for _, testCase := range []struct {
		name    string
		samples []history.LatestSample
		want    Health
		// wantReason is with the code; "" if there is no condition.
		wantReason string
	}{
		{"memory below its warning mark", memory(899_999, 1_000_000), HealthHealthy, ""},
		{"memory at its warning mark", memory(900_000, 1_000_000), HealthWarning, "memoryHigh: Memory 90% used"},
		{"memory below its critical mark", memory(949_999, 1_000_000), HealthWarning, "memoryHigh: Memory 94% used"},
		{"memory at its critical mark", memory(950_000, 1_000_000), HealthCritical, "memoryHigh: Memory 95% used"},
		{"disk below its warning mark", disk(799_999, 1_000_000), HealthHealthy, ""},
		{"disk at its warning mark", disk(800_000, 1_000_000), HealthWarning, "diskHigh: /var 80% full"},
		{"disk below its critical mark", disk(899_999, 1_000_000), HealthWarning, "diskHigh: /var 89% full"},
		{"disk at its critical mark", disk(900_000, 1_000_000), HealthCritical, "diskHigh: /var 90% full"},
		{"disk full", disk(1_000_000, 1_000_000), HealthCritical, "diskHigh: /var 100% full"},
		{"sensor below its high mark", sensor(84.9, high(85), critical(90)), HealthHealthy, ""},
		{"sensor at its high mark", sensor(85, high(85), critical(90)), HealthWarning, "temperatureHigh: nvme_composite at 85 °C"},
		{"sensor below its critical mark", sensor(89.9, high(85), critical(90)), HealthWarning, "temperatureHigh: nvme_composite at 89 °C"},
		{"sensor at its critical mark", sensor(90, high(85), critical(90)), HealthCritical, "temperatureHigh: nvme_composite at 90 °C"},
		{"sensor with its high above its critical mark, between them", sensor(92, high(95), critical(90)), HealthCritical, "temperatureHigh: nvme_composite at 92 °C"},
		{"sensor with its high above its critical mark, below both", sensor(89, high(95), critical(90)), HealthHealthy, ""},
		{"sensor with a high mark only", sensor(120, high(85)), HealthWarning, "temperatureHigh: nvme_composite at 120 °C"},
		{"sensor with a critical mark only, below it", sensor(89, critical(90)), HealthHealthy, ""},
		{"sensor with a critical mark only, at it", sensor(90, critical(90)), HealthCritical, "temperatureHigh: nvme_composite at 90 °C"},
		{"sensor without marks", sensor(125), HealthHealthy, ""},
		{"sensor with marks that can't be true", sensor(60, high(-41), critical(-273)), HealthHealthy, ""},
		{"sensor below zero", sensor(-10.5, high(-20)), HealthWarning, "temperatureHigh: nvme_composite at -11 °C"},
	} {
		meters := currentMeters(testCase.samples...)
		if len(meters) != 1 || meters[0].State != testCase.want {
			test.Errorf("%s: the meters are %+v, want one that is %s", testCase.name, meters, testCase.want)
		}
		if testCase.wantReason == "" {
			checkReasons(test, testCase.name, meterConditions(meters))
		} else {
			checkReasons(test, testCase.name, meterConditions(meters), fmt.Sprintf("%s %s", testCase.want, testCase.wantReason))
		}
	}

	if cpu := currentMeters(coreSample(metrics.CPUUsageRatio, "", 1)); len(cpu) != 1 || cpu[0].State != HealthHealthy || cpu[0].Value != 1 {
		test.Errorf("a CPU that is fully busy gave %+v, want it healthy", cpu)
	}
}

// AC-3 (settled): a percentage is rounded down, so that it never claims one that
// wasn't reached, and one that was reached exactly is shown.
func TestWholePercentageRoundsDown(test *testing.T) {
	for percentage := range 101 {
		ratio := float64(percentage) / 100
		if got := wholePercentage(ratio); got != percentage {
			test.Errorf("%v is %d%%, want %d%%", ratio, got, percentage)
		}
		if got := wholePercentage(math.Nextafter(ratio, 0)); percentage > 0 && got != percentage-1 {
			test.Errorf("just below %v is %d%%, want %d%%", ratio, got, percentage-1)
		}
	}
}

// AC-3 (settled: only the series the collector sends count): other labels, half
// a disk, and values that can't be true give no meter, and ratios stay within 0
// and 1.
func TestOnlyWhatTheCollectorSendsCounts(test *testing.T) {
	labeled := func(name string, value float64, labels map[string]string) history.LatestSample {
		return history.LatestSample{Name: name, Labels: labels, Time: testSampleTime, Value: value}
	}
	for name, testCase := range map[string]struct {
		samples []history.LatestSample
		want    []Meter
	}{
		"nothing": {nil, []Meter{}},
		"CPU with a label": {
			[]history.LatestSample{labeled(metrics.CPUUsageRatio, 1, map[string]string{"core": "0"})}, []Meter{},
		},
		"memory with a label": {
			[]history.LatestSample{
				labeled(metrics.MemoryUsedBytes, 1, map[string]string{"mount": "/"}), coreSample(metrics.MemoryTotalBytes, "", 1),
			}, []Meter{},
		},
		"disk with another label, two or none": {
			[]history.LatestSample{
				labeled(metrics.DiskUsedBytes, 1, map[string]string{"disk": "/"}), labeled(metrics.DiskTotalBytes, 1, map[string]string{"disk": "/"}),
				labeled(metrics.DiskUsedBytes, 1, map[string]string{"mount": "/", "x": "/"}),
				labeled(metrics.DiskTotalBytes, 1, map[string]string{"mount": "/", "x": "/"}),
				labeled(metrics.DiskUsedBytes, 1, map[string]string{}), labeled(metrics.DiskTotalBytes, 1, map[string]string{}),
			}, []Meter{},
		},
		"sensor with a mount": {
			[]history.LatestSample{labeled(metrics.TemperatureCelsius, 50, map[string]string{"mount": "/"})}, []Meter{},
		},
		"disk with used only":  {[]history.LatestSample{coreSample(metrics.DiskUsedBytes, "/", 1)}, []Meter{}},
		"disk with total only": {[]history.LatestSample{coreSample(metrics.DiskTotalBytes, "/", 1)}, []Meter{}},
		"disk with a total of 0": {
			[]history.LatestSample{coreSample(metrics.DiskUsedBytes, "/", 1), coreSample(metrics.DiskTotalBytes, "/", 0)}, []Meter{},
		},
		"used and total of two disks": {
			[]history.LatestSample{coreSample(metrics.DiskUsedBytes, "/a", 1), coreSample(metrics.DiskTotalBytes, "/b", 1)}, []Meter{},
		},
		"memory with total only": {[]history.LatestSample{coreSample(metrics.MemoryTotalBytes, "", 1)}, []Meter{}},
		"memory with used only":  {[]history.LatestSample{coreSample(metrics.MemoryUsedBytes, "", 1)}, []Meter{}},
		"memory with a negative total": {
			[]history.LatestSample{coreSample(metrics.MemoryUsedBytes, "", -1), coreSample(metrics.MemoryTotalBytes, "", -1)}, []Meter{},
		},
		"ratios outside their bounds": {
			slices.Concat(
				[]history.LatestSample{coreSample(metrics.CPUUsageRatio, "", -0.5)},
				[]history.LatestSample{coreSample(metrics.MemoryUsedBytes, "", math.MaxFloat64), coreSample(metrics.MemoryTotalBytes, "", math.SmallestNonzeroFloat64)},
				diskSamples("/", -1)),
			[]Meter{{Kind: MeterCPU, State: HealthHealthy}, {Kind: MeterMemory, Value: 1, State: HealthCritical}, {Kind: MeterDisk, State: HealthHealthy, Name: "/"}},
		},
		"temperatures around their bounds": {
			[]history.LatestSample{
				coreSample(metrics.TemperatureCelsius, "a", -40), coreSample(metrics.TemperatureCelsius, "b", -40.1),
				coreSample(metrics.TemperatureCelsius, "c", 125), coreSample(metrics.TemperatureCelsius, "d", 125.1),
			},
			[]Meter{{Kind: MeterTemperature, Value: -40, State: HealthHealthy, Name: "a"}, {Kind: MeterTemperature, Value: 125, State: HealthHealthy, Name: "c"}},
		},
	} {
		if meters := currentMeters(testCase.samples...); !reflect.DeepEqual(meters, testCase.want) {
			test.Errorf("%s: the meters are %+v, want %+v", name, meters, testCase.want)
		}
	}
}

// AC-3 (settled: what is current): a value counts if it's at most a minute older
// than the machine's own newest sample, whatever the hub's clock says, and that
// goes for a sensor's marks too. The total memory counts at any age.
func TestOnlyCurrentValuesCount(test *testing.T) {
	aged := func(age time.Duration, samples ...history.LatestSample) []history.LatestSample {
		old := make([]history.LatestSample, 0, len(samples))
		for _, sample := range samples {
			sample.Time -= age.Milliseconds()
			old = append(old, sample)
		}
		return old
	}
	sensor := func(name string) history.LatestSample { return coreSample(metrics.TemperatureCelsius, name, 80) }
	mark := func(name string) history.LatestSample {
		return coreSample(metrics.TemperatureCriticalCelsius, name, 70)
	}
	samples := slices.Concat(
		aged(time.Minute, coreSample(metrics.CPUUsageRatio, "", 0.5), sensor("current"), mark("current"), sensor("old mark"), coreSample(metrics.UptimeSeconds, "", 7.9)),
		aged(time.Minute, diskSamples("/current", 0.5)...),
		aged(time.Minute+time.Millisecond, mark("old mark"), sensor("old"), coreSample(metrics.MemoryTotalBytes, "", 2000)),
		aged(time.Minute+time.Millisecond, diskSamples("/unplugged", 1)...),
		[]history.LatestSample{coreSample(metrics.MemoryUsedBytes, "", 1000)},
	)

	latest, current := metricValuesOf(samples)

	want := []Meter{
		{Kind: MeterCPU, Value: 0.5, State: HealthHealthy},
		{Kind: MeterDisk, Value: 0.5, State: HealthHealthy, Name: "/current"},
		{Kind: MeterTemperature, Value: 80, State: HealthCritical, Name: "current"},
		{Kind: MeterTemperature, Value: 80, State: HealthHealthy, Name: "old mark"},
	}
	if meters := current.meters(); !reflect.DeepEqual(meters, want) {
		test.Errorf("the meters are %+v, want %+v", meters, want)
	}
	if uptime := current.wholeNumber(metrics.UptimeSeconds, 0); uptime == nil || *uptime != 7 {
		test.Errorf("the uptime is %v, want 7", uptime)
	}
	if total := latest.wholeNumber(metrics.MemoryTotalBytes, 1); total == nil || *total != 2000 {
		test.Errorf("the total memory is %v, want 2000", total)
	}
	if total := current.wholeNumber(metrics.MemoryTotalBytes, 1); total != nil {
		test.Errorf("the total memory counts as current, %d", *total)
	}
	for value, isWhole := range map[float64]bool{-1: false, 0: true, 1<<53 - 1: true, 1 << 53: false, math.MaxFloat64: false} {
		values, _ := metricValuesOf([]history.LatestSample{coreSample(metrics.UptimeSeconds, "", value)})
		if uptime := values.wholeNumber(metrics.UptimeSeconds, 0); (uptime != nil) != isWhole {
			test.Errorf("an uptime of %v counts: %v, want %v", value, uptime != nil, isWhole)
		}
	}
}

// AC-5 (settled): the fullest disk, the sensor in the worst state, which needn't
// be the hottest, and the hottest of those in one state.
func TestMetersShownForAMachine(test *testing.T) {
	sensor := func(name string, temperature, high, critical float64) []history.LatestSample {
		return []history.LatestSample{
			coreSample(metrics.TemperatureCelsius, name, temperature),
			coreSample(metrics.TemperatureHighCelsius, name, high), coreSample(metrics.TemperatureCriticalCelsius, name, critical),
		}
	}
	nameOf := func(meter *Meter) string {
		if meter == nil {
			return ""
		}
		return meter.Name
	}
	for name, testCase := range map[string]struct {
		samples                          []history.LatestSample
		wantDisk, wantWorst, wantHottest string
	}{
		"nothing": {},
		"the fullest disk, whatever its size": {
			samples:  slices.Concat(diskSamples("/a", 0.3), diskSamples("/b", 0.7), diskSamples("/c", 0.5)),
			wantDisk: "/b",
		},
		"all healthy": {
			samples:   slices.Concat(sensor("a", 40, 90, 95), sensor("b", 60, 90, 95), sensor("c", 50, 90, 95)),
			wantWorst: "b", wantHottest: "b",
		},
		"a warning below a hotter one": {
			samples:   slices.Concat(sensor("a", 80, 90, 95), sensor("b", 60, 55, 95)),
			wantWorst: "b", wantHottest: "a",
		},
		"critical, warning and healthy": {
			samples:   slices.Concat(sensor("a", 60, 40, 50), sensor("b", 70, 65, 95), sensor("c", 80, 90, 95)),
			wantWorst: "a", wantHottest: "c",
		},
		"healthy, warning and critical": {
			samples:   slices.Concat(sensor("a", 80, 90, 95), sensor("b", 70, 65, 95), sensor("c", 60, 40, 50)),
			wantWorst: "c", wantHottest: "a",
		},
		"two in the worst state": {
			samples:   slices.Concat(sensor("a", 60, 50, 95), sensor("b", 65, 50, 95), sensor("c", 70, 90, 95)),
			wantWorst: "b", wantHottest: "c",
		},
	} {
		chosen := chooseMeters(currentMeters(testCase.samples...))
		disk, worst, hottest := nameOf(chosen.FullestDisk), nameOf(chosen.WorstSensor), nameOf(chosen.HottestSensor)
		if disk != testCase.wantDisk || worst != testCase.wantWorst || hottest != testCase.wantHottest {
			test.Errorf("%s: fullest disk %q, worst sensor %q and hottest sensor %q, want %q, %q and %q",
				name, disk, worst, hottest, testCase.wantDisk, testCase.wantWorst, testCase.wantHottest)
		}
	}
}

// AC-3 (settled): 10 meters past a threshold are 10 conditions, the worst first.
// Of more, one more says how many there are.
func TestAtMostTenMeterConditions(test *testing.T) {
	disks := func(count int, share float64) []history.LatestSample {
		samples := make([]history.LatestSample, 0, 2*count)
		for diskIndex := range count {
			samples = append(samples, diskSamples(fmt.Sprintf("/%v/%02d", share, diskIndex), share)...)
		}
		return samples
	}
	for name, testCase := range map[string]struct {
		samples []history.LatestSample
		// wantCritical and wantWarnings are how many disks have a condition.
		wantCritical, wantWarnings int
		// wantLast is the condition after those, if any.
		wantLast []string
	}{
		"10 warnings": {samples: disks(10, 0.8), wantWarnings: 10},
		"11 warnings": {
			samples: disks(11, 0.8), wantWarnings: 10, wantLast: []string{"warning moreMetersHigh: 1 more meter past its threshold"},
		},
		"as many as an agent can have": {
			samples: disks(250, 0.9), wantCritical: 10, wantLast: []string{"critical moreMetersHigh: 240 more meters past their thresholds"},
		},
		"4 critical among 10": {samples: slices.Concat(disks(6, 0.8), disks(4, 0.9)), wantCritical: 4, wantWarnings: 6},
		"4 critical among 13": {
			samples: slices.Concat(disks(9, 0.8), disks(4, 0.9)), wantCritical: 4, wantWarnings: 6,
			wantLast: []string{"warning moreMetersHigh: 3 more meters past their thresholds"},
		},
		"11 critical among 13": {
			samples: slices.Concat(disks(2, 0.8), disks(11, 0.9)), wantCritical: 10,
			wantLast: []string{"critical moreMetersHigh: 3 more meters past their thresholds"},
		},
	} {
		want := make([]string, 0, testCase.wantCritical+testCase.wantWarnings+1)
		for diskIndex := range testCase.wantCritical {
			want = append(want, fmt.Sprintf("critical diskHigh: /0.9/%02d 90%% full", diskIndex))
		}
		for diskIndex := range testCase.wantWarnings {
			want = append(want, fmt.Sprintf("warning diskHigh: /0.8/%02d 80%% full", diskIndex))
		}
		checkReasons(test, name, meterConditions(currentMeters(testCase.samples...)), append(want, testCase.wantLast...)...)
	}
}

// AC-3 (settled): a long name is shortened in the reason, between characters.
func TestLongNamesAreShortenedInReasons(test *testing.T) {
	for name, want := range map[string]string{
		strings.Repeat("a", 20) + strings.Repeat("b", 20):        strings.Repeat("a", 20) + strings.Repeat("b", 20),
		strings.Repeat("a", 20) + "x" + strings.Repeat("b", 20):  strings.Repeat("a", 20) + "…" + strings.Repeat("b", 19),
		strings.Repeat("漢", 40):                                  strings.Repeat("漢", 40),
		strings.Repeat("é", 100) + strings.Repeat("漢", 18) + "!": strings.Repeat("é", 20) + "…" + strings.Repeat("漢", 18) + "!",
	} {
		checkReasons(test, name, meterConditions(currentMeters(diskSamples(name, 1)...)), fmt.Sprintf("critical diskHigh: %s 100%% full", want))
	}
}

// AC-1, AC-3: conditions of meters stand among the others by their severity,
// after those of the connection, and count for the machine's health like them:
// the first of all is its cause.
func TestMetersCountForTheHealth(test *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	warningMeters := currentMeters(slices.Concat(diskSamples("/var", 0.8),
		[]history.LatestSample{coreSample(metrics.MemoryUsedBytes, "", 90), coreSample(metrics.MemoryTotalBytes, "", 100)})...)
	criticalMeters := currentMeters(slices.Concat(
		diskSamples("/", 0.9), diskSamples("/srv", 0.1),
		[]history.LatestSample{coreSample(metrics.TemperatureCelsius, "cpu", 99), coreSample(metrics.TemperatureCriticalCelsius, "cpu", 90)})...)
	allMeters := slices.Concat(criticalMeters, warningMeters)
	connected := func(meters []Meter, changes ...func(*facts)) facts {
		stored := facts{
			hasCertificate: true, certificatePresented: true, tokenUsed: true, hasBeenSeen: true, agentVersion: "v0.3.0", connection: ConnectionUp,
			metricTimes: MetricTimes{UpSince: now.Add(-time.Hour), SampleStoredAt: now}, meters: meters,
		}
		for _, change := range changes {
			change(&stored)
		}
		return stored
	}
	skewed := func(stored *facts) { stored.clockSkewed = true }
	outdated := func(stored *facts) { stored.agentVersion = "v0.2.0" }
	silent := func(stored *facts) { stored.metricTimes.SampleStoredAt = now.Add(-time.Hour) }
	critical := []ConditionCode{ConditionDiskHigh, ConditionTemperatureHigh}
	warnings := []ConditionCode{ConditionMemoryHigh, ConditionDiskHigh}
	for name, testCase := range map[string]struct {
		stored facts
		want   Health
		// wantCause is "" for none.
		wantCause ConditionCode
		wantCodes []ConditionCode
	}{
		"meters below their marks":                 {connected(currentMeters(diskSamples("/", 0.7)...)), HealthHealthy, "", nil},
		"a critical disk":                          {connected(criticalMeters), HealthCritical, ConditionDiskHigh, critical},
		"meters past their warnings":               {connected(warningMeters), HealthWarning, ConditionMemoryHigh, warnings},
		"meters of both severities":                {connected(allMeters), HealthCritical, ConditionDiskHigh, slices.Concat(critical, warnings)},
		"a skewed clock before warnings of meters": {connected(warningMeters, skewed), HealthWarning, ConditionClockSkewed, slices.Concat([]ConditionCode{ConditionClockSkewed}, warnings)},
		"a skewed clock and a critical disk": {
			connected(allMeters, skewed), HealthCritical, ConditionDiskHigh, slices.Concat(critical, []ConditionCode{ConditionClockSkewed}, warnings),
		},
		"no metrics before a critical disk": {
			connected(criticalMeters, silent), HealthCritical, ConditionNoMetrics, slices.Concat([]ConditionCode{ConditionNoMetrics}, critical),
		},
		"a critical disk and an update to get": {
			connected(criticalMeters, outdated), HealthCritical, ConditionDiskHigh, slices.Concat(critical, []ConditionCode{ConditionUpdateAvailable}),
		},
	} {
		health, cause, conditions := healthOf(testCase.stored, "0.3.0", now)
		codes := make([]ConditionCode, 0, len(conditions))
		for _, condition := range conditions {
			codes = append(codes, condition.Code)
		}
		if health != testCase.want || codeOf(cause) != testCase.wantCause || !slices.Equal(codes, testCase.wantCodes) {
			test.Errorf("%s: %s for %q with %v, want %s for %q with %v",
				name, health, codeOf(cause), codes, testCase.want, testCase.wantCause, testCase.wantCodes)
		}
	}
}

// AC-1, AC-3: the stored samples of a full disk count for the health only while
// the machine is up and they're fresh.
func TestOnlyCurrentMetersCountForTheHealth(test *testing.T) {
	registry := newTestRegistry(test)
	fullID, waitingID := registry.mustEnroll(test, "NAS"), registry.mustRegister(test, "new.example", 7475, "New").MachineID
	registry.dialer.metricTimes[waitingID] = registry.dialer.metricTimes[fullID]
	registry.metricsStore.samples = slices.Concat(ofMachine(fullID, diskSamples("/var", 0.93)...), ofMachine(waitingID, diskSamples("/var", 0.93)...))
	check := func(when, machineID string, want Health, wantCause ConditionCode) {
		test.Helper()
		machine := registry.machineNow(test, machineID)
		if machine.Health != want || codeOf(machine.HealthCause) != wantCause || len(machine.Conditions) != 1 {
			test.Errorf("%s: %s for %q with %+v, want %s for %q alone", when, machine.Health, codeOf(machine.HealthCause), machine.Conditions, want, wantCause)
		}
	}

	check("up", fullID, HealthCritical, ConditionDiskHigh)
	check("waiting for its agent", waitingID, HealthInformational, ConditionWaitingForAgent)
	delete(registry.dialer.connections, fullID)
	check("down, with fresh samples", fullID, HealthDown, ConditionDown)
	registry.dialer.connections[fullID] = ConnectionUp
	registry.clock.advance(2 * time.Minute)
	check("up without fresh samples", fullID, HealthCritical, ConditionNoMetrics)
}

// codeOf returns the code of condition, or "" if it's nil.
func codeOf(condition *Condition) ConditionCode {
	if condition == nil {
		return ""
	}
	return condition.Code
}

// ofMachine returns samples as those of the machine with machineID.
func ofMachine(machineID string, samples ...history.LatestSample) []history.LatestSample {
	owned := make([]history.LatestSample, 0, len(samples))
	for _, sample := range samples {
		sample.MachineID = machineID
		owned = append(owned, sample)
	}
	return owned
}

// mustEnroll registers a machine that has been up for an hour and has just had
// a sample stored, and returns its ID.
func (registry testRegistry) mustEnroll(test *testing.T, displayName string) string {
	test.Helper()
	machineID := registry.mustRegister(test, fmt.Sprintf("host-%d.example", len(registry.dialer.connections)), 7475, displayName).MachineID
	registry.presentCurrentCertificate(test, machineID)
	registry.execute(test, "UPDATE machines SET token_used_at = 1, last_seen_at = 1 WHERE id = ?", machineID)
	registry.dialer.connections[machineID] = ConnectionUp
	registry.dialer.metricTimes[machineID] = MetricTimes{UpSince: registry.clock.current.Add(-time.Hour), SampleStoredAt: registry.clock.current}
	return machineID
}

// machineNow returns the machine with machineID as Get has it.
func (registry testRegistry) machineNow(test *testing.T, machineID string) Machine {
	test.Helper()
	machine, getError := registry.Get(context.Background(), machineID, "")
	if getError != nil {
		test.Fatal(getError)
	}
	return machine
}

// AC-3, AC-5: the list and the single machine have the machine's current values,
// and a machine has none unless it's up and the hub stored a sample of it in the
// last 2 minutes. Its total memory stays. AC-2: up at another address than the
// stored one doesn't count.
func TestMachinesHaveTheirCurrentValues(test *testing.T) {
	registry := newTestRegistry(test)
	nasID, otherID := registry.mustEnroll(test, "NAS"), registry.mustEnroll(test, "Other")
	oldTotal := coreSample(metrics.MemoryTotalBytes, "", 2000)
	oldTotal.Time -= time.Hour.Milliseconds()
	registry.metricsStore.samples = slices.Concat(
		ofMachine(nasID, diskSamples("/var", 0.93)...),
		ofMachine(nasID,
			coreSample(metrics.CPUUsageRatio, "", 0.25), coreSample(metrics.MemoryUsedBytes, "", 500), coreSample(metrics.MemoryTotalBytes, "", 1000),
			coreSample(metrics.TemperatureCelsius, "cpu", 50), coreSample(metrics.UptimeSeconds, "", 86400.5)),
		ofMachine(otherID, coreSample(metrics.CPUUsageRatio, "", 0.5), coreSample(metrics.MemoryUsedBytes, "", 1000), oldTotal),
		ofMachine("removed", diskSamples("/", 1)...),
	)
	sensor := &Meter{Kind: MeterTemperature, Value: 50, State: HealthHealthy, Name: "cpu"}
	allMeters := Meters{
		CPU: &Meter{Kind: MeterCPU, Value: 0.25, State: HealthHealthy}, Memory: &Meter{Kind: MeterMemory, Value: 0.5, State: HealthHealthy},
		FullestDisk: &Meter{Kind: MeterDisk, Value: 0.93, State: HealthCritical, Name: "/var"}, WorstSensor: sensor, HottestSensor: sensor,
	}
	check := func(when string, hasMeters bool) {
		test.Helper()
		listed := registry.mustList(test)
		machine := registry.machineNow(test, nasID)
		if len(listed) != 2 || !reflect.DeepEqual(listed[0], machine) {
			test.Errorf("%s: listed %+v, want %+v as Get has it", when, listed, machine)
		}
		if machine.TotalMemoryBytes == nil || *machine.TotalMemoryBytes != 1000 || machine.MetricsUnavailable {
			test.Errorf("%s: the total memory is %v (metrics unavailable: %v), want 1000", when, machine.TotalMemoryBytes, machine.MetricsUnavailable)
		}
		hasReason := slices.ContainsFunc(machine.Conditions, func(condition Condition) bool { return condition.Reason == "/var 93% full" })
		want := Meters{}
		if hasMeters {
			want = allMeters
		}
		if !reflect.DeepEqual(machine.Meters, want) || hasReason != hasMeters {
			test.Errorf("%s: the meters are %+v with the conditions %+v, want %+v and a condition: %v", when, machine.Meters, machine.Conditions, want, hasMeters)
		}
		if hasMeters != (machine.UptimeSeconds != nil) || hasMeters && *machine.UptimeSeconds != 86400 {
			test.Errorf("%s: the uptime is %v", when, machine.UptimeSeconds)
		}
	}

	check("up", true)
	if other := registry.machineNow(test, otherID); other.TotalMemoryBytes == nil || *other.TotalMemoryBytes != 2000 || other.Meters.Memory != nil {
		test.Errorf("with an hour-old total memory the machine is %+v, want that total and no meter from it", other)
	}
	registry.clock.advance(2*time.Minute - time.Millisecond)
	check("the last sample stored just less than 2 minutes ago", true)
	registry.clock.advance(time.Millisecond)
	check("the last sample stored 2 minutes ago", false)
	registry.dialer.metricTimes[nasID] = MetricTimes{UpSince: registry.clock.current, SampleStoredAt: registry.clock.current.Add(-time.Hour)}
	check("just back after an outage", false)
	registry.dialer.metricTimes[nasID] = MetricTimes{UpSince: registry.clock.current}
	check("up after the hub restarted", false)
	registry.dialer.metricTimes[nasID] = MetricTimes{UpSince: registry.clock.current, SampleStoredAt: registry.clock.current}
	check("a sample stored again", true)
	registry.dialer.dialedAt = map[string]netip.AddrPort{nasID: netip.MustParseAddrPort("192.0.2.11:7475")}
	check("up at another address than its own, with a sample stored just before", false)
	registry.dialer.dialedAt = nil
	check("up at its own address", true)
	registry.dialer.connections[nasID] = ConnectionEstablished
	check("down, with a sample stored just before", false)
}

// AC-3 (settled): one read gets the values of all machines, and one gets those
// of a single machine, without the others'.
func TestValuesAreReadInOneGo(test *testing.T) {
	registry := newTestRegistry(test)
	if listed := registry.mustList(test); len(listed) != 0 || len(registry.metricsStore.latestQueries) != 0 {
		test.Errorf("without machines, %d listed after %d reads of metrics, want none", len(listed), len(registry.metricsStore.latestQueries))
	}
	nasID := registry.mustEnroll(test, "NAS")
	registry.mustEnroll(test, "Other")
	registry.mustEnroll(test, "Third")

	registry.mustList(test)
	registry.machineNow(test, nasID)

	queries := registry.metricsStore.latestQueries
	if len(queries) != 2 || queries[0].MachineID != "" || queries[1].MachineID != nasID {
		test.Fatalf("a list and a single machine asked for %+v, want all machines once and then the one", queries)
	}
	for _, query := range queries {
		if query.Namespace != "core" || len(query.Names) != len(meterLabels) {
			test.Errorf("asked for %+v, want all the metrics of meters", query)
		}
	}
}

// captureLogs has the registry log to the buffer it returns, as checkLogged
// reads it.
func (registry testRegistry) captureLogs() *bytes.Buffer {
	logs := &bytes.Buffer{}
	registry.logger = slog.New(slog.NewJSONHandler(logs, nil))
	return logs
}

// checkLogged compares the lines in logs, each as "level error", with want, and
// empties logs.
func checkLogged(test *testing.T, when string, logs *bytes.Buffer, want ...string) {
	test.Helper()
	logged := make([]string, 0, len(want))
	for line := range strings.Lines(logs.String()) {
		var entry struct{ Level, Error string }
		if decodeError := json.Unmarshal([]byte(line), &entry); decodeError != nil {
			test.Fatal(decodeError)
		}
		logged = append(logged, fmt.Sprintf("%s %s", entry.Level, entry.Error))
	}
	if !slices.Equal(logged, want) {
		test.Errorf("%s: logged %q, want %q", when, logged, want)
	}
	logs.Reset()
}

// storingDialer is a fakeDialer that stores a new sample just before it says
// when one was stored, as the hub can while a list is read.
type storingDialer struct {
	*fakeDialer
	store   *fakeMetricsStore
	samples []history.LatestSample
}

func (dialer storingDialer) MetricTimes() map[string]MetricTimes {
	dialer.store.samples = dialer.samples
	return dialer.fakeDialer.MetricTimes()
}

// AC-3 (settled: has metrics): a machine that just came back never shows its
// values from before the outage: what is read is at least as new as the time
// that says a sample was stored.
func TestValuesAreReadAfterTheTimes(test *testing.T) {
	registry := newTestRegistry(test)
	machineID := registry.mustEnroll(test, "NAS")
	registry.metricsStore.samples = ofMachine(machineID, coreSample(metrics.CPUUsageRatio, "", 1))
	registry.Registry.dialer = storingDialer{
		fakeDialer: registry.dialer, store: registry.metricsStore, samples: ofMachine(machineID, coreSample(metrics.CPUUsageRatio, "", 0.5)),
	}
	if cpu := registry.machineNow(test, machineID).Meters.CPU; cpu == nil || cpu.Value != 0.5 {
		test.Errorf("the CPU is %+v, want the value stored last", cpu)
	}
}

// AC-3 (settled): if the metrics can't be read, or not in time, the machines are
// served without meters and say so. The log has the reason when that starts, and
// one line when it ends. A caller that gave up gets an error instead.
func TestMachinesAreServedWithoutMetrics(test *testing.T) {
	registry := newTestRegistry(test)
	logs := registry.captureLogs()
	machineID := registry.mustEnroll(test, "NAS")
	registry.metricsStore.samples = ofMachine(machineID, coreSample(metrics.CPUUsageRatio, "", 1), coreSample(metrics.MemoryTotalBytes, "", 1))
	if registry.metricsTimeout != 2*time.Second {
		test.Errorf("the metrics may take %v, want 2 s", registry.metricsTimeout)
	}
	check := func(when string, wantLogged ...string) {
		test.Helper()
		machine := registry.machineNow(test, machineID)
		if !machine.MetricsUnavailable || machine.Meters != (Meters{}) || machine.TotalMemoryBytes != nil || machine.Health != HealthHealthy {
			test.Errorf("%s: the machine is %+v, want it healthy, without meters and flagged", when, machine)
		}
		checkLogged(test, when, logs, wantLogged...)
	}
	checkWorks := func(when string, wantLogged ...string) {
		test.Helper()
		if machine := registry.machineNow(test, machineID); machine.MetricsUnavailable || machine.Meters.CPU == nil {
			test.Errorf("%s: the machine is %+v, want it with its meters", when, machine)
		}
		checkLogged(test, when, logs, wantLogged...)
	}

	checkWorks("working")
	registry.metricsStore.latestError = errors.New("the disk is gone")
	check("failing", "WARN the disk is gone")
	check("still failing")
	registry.metricsStore.latestError = nil
	checkWorks("working again", "INFO ")
	checkWorks("still working")
	registry.metricsStore.hangs = true
	registry.metricsTimeout = 10 * time.Millisecond
	check("slow", "WARN context deadline exceeded")
	registry.metricsStore.hangs = false
	registry.metricsTimeout = time.Minute
	checkWorks("fast again", "INFO ")

	registry.metricsStore.hangs = true
	canceledContext, cancel := context.WithCancel(context.Background())
	registry.metricsStore.beforeRead = cancel
	if listed, listError := registry.List(canceledContext, ""); !errors.Is(listError, context.Canceled) {
		test.Errorf("a caller that gave up got %+v and %v, want context.Canceled", listed, listError)
	}
	checkLogged(test, "a caller that gave up", logs)
}
