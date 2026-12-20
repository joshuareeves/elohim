package machines

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"elohim/internal/hub/history"
	"elohim/internal/shared/metrics"
)

// Tests for spec m1/host-screens; AC numbers refer to it.

func (registry testRegistry) mustOverview(test *testing.T) Overview {
	test.Helper()
	overview, overviewError := registry.Overview(context.Background(), "")
	if overviewError != nil {
		test.Fatal(overviewError)
	}
	return overview
}

// describeSpot returns a hot spot as "machine value name", "" for none.
func describeSpot(spot *HotSpot) string {
	if spot == nil {
		return ""
	}
	return fmt.Sprintf("%s %v %s", spot.Machine.DisplayName, spot.Meter.Value, spot.Meter.Name)
}

func checkHotSpots(test *testing.T, when string, overview Overview, wantCPU, wantDisk, wantSensor string) {
	test.Helper()
	cpu, disk, sensor := describeSpot(overview.BusiestCPU), describeSpot(overview.FullestDisk), describeSpot(overview.HottestSensor)
	if cpu != wantCPU || disk != wantDisk || sensor != wantSensor {
		test.Errorf("%s: the hot spots are %q, %q and %q, want %q, %q and %q", when, cpu, disk, sensor, wantCPU, wantDisk, wantSensor)
	}
}

// AC-3, AC-6: a host counts under the severity of each of its problems, so each
// count is the number of hosts with such a row in Needs attention. That has a
// row for each condition at warning or worse: the worst first, then by the
// host's name, then in the host's own order.
func TestOverviewCountsAndNeedsAttention(test *testing.T) {
	registry := newTestRegistry(test)
	// Registered in another order than that of their names.
	fullID, skewedID, downID := registry.mustEnroll(test, "Delta"), registry.mustEnroll(test, "beta"), registry.mustEnroll(test, "Charlie")
	silentID := registry.mustEnroll(test, "echo")
	registry.mustEnroll(test, "Foxtrot")
	registry.mustRegister(test, "alpha.example", 7475, "Alpha")
	registry.execute(test, "UPDATE machines SET clock_offset_milliseconds = 30001 WHERE id = ?", skewedID)
	delete(registry.dialer.connections, downID)
	registry.dialer.metricTimes[silentID] = MetricTimes{UpSince: registry.clock.current.Add(-2 * time.Minute)}
	registry.metricsStore.samples = slices.Concat(
		ofMachine(fullID, diskSamples("/b", 0.95)...), ofMachine(fullID, diskSamples("/a", 0.85)...), ofMachine(fullID, diskSamples("/c", 0.9)...),
		ofMachine(skewedID, diskSamples("/", 0.85)...), ofMachine(downID, diskSamples("/", 1)...),
	)

	overview := registry.mustOverview(test)

	wantCounts := map[Health]int{HealthDown: 1, HealthCritical: 2, HealthWarning: 2, HealthInformational: 1, HealthHealthy: 1}
	if overview.MachineCount != 6 || !maps.Equal(overview.HealthCounts, wantCounts) || overview.MetricsUnavailable {
		test.Errorf("%d machines counted as %v (metrics unavailable: %v), want 6 as %v",
			overview.MachineCount, overview.HealthCounts, overview.MetricsUnavailable, wantCounts)
	}
	rows := make([]string, 0, len(overview.NeedsAttention))
	for _, row := range overview.NeedsAttention {
		rows = append(rows, fmt.Sprintf("%s %s %s", row.Condition.Severity, row.Machine.DisplayName, row.Condition.Reason))
	}
	want := []string{
		"down Charlie The agent doesn't answer the hub.",
		"critical Delta /b 95% full", "critical Delta /c 90% full", "critical echo The agent is connected, but no metrics arrive from it.",
		"warning beta The host's clock is too far off the hub's.", "warning beta / 85% full", "warning Delta /a 85% full",
	}
	if !slices.Equal(rows, want) {
		test.Errorf("what needs attention is %q, want %q", rows, want)
	}

	checkCountsAreThoseOfRows(test, overview)
}

// checkCountsAreThoseOfRows checks that each severity counts as many machines
// as have a row of it in what needs attention, however many rows each has.
func checkCountsAreThoseOfRows(test *testing.T, overview Overview) {
	test.Helper()
	for _, severity := range []Health{HealthDown, HealthCritical, HealthWarning} {
		withRow := map[string]struct{}{}
		for _, row := range overview.NeedsAttention {
			if row.Condition.Severity == severity {
				withRow[row.Machine.ID] = struct{}{}
			}
		}
		if overview.HealthCounts[severity] != len(withRow) {
			test.Errorf("%d machines are counted as %s, and %d have a row of it", overview.HealthCounts[severity], severity, len(withRow))
		}
	}
}

