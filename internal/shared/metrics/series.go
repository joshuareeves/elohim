// Package metrics holds what the hub and the agent share about metric
// series: today, the names of the core series.
package metrics

// CoreNamespace is the namespace of the core collector's series, written
// before the dot in a series name such as core.cpu_usage_ratio. No module may
// use it as its ID (docs/specs/m1/module-sdk.md).
const CoreNamespace = "core"

// coreSeries are the core collector's series names, without the namespace:
// the "Core series" table of docs/specs/m1/metrics-collection.md, kept only
// here. A test compares it with the table, so a change to either fails task
// check until the other follows. The core collector, when it's built, should
// name its series from this list rather than repeat the names.
var coreSeries = map[string]struct{}{
	"cpu_usage_ratio":                   {},
	"cpu_time_ratio":                    {},
	"cpu_core_usage_ratio":              {},
	"load_average":                      {},
	"memory_used_bytes":                 {},
	"memory_cached_bytes":               {},
	"memory_free_bytes":                 {},
	"memory_total_bytes":                {},
	"swap_used_bytes":                   {},
	"swap_total_bytes":                  {},
	"disk_used_bytes":                   {},
	"disk_total_bytes":                  {},
	"disk_read_bytes_per_second":        {},
	"disk_write_bytes_per_second":       {},
	"network_receive_bytes_per_second":  {},
	"network_transmit_bytes_per_second": {},
	"temperature_celsius":               {},
	"temperature_high_celsius":          {},
	"temperature_critical_celsius":      {},
	"uptime_seconds":                    {},
}

// IsCoreSeries reports whether name (without the namespace, such as
// cpu_usage_ratio) is one of the core collector's series. Use it to check a
// reference to a core series, such as a screen's metrics binding, before
// anything is stored under that name.
func IsCoreSeries(name string) bool {
	_, isCore := coreSeries[name]
	return isCore
}
