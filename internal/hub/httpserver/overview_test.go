package httpserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/host-screens; AC numbers refer to it.

// registerUp registers a machine that is up, with samples stored just now, and
// returns its ID. Call it once for each API.
func (api *machineAPI) registerUp(test *testing.T, samples ...*agentprotocol.MetricSample) string {
	test.Helper()
	machineID := api.registerWithAgent(test, "v0.2.0")
	_, insertError := api.mainDatabase.ExecContext(context.Background(), `
		INSERT INTO agent_cas (id, algorithm, certificate, created_at) VALUES ('ca', 'ed25519', x'00', '');
		INSERT INTO agent_certificates (machine_id, role, certificate, fingerprint, serial, not_before, not_after, agent_ca_id, first_presented_at)
		VALUES (?, 'current', x'00', '', '', 0, 0, 'ca', 1)`, machineID)
	if insertError != nil {
		test.Fatal(insertError)
	}
	if len(samples) > 0 {
		if _, drops, writeError := api.metricsStore.Write(context.Background(), machineID, samples); writeError != nil || drops.Count() != 0 {
			test.Fatalf("storing samples dropped %+v and returned %v", drops, writeError)
		}
	}
	api.metricTimes = map[string]machines.MetricTimes{machineID: {UpSince: api.current, SampleStoredAt: api.current}}
	return machineID
}

// coreSample is a sample taken age ago, with the one label given, if any.
func (api *machineAPI) coreSample(name string, value float64, age time.Duration, label ...string) *agentprotocol.MetricSample {
	labels := map[string]string{}
	if len(label) == 2 {
		labels[label[0]] = label[1]
	}
	return &agentprotocol.MetricSample{
		Namespace: "core", Name: name, Labels: labels, TimestampUnixMilliseconds: api.current.Add(-age).UnixMilli(), Value: value,
	}
}

// usualSamples are a collection with every meter, the disk past its critical
// mark and a sensor past its own that isn't the hottest, and an earlier one that
// only the CPU's average has.
func (api *machineAPI) usualSamples() []*agentprotocol.MetricSample {
	return []*agentprotocol.MetricSample{
		api.coreSample("cpu_usage_ratio", 0.25, 0), api.coreSample("cpu_usage_ratio", 0.75, time.Minute),
		api.coreSample("memory_used_bytes", 4, 0), api.coreSample("memory_total_bytes", 8, 0),
		api.coreSample("disk_used_bytes", 93, 0, "mount", "/var"), api.coreSample("disk_total_bytes", 100, 0, "mount", "/var"),
		api.coreSample("temperature_celsius", 85.5, 0, "sensor", "nvme"), api.coreSample("temperature_high_celsius", 85, 0, "sensor", "nvme"),
		api.coreSample("temperature_celsius", 90, 0, "sensor", "board"), api.coreSample("uptime_seconds", 3600.7, 0),
	}
}

// getBody returns the body of a GET of path, which must be a 200 with JSON.
func (api *machineAPI) getBody(test *testing.T, path string) string {
	test.Helper()
	response, _ := serve(api.operations, newRequest(http.MethodGet, path, nil))
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
		test.Fatalf("GET %s gave %d %s, want 200 with JSON", path, response.Code, response.Body.String())
	}
	return strings.TrimSpace(response.Body.String())
}

// checkParts checks that body has each of parts, and none of absentNames as the
// name of a field.
func checkParts(test *testing.T, name, body string, parts, absentNames []string) {
	test.Helper()
	for _, part := range parts {
		if !strings.Contains(body, part) {
			test.Errorf("%s: the body is %s, want it to have %s", name, body, part)
		}
	}
	for _, absentName := range absentNames {
		if strings.Contains(body, fmt.Sprintf("%q:", absentName)) {
			test.Errorf("%s: the body is %s, want no %s", name, body, absentName)
		}
	}
}

// AC-3, AC-5: a machine carries its meters, each with its state and, for the
// disk and the sensor, its name, with its uptime and total memory, from the
// metrics that are stored. A full disk adds a condition, which makes it critical.
func TestMachineHasItsMeters(test *testing.T) {
	api := newMachineAPI(test)
	machineID := api.registerUp(test, api.usualSamples()...)
	for _, path := range []string{"/api/v1/machines", machinePath(machineID)} {
		checkParts(test, path, api.getBody(test, path), []string{
			`"health":"critical"`, `"healthCause":{"code":"diskHigh","reason":"/var 93% full","severity":"critical"}`,
			`"conditions":[{"code":"diskHigh","reason":"/var 93% full","severity":"critical"},{"code":"temperatureHigh","reason":"nvme at 85 °C","severity":"warning"}]`,
			`"meters":{"cpu":{"state":"healthy","value":0.25},"disk":{"name":"/var","state":"critical","value":0.93},` +
				`"memory":{"state":"healthy","value":0.5},"temperature":{"name":"nvme","state":"warning","value":85.5}}`,
			`"uptimeSeconds":3600`, `"totalMemoryBytes":8`, `"metricsUnavailable":false`,
		}, nil)
	}

	api.connections = nil
	checkParts(test, "down", api.getBody(test, machinePath(machineID)),
		[]string{`"health":"down"`, `"meters":{}`, `"totalMemoryBytes":8`, `"metricsUnavailable":false`}, []string{"uptimeSeconds"})
}

// AC-1 (settled: healthCause): a machine carries the condition that its health
// comes from: the first it lists, whatever else is off.
func TestMachineHasTheCauseOfItsHealth(test *testing.T) {
	api := newMachineAPI(test)
	machineID := api.registerUp(test, api.usualSamples()...)
	if _, updateError := api.mainDatabase.ExecContext(context.Background(), "UPDATE machines SET clock_offset_milliseconds = 30001"); updateError != nil {
		test.Fatal(updateError)
	}
	checkParts(test, "clock skewed, with a critical disk", api.getBody(test, machinePath(machineID)), []string{
		`"conditions":[{"code":"diskHigh",`, `{"code":"clockSkewed",`, `"health":"critical"`,
		`"healthCause":{"code":"diskHigh","reason":"/var 93% full","severity":"critical"}`,
	}, nil)
}

