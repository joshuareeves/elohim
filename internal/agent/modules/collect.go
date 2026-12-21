package modules

import (
	"context"
	"slices"
	"strings"
	"sync"

	"elohim/internal/shared/agentprotocol"
	"elohim/sdk"
)

// Collect calls Collect on every running module in parallel, each within
// four seconds (five with the grace), and returns their samples, each in
// its module's namespace, without timestamps, at most one per series (the
// first of a repeated one) and by module ID. A module's output is all or
// nothing: a module that panics, times out, returns an error or over 2,000
// samples, or is disabled or reconfigured during the call, adds nothing, and
// one that is down, waiting to be started again out of process, is skipped.
// A sample with more labels or a longer name than the protocol allows is
// refused before its labels are copied; the rest aren't checked further:
// the collector's limits stage does that.
// A module enabled meanwhile joins at the next call. The collector calls it
// on its schedule, as it reads the core. The caller's context reaches no
// module: Collect keeps its own deadline, and only the host's shutdown ends
// it sooner.
func (host *Host) Collect(_ context.Context) []*agentprotocol.MetricSample {
	type collectTarget struct {
		module  *module
		running *instance
		samples []*agentprotocol.MetricSample
		// isCollected says Collect answered, within its limits.
		isCollected bool
	}
	host.mutex.Lock()
	targets := make([]collectTarget, 0, len(host.order))
	for _, id := range host.order {
		if module := host.modules[id]; module.running != nil {
			targets = append(targets, collectTarget{module: module, running: module.running})
		}
	}
	host.mutex.Unlock()

	var collecting sync.WaitGroup
	for index := range targets {
		target := &targets[index]
		collecting.Go(func() { target.samples, target.isCollected = host.collect(target.module, target.running) })
	}
	collecting.Wait()

	var samples []*agentprotocol.MetricSample
	for _, target := range targets {
		host.mutex.Lock()
		isStillRunning := target.module.running == target.running
		host.mutex.Unlock()
		if target.isCollected && isStillRunning {
			samples = append(samples, target.samples...)
		}
	}
	return samples
}

// collect calls one module's Collect and returns its samples in its
// namespace, and whether its answer is to be kept.
func (host *Host) collect(module *module, running *instance) ([]*agentprotocol.MetricSample, bool) {
	samples, ended, moduleError := callModule(host.lifetime, host.logger, module.id, "Collect", collectTimeout, running.implementation.Collect)
	if failure := running.failureOf(ended); failure != "" {
		host.fail(module, running.generation, failure)
		return nil, false
	}
	hasFailed := ended == callLate || moduleError != nil
	failedCount := 0
	if hasFailed {
		failedCount = 1
	}
	host.mutex.Lock()
	lines := module.failedCollectionLog.Record(failedCount, host.now())
	host.mutex.Unlock()
	host.writeLines(module.id, lines)
	if hasFailed {
		return nil, false
	}
	if len(samples) > maximumSamplesPerCollect {
		host.recordOutput(module, true)
		return nil, false
	}
	converted, hasRefused := namespaced(module.id, samples)
	host.recordOutput(module, hasRefused)
	return converted, true
}

// namespaced returns a module's samples in its namespace, keeping the first
// of each series. The labels are copied: the module's maps stay its own,
// and the buffer reads these on another goroutine. A sample over the
// protocol's limits on sizes (isOversized) is refused first, so neither a
// copy nor the limits stage's log of it costs more than they allow;
// hasRefused says one was. Any other
// sample that breaks the protocol's limits is kept for the limits stage,
// which drops and logs it; only valid ones are told apart, which bounds the
// cost of their keys.
func namespaced(moduleID string, samples []sdk.Sample) (converted []*agentprotocol.MetricSample, hasRefused bool) {
	converted = make([]*agentprotocol.MetricSample, 0, len(samples))
	seen := make(map[string]struct{}, len(samples))
	for _, sample := range samples {
		if isOversized(sample) {
			hasRefused = true
			continue
		}
		labels := make(map[string]string, len(sample.Labels))
		for labelName, labelValue := range sample.Labels {
			labels[labelName] = labelValue
		}
		metricSample := &agentprotocol.MetricSample{Namespace: moduleID, Name: sample.Name, Labels: labels, Value: sample.Value}
		if agentprotocol.CheckMetricSample(metricSample) == "" {
			key := seriesKey(metricSample)
			if _, isRepeated := seen[key]; isRepeated {
				continue
			}
			seen[key] = struct{}{}
		}
		converted = append(converted, metricSample)
	}
	return converted, hasRefused
}

// isOversized reports whether sample has more labels, or a longer name,
// label name or label value, than the protocol allows. It compares lengths
// only, and looks at a sample's labels only once there are few enough.
func isOversized(sample sdk.Sample) bool {
	if len(sample.Labels) > agentprotocol.MaximumLabelsPerSeries || len(sample.Name) > agentprotocol.MaximumMetricNameBytes {
		return true
	}
	for labelName, labelValue := range sample.Labels {
		if len(labelName) > agentprotocol.MaximumLabelNameBytes || len(labelValue) > agentprotocol.MaximumLabelValueBytes {
			return true
		}
	}
	return false
}

// seriesKey identifies a valid sample's series within its namespace. Valid
// names and values hold no control characters, so a zero byte separates
// them.
func seriesKey(sample *agentprotocol.MetricSample) string {
	labelNames := make([]string, 0, len(sample.GetLabels()))
	for labelName := range sample.GetLabels() {
		labelNames = append(labelNames, labelName)
	}
	slices.Sort(labelNames)
	var key strings.Builder
	key.WriteString(sample.GetName())
	for _, labelName := range labelNames {
		key.WriteByte(0)
		key.WriteString(labelName)
		key.WriteByte(0)
		key.WriteString(sample.GetLabels()[labelName])
	}
	return key.String()
}
