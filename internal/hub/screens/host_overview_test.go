package screens

import (
	"fmt"
	"strings"
	"testing"
)

// Tests for spec m1/host-screens, AC-9 and AC-10: what the host Overview needs
// of the declaration format.

// hourlyMetrics is a binding to one core series, over a range of its own.
const hourlyMetrics = `{"kind": "metrics", "machine": {"route": "machineId"}, "series": ["core.cpu_usage_ratio"], "range": "1h"}`

// metricsOf returns the JSON of a binding to series of the route's machine.
func metricsOf(series ...string) string {
	return fmt.Sprintf(`{"kind": "metrics", "machine": {"route": "machineId"}, "series": ["%s"]}`, strings.Join(series, `", "`))
}

// chartOf returns a chart panel's JSON. extra is more of its members, each
// with a comma before it.
func chartOf(id, options, binding, extra string) string {
	return fmt.Sprintf(`{"id": %q, "type": "chart", "title": "Chart", "options": %s, "binding": %s, "layout": {"span": 6}%s}`, id, options, binding, extra)
}

// detailOf returns the JSON of a detail chart with the given binding.
func detailOf(id, binding string) string {
	return fmt.Sprintf(`{"id": %q, "title": "Detail", "binding": %s}`, id, binding)
}

// detailsMember returns the details of a panel as chartOf's extra.
func detailsMember(details ...string) string {
	return fmt.Sprintf(`, "details": [%s]`, strings.Join(details, ","))
}

// declarationWithRangePicker returns a declaration whose one section has a
// range picker above panels.
func declarationWithRangePicker(panels ...string) []byte {
	return fmt.Appendf(nil, `{"id": "fixture_module", "title": "Fixture", "sections": [
		{"id": "main", "title": "Main", "hasRangePicker": true, "panels": [%s]}]}`, strings.Join(panels, ","))
}

// m1/host-screens AC-9: a section has a range picker, and a panel has details,
// a total, a meter's thresholds and a card that's left out without data.
func TestHostOverviewDeclarationsAreAccepted(test *testing.T) {
	cpu := metricsOf("core.cpu_usage_ratio")
	fourParts := metricsOf("core.memory_used_bytes", "core.memory_cached_bytes", "core.memory_free_bytes", "core.memory_total_bytes")
	cases := []struct {
		name        string
		declaration []byte
	}{
		{"a range picker", declarationWithRangePicker(chartOf("cpu", `{}`, cpu, ""))},
		{"a range without a range picker", declarationWithPanels(chartOf("cpu", `{}`, hourlyMetrics, ""))},
		{"four details", declarationWithPanels(chartOf("cpu", `{}`, cpu, detailsMember(detailOf("one", cpu), detailOf("two", cpu), detailOf("three", cpu), detailOf("four", cpu))))},
		{"three parts of a total, with a meter's thresholds", declarationWithPanels(chartOf("memory", `{"seriesKind": "partsOfWhole", "totalSeries": "core.memory_total_bytes", "thresholdsOf": "memory"}`, fourParts, ""))},
		{"a card that's left out without data", declarationWithPanels(chartOf("load", `{}`, metricsOf("core.load_average"), `, "omittedWithoutData": true`))},
		{"disk usage", declarationWithPanels(fmt.Sprintf(`{"id": "disks", "type": "diskUsage", "binding": %s, "layout": {"span": 6}}`, metricsOf("core.disk_used_bytes", "core.disk_total_bytes")))},
	}
	validator := newTestValidator(test)
	operations := openAPIOperations(test)
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			if validateError := validator.validateCore(testCase.declaration, operations); validateError != nil {
				test.Errorf("a valid core declaration was rejected:\n%v", validateError)
			}
		})
	}
}

