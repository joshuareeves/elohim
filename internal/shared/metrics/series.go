// Package metrics holds what the hub and the agent share about metric
// series: today, the names of the core series.
package metrics

// CoreNamespace is the namespace of the core collector's series, written
// before the dot in a series name such as core.cpu_usage_ratio. No module may
// use it as its ID (docs/specs/m1/module-sdk.md).
const CoreNamespace = "core"

// The core collector's series names, without the namespace: the "Core series"
// table of docs/specs/m1/metrics-collection.md, which gives each one's labels
// and meaning, in its order. The collector names its samples with these.
const (
	CPUUsageRatio           = "cpu_usage_ratio"
	CPUTimeRatio            = "cpu_time_ratio"
	CPUCoreUsageRatio       = "cpu_core_usage_ratio"
	LoadAverage             = "load_average"
	MemoryUsedBytes         = "memory_used_bytes"
	MemoryCachedBytes       = "memory_cached_bytes"
	MemoryFreeBytes         = "memory_free_bytes"
	MemoryTotalBytes        = "memory_total_bytes"
	SwapUsedBytes           = "swap_used_bytes"
	SwapTotalBytes          = "swap_total_bytes"
	DiskUsedBytes           = "disk_used_bytes"
	DiskTotalBytes          = "disk_total_bytes"
	DiskReadBytesPerSecond  = "disk_read_bytes_per_second"
	DiskWriteBytesPerSecond = "disk_write_bytes_per_second"
	// The totals of the rates above, without labels.
	DiskReadTotalBytesPerSecond  = "disk_read_total_bytes_per_second"
	DiskWriteTotalBytesPerSecond = "disk_write_total_bytes_per_second"

	NetworkReceiveBytesPerSecond  = "network_receive_bytes_per_second"
	NetworkTransmitBytesPerSecond = "network_transmit_bytes_per_second"
	// The totals of the rates above, without labels.
	NetworkReceiveTotalBytesPerSecond  = "network_receive_total_bytes_per_second"
	NetworkTransmitTotalBytesPerSecond = "network_transmit_total_bytes_per_second"

	TemperatureCelsius         = "temperature_celsius"
	TemperatureHighCelsius     = "temperature_high_celsius"
	TemperatureCriticalCelsius = "temperature_critical_celsius"
	UptimeSeconds              = "uptime_seconds"
)

// coreSeries is the set of the names above. A test compares it with the
// spec's table, so a change to either fails task check until the other
// follows.
var coreSeries = map[string]struct{}{
	CPUUsageRatio:                 {},
	CPUTimeRatio:                  {},
	CPUCoreUsageRatio:             {},
	LoadAverage:                   {},
	MemoryUsedBytes:               {},
	MemoryCachedBytes:             {},
	MemoryFreeBytes:               {},
	MemoryTotalBytes:              {},
	SwapUsedBytes:                 {},
	SwapTotalBytes:                {},
	DiskUsedBytes:                 {},
	DiskTotalBytes:                {},
	DiskReadBytesPerSecond:        {},
	DiskWriteBytesPerSecond:       {},
	DiskReadTotalBytesPerSecond:   {},
	DiskWriteTotalBytesPerSecond:  {},
	NetworkReceiveBytesPerSecond:  {},
	NetworkTransmitBytesPerSecond: {},

	NetworkReceiveTotalBytesPerSecond:  {},
	NetworkTransmitTotalBytesPerSecond: {},

	TemperatureCelsius:         {},
	TemperatureHighCelsius:     {},
	TemperatureCriticalCelsius: {},
	UptimeSeconds:              {},
}

// IsCoreSeries reports whether name (without the namespace, such as
// cpu_usage_ratio) is one of the core collector's series. Use it to check a
// reference to a core series, such as a screen's metrics binding, before
// anything is stored under that name.
func IsCoreSeries(name string) bool {
	_, isCore := coreSeries[name]
	return isCore
}
