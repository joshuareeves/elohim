package collector

// fillTimeRatios sets ratios to the share each of states has of the time a CPU
// spent between two readings, and returns the share of all but idle and
// iowait. There are none if no time passed. All four slices go by the same
// order of states.
func fillTimeRatios(ratios []float64, states []string, before, after []uint64) (usage float64, hasRatios bool) {
	var total uint64
	for stateIndex := range states {
		// A state can go backwards, which says nothing about the others: the
		// Linux kernel lets iowait decrease (Documentation/filesystems/proc.rst).
		if after[stateIndex] > before[stateIndex] {
			total += after[stateIndex] - before[stateIndex]
		}
	}
	if total == 0 {
		return 0, false
	}
	for stateIndex, state := range states {
		ratios[stateIndex] = 0
		if after[stateIndex] > before[stateIndex] {
			ratios[stateIndex] = float64(after[stateIndex]-before[stateIndex]) / float64(total)
		}
		if state != "idle" && state != "iowait" {
			usage += ratios[stateIndex]
		}
	}
	// Adding up the ratios can come out a rounding error above 1.
	return min(usage, 1), true
}
