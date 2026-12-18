package collector

import (
	"strconv"
	"strings"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

const (
	cpuTimesPath = "proc/stat"
	// allCores is the name of the line of /proc/stat about the whole
	// machine. A core's is followed by its number: cpu0.
	allCores = "cpu"
)

// cpuStates are the states of /proc/stat in the order of its columns. The two
// after these, guest and guest_nice, are already counted in user and nice.
var cpuStates = [...]string{"user", "nice", "system", "idle", "iowait", "irq", "softirq", "steal"}

// cpuTimes is the time spent in each of cpuStates since boot.
type cpuTimes [len(cpuStates)]uint64

// coreTimes is one line of /proc/stat about the CPU.
type coreTimes struct {
	name  string
	times cpuTimes
}

// cpuSamples returns the share of time since the last collection that the CPU
// was in each state, and that it and each core were busy.
func (reader *coreReader) cpuSamples() []*agentprotocol.MetricSample {
	current, readError := reader.readCPUTimes()
	if readError != nil {
		reader.failures.report(cpuTimesPath, readError)
	}
	previous := reader.previousCPUTimes
	reader.previousCPUTimes = make(map[string]cpuTimes, len(current))
	samples := make([]*agentprotocol.MetricSample, 0, len(current)+len(cpuStates))
	for _, core := range current {
		reader.previousCPUTimes[core.name] = core.times
		timesBefore, wasPresent := previous[core.name]
		if !wasPresent {
			continue
		}
		ratios, usage, hasRatios := timeRatios(timesBefore, core.times)
		if !hasRatios {
			continue
		}
		if core.name != allCores {
			samples = append(samples, labeledCoreSample(metrics.CPUCoreUsageRatio, "core", strings.TrimPrefix(core.name, allCores), usage))
			continue
		}
		samples = append(samples, coreSample(metrics.CPUUsageRatio, usage))
		for stateIndex, state := range cpuStates {
			samples = append(samples, labeledCoreSample(metrics.CPUTimeRatio, "state", state, ratios[stateIndex]))
		}
	}
	return samples
}

// timeRatios returns each state's share of the time between two readings, and
// the share of all but idle and iowait. There are none if no time passed.
func timeRatios(before, after cpuTimes) (ratios [len(cpuStates)]float64, usage float64, hasRatios bool) {
	var spent cpuTimes
	var total uint64
	for stateIndex := range cpuStates {
		// The kernel lets iowait decrease (Documentation/filesystems/proc.rst),
		// which says nothing about the other states.
		if after[stateIndex] > before[stateIndex] {
			spent[stateIndex] = after[stateIndex] - before[stateIndex]
		}
		total += spent[stateIndex]
	}
	if total == 0 {
		return ratios, 0, false
	}
	for stateIndex, state := range cpuStates {
		ratios[stateIndex] = float64(spent[stateIndex]) / float64(total)
		if state != "idle" && state != "iowait" {
			usage += ratios[stateIndex]
		}
	}
	// Adding up the ratios can come out a rounding error above 1.
	return ratios, min(usage, 1), true
}

// readCPUTimes returns the machine's line of /proc/stat and each core's, which
// are its first. It leaves the rest unread.
func (reader *coreReader) readCPUTimes() ([]coreTimes, error) {
	var lines []coreTimes
	isMalformed := false
	readError := reader.forEachLine(cpuTimesPath, func(line string) bool {
		if !strings.HasPrefix(line, allCores) {
			return false
		}
		core, isCPULine := parseCPULine(line)
		isMalformed = !isCPULine
		lines = append(lines, core)
		return !isMalformed
	})
	if readError != nil {
		return nil, readError
	}
	if isMalformed || len(lines) == 0 {
		return nil, errMalformed
	}
	return lines, nil
}

func parseCPULine(line string) (core coreTimes, isCPULine bool) {
	fields := strings.Fields(line)
	if len(fields) <= len(cpuStates) {
		return coreTimes{}, false
	}
	core.name = fields[0]
	for stateIndex := range cpuStates {
		stateTime, parseError := strconv.ParseUint(fields[stateIndex+1], 10, 64)
		if parseError != nil {
			return coreTimes{}, false
		}
		core.times[stateIndex] = stateTime
	}
	return core, true
}