// AC-6 (settled): a machine counts under the severity of each of its problems,
// once however many it has of one, and informational conditions put none under
// informational: that and healthy go by its health.
func TestOverviewCountsAMachineUnderEachOfItsProblems(test *testing.T) {
	const releaseVersion = "0.3.0"
	tests := map[string]struct {
		// arrange makes the machine what it's to be. Before, it's up with nothing
		// wrong, and its agent is older than the hub's release.
		arrange func(registry testRegistry, machineID string)
		want    map[Health]int
	}{
		"down, and its update failed": {func(registry testRegistry, machineID string) {
			order := registry.mustRequest(test, machineID, releaseVersion)
			registry.mustEnd(test, machineID, order.ID, UpdateInterrupted)
			delete(registry.dialer.connections, machineID)
		}, map[Health]int{HealthDown: 1, HealthWarning: 1}},
		"three warnings": {func(registry testRegistry, machineID string) {
			registry.execute(test, "UPDATE machines SET clock_offset_milliseconds = 30001 WHERE id = ?", machineID)
			registry.metricsStore.samples = slices.Concat(ofMachine(machineID, diskSamples("/a", 0.85)...), ofMachine(machineID, diskSamples("/b", 0.85)...))
		}, map[Health]int{HealthWarning: 1}},
		"two critical problems and two warnings": {func(registry testRegistry, machineID string) {
			registry.metricsStore.samples = slices.Concat(ofMachine(machineID, diskSamples("/a", 0.95)...),
				ofMachine(machineID, diskSamples("/b", 0.95)...), ofMachine(machineID, diskSamples("/c", 0.85)...),
				ofMachine(machineID, diskSamples("/d", 0.85)...))
		}, map[Health]int{HealthCritical: 1, HealthWarning: 1}},
		"an update is available": {func(testRegistry, string) {}, map[Health]int{HealthHealthy: 1}},
		"an update goes on beside a full disk": {func(registry testRegistry, machineID string) {
			registry.mustRequest(test, machineID, releaseVersion)
			registry.metricsStore.samples = ofMachine(machineID, diskSamples("/", 0.95)...)
		}, map[Health]int{HealthCritical: 1}},
		"away for its update": {func(registry testRegistry, machineID string) {
			registry.mustRequest(test, machineID, releaseVersion)
			delete(registry.dialer.connections, machineID)
		}, map[Health]int{HealthInformational: 1}},
	}
	for name, testCase := range tests {
		registry := newTestRegistry(test)
		machineID := registry.mustEnroll(test, "NAS")
		registry.reportVersion(test, machineID, "v0.2.0")
		testCase.arrange(registry, machineID)

		overview, overviewError := registry.Overview(context.Background(), releaseVersion)
		if overviewError != nil {
			test.Fatal(overviewError)
		}
		if overview.MachineCount != 1 || !maps.Equal(overview.HealthCounts, testCase.want) {
			test.Errorf("%s: %d machines counted as %v, want 1 as %v", name, overview.MachineCount, overview.HealthCounts, testCase.want)
		}
		checkCountsAreThoseOfRows(test, overview)
	}
}

