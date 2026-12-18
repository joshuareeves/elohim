package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"elohim/internal/shared/agentprotocol"
)

// m1/metrics-collection AC-4, AC-11: what the run command's agent collects
// from its machine reaches the hub, over the real mTLS: exactly the series of
// this host root, stamped with the time they were collected.
func TestRunStreamsTheMachinesMetrics(test *testing.T) {
	hostRoot := test.TempDir()
	for path, content := range map[string]string{
		"proc/loadavg":                         "0.25 0.5 1.75 1/400 1000\n",
		"proc/uptime":                          "86400.50 340000.10\n",
		"sys/class/thermal/thermal_zone0/type": "cpu-thermal\n",
		"sys/class/thermal/thermal_zone0/temp": "47500\n",
	} {
		file := filepath.Join(hostRoot, path)
		if createError := os.MkdirAll(filepath.Dir(file), 0o700); createError != nil {
			test.Fatal(createError)
		}
		if writeError := os.WriteFile(file, []byte(content), 0o600); writeError != nil {
			test.Fatal(writeError)
		}
	}
	hub := newTestHub(test)
	stateDirectory := test.TempDir()
	if saveError := SaveState(stateDirectory, enrolledState(test, hub.pin)); saveError != nil {
		test.Fatal(saveError)
	}

	started := time.Now()
	address := startRunUnder(test, stateDirectory, hostRoot)
	client := dialAgent(test, address, hubTLSConfig(test, hub.presented(), nil), agentprotocol.HubDialOptions()...)
	batch, receiveError := openMetricStream(test, client).Recv()
	if receiveError != nil {
		test.Fatalf("receiving the first collection: %v", receiveError)
	}
	received := time.Now()

	// The collections are 15 seconds apart, so this is the one at the start.
	collectedAt := batch.GetSamples()[0].GetTimestampUnixMilliseconds()
	if collectedAt < started.UnixMilli() || collectedAt > received.UnixMilli() {
		test.Errorf("the collection's time is %v, want one between %v and %v", time.UnixMilli(collectedAt), started, received)
	}
	coreSample := func(name string, labels map[string]string, value float64) *agentprotocol.MetricSample {
		return &agentprotocol.MetricSample{Namespace: "core", Name: name, Labels: labels, TimestampUnixMilliseconds: collectedAt, Value: value}
	}
	want := &agentprotocol.MetricBatch{BatchNumber: 1, Samples: []*agentprotocol.MetricSample{
		coreSample("uptime_seconds", nil, 86400.5),
		coreSample("load_average", map[string]string{"window": "1m"}, 0.25),
		coreSample("load_average", map[string]string{"window": "5m"}, 0.5),
		coreSample("load_average", map[string]string{"window": "15m"}, 1.75),
		coreSample("temperature_celsius", map[string]string{"sensor": "cpu_thermal"}, 47.5),
	}}
	if !proto.Equal(batch, want) {
		test.Errorf("received %v, want %v", batch, want)
	}
}
