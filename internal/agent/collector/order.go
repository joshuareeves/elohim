package collector

import (
	"cmp"
	"slices"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

// coreSeriesOrder is the order in which core series are kept when there are
// more than an agent may have: those without labels, then the others in the
// order of the spec's table, with the CPU's cores last, so that a machine
// with hundreds of them loses some of those and not its disks.
var coreSeriesOrder = []string{
	metrics.CPUUsageRatio,
	metrics.MemoryUsedBytes,
	metrics.MemoryCachedBytes,
	metrics.MemoryFreeBytes,
	metrics.MemoryTotalBytes,
	metrics.SwapUsedBytes,
	metrics.SwapTotalBytes,
	metrics.DiskReadTotalBytesPerSecond,
	metrics.DiskWriteTotalBytesPerSecond,
	metrics.NetworkReceiveTotalBytesPerSecond,
	metrics.NetworkTransmitTotalBytesPerSecond,
	metrics.UptimeSeconds,
	metrics.CPUTimeRatio,
	metrics.LoadAverage,
	metrics.DiskUsedBytes,
	metrics.DiskTotalBytes,
	metrics.DiskReadBytesPerSecond,
	metrics.DiskWriteBytesPerSecond,
	metrics.NetworkReceiveBytesPerSecond,
	metrics.NetworkTransmitBytesPerSecond,
	metrics.TemperatureCelsius,
	metrics.TemperatureHighCelsius,
	metrics.TemperatureCriticalCelsius,
	metrics.CPUCoreUsageRatio,
}

// coreSeriesRanks is each name's place in coreSeriesOrder.
var coreSeriesRanks = func() map[string]int {
	ranks := make(map[string]int, len(coreSeriesOrder))
	for rank, name := range coreSeriesOrder {
		ranks[name] = rank
	}
	return ranks
}()

// sortCoreSamples puts core samples in coreSeriesOrder. Samples of one name
// stay in the order they were read in.
func sortCoreSamples(samples []*agentprotocol.MetricSample) {
	slices.SortStableFunc(samples, func(first, second *agentprotocol.MetricSample) int {
		return cmp.Compare(coreSeriesRanks[first.GetName()], coreSeriesRanks[second.GetName()])
	})
}