// m1/host-screens AC-9: the same declarations with something wrong in them.
func TestHostOverviewDeclarationsAreChecked(test *testing.T) {
	cpu := metricsOf("core.cpu_usage_ratio")
	fourParts := metricsOf("core.memory_used_bytes", "core.memory_cached_bytes", "core.memory_free_bytes", "core.cpu_usage_ratio")
	const apiPanelWith = `{"id": "version", "type": "stat", "binding": {"kind": "api", "operation": "getVersion"}, "layout": {"span": 4}%s}`
	cases := []struct {
		name        string
		declaration []byte
		wantReason  string
	}{
		{"a range below a range picker", declarationWithRangePicker(chartOf("cpu", `{}`, hourlyMetrics, "")), `panel "cpu": has a range of its own`},
		{"a detail's range below a range picker", declarationWithRangePicker(chartOf("cpu", `{}`, cpu, detailsMember(detailOf("cores", hourlyMetrics)))), `panel "cores": has a range of its own`},
		{"a detail bound to an unknown series", declarationWithPanels(chartOf("cpu", `{}`, cpu, detailsMember(detailOf("cores", metricsOf("core.cpu_cores"))))), `panel "cores": binds to series "core.cpu_cores"`},
		{"a detail with its panel's ID", declarationWithPanels(chartOf("cpu", `{}`, cpu, detailsMember(detailOf("cpu", cpu)))), `panel "cpu": another panel has the same ID`},
		{"a detail with details", declarationWithPanels(chartOf("cpu", `{}`, cpu, fmt.Sprintf(`, "details": [{"id": "cores", "title": "Cores", "binding": %s, "details": []}]`, cpu))), "additional properties 'details' not allowed"},
		{"five details", declarationWithPanels(chartOf("cpu", `{}`, cpu, detailsMember(detailOf("one", cpu), detailOf("two", cpu), detailOf("three", cpu), detailOf("four", cpu), detailOf("five", cpu)))), "/details'"},
		{"details of a panel that isn't a chart", declarationWithPanels(fmt.Sprintf(apiPanelWith, detailsMember(detailOf("cores", cpu)))), "doesn't match the screen schema"},
		{"a total that isn't bound", declarationWithPanels(chartOf("memory", `{"totalSeries": "core.memory_total_bytes"}`, metricsOf("core.memory_used_bytes"), "")), `as ratios of "core.memory_total_bytes", so it has to bind to that`},
		{"a total of nothing", declarationWithPanels(chartOf("memory", `{"totalSeries": "core.memory_total_bytes"}`, metricsOf("core.memory_total_bytes"), "")), "and at least one other"},
		{"a detail's total that isn't bound", declarationWithPanels(chartOf("cpu", `{}`, cpu, fmt.Sprintf(`, "details": [{"id": "swap", "title": "Swap", "options": {"totalSeries": "core.swap_total_bytes"}, "binding": %s}]`, cpu))), `panel "swap": shows its series as ratios`},
		{"a fourth part without a total", declarationWithPanels(chartOf("memory", `{"seriesKind": "partsOfWhole"}`, fourParts, "")), "/binding/series'"},
		{"thresholds of a meter without any", declarationWithPanels(chartOf("load", `{"thresholdsOf": "load"}`, cpu, "")), "/options/thresholdsOf'"},
		{"a panel without metrics that's left out without data", declarationWithPanels(fmt.Sprintf(apiPanelWith, `, "omittedWithoutData": true`)), "doesn't match the screen schema"},
		{"disk usage of an API operation", declarationWithPanels(`{"id": "disks", "type": "diskUsage", "binding": {"kind": "api", "operation": "getVersion"}, "layout": {"span": 6}}`), "/binding'"},
	}
	validator := newTestValidator(test)
	operations := openAPIOperations(test)
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			checkRejected(test, validator.validateCore(testCase.declaration, operations), testCase.wantReason)
		})
	}
}

// m1/host-screens AC-9 and security.md: a module's details are held to the
// module's scope like its panels, and the core's panels and thresholds aren't
// a module's to use.
func TestModulesCannotReachOutsideThroughDetails(test *testing.T) {
	heartbeat := metricsOf("diagnostics.heartbeat")
	cases := []struct {
		name, panel, wantReason string
	}{
		{"a detail with a core series", chartOf("heartbeat", `{}`, heartbeat, detailsMember(detailOf("cpu", metricsOf("core.cpu_usage_ratio")))), `panel "cpu": binds to series "core.cpu_usage_ratio"`},
		{"a detail following a core series", chartOf("heartbeat", `{}`, heartbeat, fmt.Sprintf(`, "details": [{"id": "cpu", "title": "CPU", "binding": %s, "live": {"topic": "metricSamples", "machine": {"route": "machineId"}, "series": ["core.cpu_usage_ratio"]}}]`, heartbeat)), `panel "cpu": follows series "core.cpu_usage_ratio"`},
		{"the hub's thresholds", chartOf("heartbeat", `{"thresholdsOf": "disk"}`, heartbeat, ""), `draws the hub's thresholds of "disk"`},
		{"the core's disk usage", fmt.Sprintf(`{"id": "disks", "type": "diskUsage", "binding": %s, "layout": {"span": 6}}`, heartbeat), `panel "disks"`},
	}
	validator := newTestValidator(test)
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			checkRejected(test, moduleRejection(validator, declarationWithPanels(testCase.panel)), testCase.wantReason)
		})
	}
	accepted := declarationWithRangePicker(chartOf("heartbeat", `{}`, heartbeat, detailsMember(detailOf("more", heartbeat))))
	if validateError := moduleRejection(validator, accepted); validateError != nil {
		test.Errorf("a module's chart with details within its scope was rejected:\n%v", validateError)
	}
}