// AC-6: the busiest CPU is by the averages that the store gives, the fullest
// disk and the highest temperature by the machines' meters, and none is of a
// machine without current values. Of equal ones it's the first machine's.
func TestOverviewHotSpots(test *testing.T) {
	registry := newTestRegistry(test)
	empty := registry.mustOverview(test)
	checkHotSpots(test, "without machines", empty, "", "", "")
	if empty.NeedsAttention == nil || empty.MachineCount != 0 || empty.MetricsUnavailable {
		test.Errorf("without machines the overview is %+v, want it empty and not nil", empty)
	}

	nasID, raspberryPiID, downID := registry.mustEnroll(test, "NAS"), registry.mustEnroll(test, "Pi"), registry.mustEnroll(test, "Down")
	checkHotSpots(test, "without samples", registry.mustOverview(test), "", "", "")

	delete(registry.dialer.connections, downID)
	registry.metricsStore.samples = slices.Concat(
		ofMachine(nasID, coreSample(metrics.CPUUsageRatio, "", 1), coreSample(metrics.TemperatureCelsius, "healthy", 80),
			coreSample(metrics.TemperatureCelsius, "past", 60), coreSample(metrics.TemperatureHighCelsius, "past", 50)),
		ofMachine(nasID, diskSamples("/", 0.5)...),
		ofMachine(raspberryPiID, coreSample(metrics.CPUUsageRatio, "", 0.1), coreSample(metrics.TemperatureCelsius, "cpu", 70)),
		ofMachine(raspberryPiID, diskSamples("/", 0.5)...), ofMachine(raspberryPiID, diskSamples("/srv", 0.4)...),
		ofMachine(downID, coreSample(metrics.CPUUsageRatio, "", 1), coreSample(metrics.TemperatureCelsius, "cpu", 90)),
		ofMachine(downID, diskSamples("/", 1)...),
	)
	registry.metricsStore.averages = map[string]float64{nasID: 0.2, raspberryPiID: 0.6, downID: 0.9}
	registry.metricsStore.averageQueries = nil

	checkHotSpots(test, "two up and one down", registry.mustOverview(test), "Pi 0.6 ", "NAS 0.5 /", "NAS 80 healthy")

	wantQuery := history.AverageQuery{Namespace: "core", Name: "cpu_usage_ratio", Period: 5 * time.Minute, Minimum: 0, Maximum: 1}
	if queries := registry.metricsStore.averageQueries; len(queries) != 1 || queries[0] != wantQuery {
		test.Errorf("the store was asked for %+v, want once for %+v", queries, wantQuery)
	}
	// A CPU that was busy, of a machine whose newest samples have none.
	registry.metricsStore.samples = slices.Concat(
		ofMachine(nasID, coreSample(metrics.CPUUsageRatio, "", 1)), ofMachine(raspberryPiID, diskSamples("/srv", 0.4)...))
	checkHotSpots(test, "a CPU that is no longer sent", registry.mustOverview(test), "NAS 0.2 ", "Pi 0.4 /srv", "")
}

// AC-6 (settled): the overview is served without what can't be read, or not in
// time, and says so. Each of its two reads is logged when it starts failing and
// when it works again.
func TestOverviewWithoutMetrics(test *testing.T) {
	registry := newTestRegistry(test)
	machineID := registry.mustEnroll(test, "NAS")
	downID := registry.mustEnroll(test, "Down")
	delete(registry.dialer.connections, downID)
	registry.metricsStore.samples = slices.Concat(ofMachine(machineID, coreSample(metrics.CPUUsageRatio, "", 1)), ofMachine(machineID, diskSamples("/", 0.5)...))
	logs := registry.captureLogs()
	check := func(when, wantDisk string, wantLogged ...string) {
		test.Helper()
		overview := registry.mustOverview(test)
		checkHotSpots(test, when, overview, "", wantDisk, "")
		if !overview.MetricsUnavailable || overview.MachineCount != 2 || len(overview.NeedsAttention) != 1 {
			test.Errorf("%s: the overview is %+v, want both machines counted, one that needs attention, and the flag", when, overview)
		}
		checkLogged(test, when, logs, wantLogged...)
	}

	registry.metricsStore.averagesError = errors.New("the disk is gone")
	check("the averages fail", "NAS 0.5 /", "WARN the disk is gone")
	check("the averages still fail", "NAS 0.5 /")
	registry.metricsStore.averagesError = nil
	if overview := registry.mustOverview(test); overview.MetricsUnavailable {
		test.Error("the overview has the flag when both reads work")
	}
	checkLogged(test, "both work", logs, "INFO ")
	registry.metricsStore.latestError = errors.New("the disk is gone")
	registry.metricsStore.samples = nil
	check("the latest samples fail", "", "WARN the disk is gone")
	registry.metricsStore.latestError, registry.metricsStore.hangs = nil, true
	registry.metricsTimeout = 10 * time.Millisecond
	registry.metricsStore.averageQueries = nil
	check("both hang", "")
	if len(registry.metricsStore.averageQueries) != 0 {
		test.Error("the averages are asked for after the latest samples timed out, which doubles the wait")
	}

	registry.metricsStore.hangs = false
	canceledContext, cancel := context.WithCancel(context.Background())
	registry.metricsStore.beforeRead = func() {
		// In the second read, of the averages.
		if len(registry.metricsStore.averageQueries) > 0 {
			cancel()
			registry.metricsStore.hangs = true
		}
	}
	registry.metricsTimeout = time.Minute
	if overview, overviewError := registry.Overview(canceledContext, ""); !errors.Is(overviewError, context.Canceled) {
		test.Errorf("a caller that gave up got %+v and %v, want context.Canceled", overview, overviewError)
	}
}
