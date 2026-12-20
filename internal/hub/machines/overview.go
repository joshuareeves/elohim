package machines

import (
	"context"
	"fmt"
	"time"

	"elohim/internal/hub/history"
	"elohim/internal/shared/metrics"
)

// busiestCPUPeriod is how much of a machine's CPU usage counts for being the
// busiest: the highest single sample would nearly always be near 100%.
const busiestCPUPeriod = 5 * time.Minute

// Overview sums up all machines at one moment.
type Overview struct {
	MachineCount int
	// HealthCounts has the number of machines that count under each health, as
	// countedHealths says, so they can add up to more than MachineCount. One
	// that no machine counts under has no entry.
	HealthCounts map[Health]int
	// NeedsAttention has each condition of a machine at warning or worse: the
	// worst first, then in the order of List, then in the machine's own order.
	// It's never nil.
	NeedsAttention []Problem
	// BusiestCPU is by the average of each machine's last 5 minutes, which is
	// its meter's value. This and the next two are nil if no machine has a
	// current value.
	BusiestCPU, FullestDisk, HottestSensor *HotSpot
	// MetricsUnavailable says that the hub's metrics couldn't be read in time:
	// a hot spot may be missing for it, and the conditions of meters too.
	MetricsUnavailable bool
}

// Problem is a condition with the machine that it's one of.
type Problem struct {
	Machine   Machine
	Condition Condition
}

// HotSpot is the machine whose meter is the highest of its kind.
type HotSpot struct {
	Machine Machine
	Meter   Meter
}

// Overview returns what there is to know about all machines together. It's
// made from what List returns for the same releaseVersion, so the two can't
// disagree.
func (registry *Registry) Overview(ctx context.Context, releaseVersion string) (Overview, error) {
	listed, listError := registry.List(ctx, releaseVersion)
	if listError != nil {
		return Overview{}, listError
	}
	overview := Overview{MachineCount: len(listed), HealthCounts: map[Health]int{}, NeedsAttention: conditionsAtWarningOrWorse(listed)}
	for _, machine := range listed {
		for _, health := range countedHealths(machine) {
			overview.HealthCounts[health]++
		}
		overview.MetricsUnavailable = overview.MetricsUnavailable || machine.MetricsUnavailable
	}
	if overview.MetricsUnavailable || len(listed) == 0 {
		return overview, nil
	}

	averages, averagesError := registry.readCPUAverages(ctx)
	if averagesError != nil && ctx.Err() != nil {
		return Overview{}, fmt.Errorf("reading the machines' CPU usage: %w", averagesError)
	}
	registry.logReadChange(&registry.isAveragesReadFailing, "the machines' average CPU usage", averagesError)
	overview.MetricsUnavailable = averagesError != nil
	for _, machine := range listed {
		average, hasAverage := averages[machine.ID]
		// A machine without a current value isn't the busiest, however busy it
		// was when it went away.
		if machine.Meters.CPU != nil && hasAverage {
			overview.BusiestCPU = hotterOf(overview.BusiestCPU, machine, &Meter{Kind: MeterCPU, Value: average, State: HealthHealthy})
		}
		overview.FullestDisk = hotterOf(overview.FullestDisk, machine, machine.Meters.FullestDisk)
		overview.HottestSensor = hotterOf(overview.HottestSensor, machine, machine.Meters.HottestSensor)
	}
	return overview, nil
}

// readCPUAverages returns each machine's average CPU usage in the
// busiestCPUPeriod before its newest sample, by machine ID. It gives up after
// the registry's metricsTimeout.
func (registry *Registry) readCPUAverages(ctx context.Context) (map[string]float64, error) {
	timeoutContext, cancel := context.WithTimeout(ctx, registry.metricsTimeout)
	defer cancel()
	return registry.metricsStore.ReadAverages(timeoutContext, history.AverageQuery{
		Namespace: metrics.CoreNamespace, Name: metrics.CPUUsageRatio, Period: busiestCPUPeriod, Minimum: 0, Maximum: 1,
	})
}

// conditionsAtWarningOrWorse returns the conditions of machines that are worse
// than informational, in the order of Overview.NeedsAttention.
func conditionsAtWarningOrWorse(machines []Machine) []Problem {
	needingAttention := []Problem{}
	for _, severity := range []Health{HealthDown, HealthCritical, HealthWarning} {
		for _, machine := range machines {
			for _, condition := range machine.Conditions {
				if condition.Severity == severity {
					needingAttention = append(needingAttention, Problem{Machine: machine, Condition: condition})
				}
			}
		}
	}
	return needingAttention
}

// countedHealths returns what machine counts under: its health, and the severity
// of each condition worse than informational, each once. So a machine with a
// critical condition and a warning counts as both, and one with any problem
// never as informational or healthy.
func countedHealths(machine Machine) []Health {
	healths := []Health{machine.Health}
	// Conditions come worst first and the health is the first one's severity, so
	// those of one severity follow each other.
	lastCounted := machine.Health
	for _, condition := range machine.Conditions {
		if condition.Severity != HealthInformational && condition.Severity != lastCounted {
			healths = append(healths, condition.Severity)
			lastCounted = condition.Severity
		}
	}
	return healths
}

// hotterOf returns hottest, or the machine's meter if that is higher. Either
// may be nil.
func hotterOf(hottest *HotSpot, machine Machine, meter *Meter) *HotSpot {
	if meter == nil || hottest != nil && hottest.Meter.Value >= meter.Value {
		return hottest
	}
	return &HotSpot{Machine: machine, Meter: *meter}
}