// AC-3 (settled): the machines and the overview are served when metrics.db can't
// be read, flagged and without meters.
func TestMachinesAreServedWithoutTheMetricsDatabase(test *testing.T) {
	api := newMachineAPI(test)
	machineID := api.registerUp(test, api.usualSamples()...)
	if closeError := api.metricsStore.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	for _, path := range []string{"/api/v1/machines", machinePath(machineID)} {
		checkParts(test, path, api.getBody(test, path),
			[]string{`"health":"healthy"`, `"conditions":[]`, `"meters":{}`, `"metricsUnavailable":true`}, []string{"uptimeSeconds", "totalMemoryBytes"})
	}
	checkParts(test, "overview", api.getBody(test, "/api/v1/overview"),
		[]string{`"healthy":1`, `"total":1`, `"needsAttention":[]`, `"hotSpots":{}`, `"metricsUnavailable":true`}, nil)
}

// AC-6: the overview as the contract has it, with the CPU's average over the
// last 5 minutes, and empty without machines.
func TestGetOverview(test *testing.T) {
	api := newMachineAPI(test)
	wantEmpty := `{"counts":{"critical":0,"down":0,"healthy":0,"informational":0,"total":0,"warning":0},"hotSpots":{},"metricsUnavailable":false,"needsAttention":[]}`
	if body := api.getBody(test, "/api/v1/overview"); body != wantEmpty {
		test.Errorf("without machines the overview is %s, want %s", body, wantEmpty)
	}

	machineID := api.registerUp(test, api.usualSamples()...)
	machine := fmt.Sprintf(`"machine":{"chipColor":"aqua","displayName":"NAS","id":"%s"}`, machineID)
	want := fmt.Sprintf(`{"counts":{"critical":1,"down":0,"healthy":0,"informational":0,"total":1,"warning":1},`+
		`"hotSpots":{"cpu":{%[1]s,"meter":{"state":"healthy","value":0.5}},"disk":{%[1]s,"meter":{"name":"/var","state":"critical","value":0.93}},`+
		`"temperature":{%[1]s,"meter":{"name":"board","state":"healthy","value":90}}},"metricsUnavailable":false,`+
		`"needsAttention":[{"condition":{"code":"diskHigh","reason":"/var 93%% full","severity":"critical"},%[1]s},`+
		`{"condition":{"code":"temperatureHigh","reason":"nvme at 85 °C","severity":"warning"},%[1]s}]}`, machine)
	if body := api.getBody(test, "/api/v1/overview"); body != want {
		test.Errorf("the overview is\n%s\nwant\n%s", body, want)
	}
}

// AC-6: each count is that of its own health. They all differ, so no two can be
// mixed up.
func TestOverviewCountsEachHealth(test *testing.T) {
	api := newMachineAPI(test)
	api.connections, api.metricTimes = map[string]machines.ConnectionStatus{}, map[string]machines.MetricTimes{}
	execute := func(statement string, arguments ...any) {
		test.Helper()
		if _, executeError := api.mainDatabase.ExecContext(context.Background(), statement, arguments...); executeError != nil {
			test.Fatal(executeError)
		}
	}
	execute("INSERT INTO agent_cas (id, algorithm, certificate, created_at) VALUES ('ca', 'ed25519', x'00', '')")
	registerEach := func(health machines.Health, count int) {
		for number := range count {
			machineID := api.register(test, fmt.Sprintf(`{"address": "%[1]s-%[2]d.example.com", "displayName": "%[1]s %[2]d", "platform": "linux"}`, health, number)).MachineID
			if health == machines.HealthInformational {
				continue // It waits for its agent.
			}
			execute(`INSERT INTO agent_certificates (machine_id, role, certificate, fingerprint, serial, not_before, not_after, agent_ca_id, first_presented_at)
				VALUES (?, 'current', x'00', '', '', 0, 0, 'ca', 1)`, machineID)
			if health == machines.HealthDown {
				continue // It isn't connected.
			}
			api.connections[machineID] = machines.ConnectionUp
			api.metricTimes[machineID] = machines.MetricTimes{UpSince: api.current.Add(-time.Hour), SampleStoredAt: api.current}
			if health == machines.HealthCritical {
				api.metricTimes[machineID] = machines.MetricTimes{UpSince: api.current.Add(-time.Hour)}
			}
			if health == machines.HealthWarning {
				execute("UPDATE machines SET clock_offset_milliseconds = 30001 WHERE id = ?", machineID)
			}
		}
	}
	registerEach(machines.HealthDown, 1)
	registerEach(machines.HealthCritical, 2)
	registerEach(machines.HealthWarning, 3)
	registerEach(machines.HealthInformational, 4)
	registerEach(machines.HealthHealthy, 5)

	checkParts(test, "overview", api.getBody(test, "/api/v1/overview"),
		[]string{`"counts":{"critical":2,"down":1,"healthy":5,"informational":4,"total":15,"warning":3}`}, nil)
}

// AC-3: the thresholds are served from the hub's constants, so that the UI has
// no copy.
func TestGetMeterThresholds(test *testing.T) {
	want := `{"disk":{"critical":0.9,"warning":0.8},"memory":{"critical":0.95,"warning":0.9}}`
	if body := newMachineAPI(test).getBody(test, "/api/v1/metrics/thresholds"); body != want {
		test.Errorf("the thresholds are %s, want %s", body, want)
	}
}
