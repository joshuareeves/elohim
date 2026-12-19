package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"elohim/internal/shared/agentprotocol"
)

// writeMachineFiles writes the files of a machine, by path below root.
func writeMachineFiles(test *testing.T, root string, files map[string]string) {
	test.Helper()
	for path, content := range files {
		file := filepath.Join(root, path)
		if createError := os.MkdirAll(filepath.Dir(file), 0o700); createError != nil {
			test.Fatal(createError)
		}
		if writeError := os.WriteFile(file, []byte(content), 0o600); writeError != nil {
			test.Fatal(writeError)
		}
	}
}

// m1/metrics-collection AC-4, AC-11: what the run command's agent collects
// from its machine reaches the hub, over the real mTLS: exactly the series of
// this host root, stamped with the time they were collected.
func TestRunStreamsTheMachinesMetrics(test *testing.T) {
	hostRoot := test.TempDir()
	writeMachineFiles(test, hostRoot, map[string]string{
		"proc/loadavg":                         "0.25 0.5 1.75 1/400 1000\n",
		"proc/uptime":                          "86400.50 340000.10\n",
		"sys/class/thermal/thermal_zone0/type": "cpu-thermal\n",
		"sys/class/thermal/thermal_zone0/temp": "47500\n",
	})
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

// m1/install-bundles AC-7 (settled: the connection report reads through the
// host root too): the run command's agent in a container reports its host,
// here a Raspberry Pi. The link at /proc/device-tree leads out of the host
// root, as the kernel's does, and the agent doesn't report the model there.
func TestRunReportsTheMachineUnderTheHostRoot(test *testing.T) {
	containerRoot := test.TempDir()
	writeMachineFiles(test, containerRoot, map[string]string{
		"sys/firmware/devicetree/base/model": "the container's\x00",
	})
	hostRoot := filepath.Join(containerRoot, "host")
	writeMachineFiles(test, hostRoot, map[string]string{
		"usr/lib/os-release":                 debianOSRelease,
		"proc/cpuinfo":                       intelCPUInformation,
		"sys/firmware/devicetree/base/model": "Raspberry Pi 5 Model B Rev 1.0\x00",
	})
	for link, target := range map[string]string{
		"etc/os-release": "../usr/lib/os-release", "proc/device-tree": filepath.Join(containerRoot, "sys/firmware/devicetree/base"),
	} {
		path := filepath.Join(hostRoot, link)
		if createError := os.MkdirAll(filepath.Dir(path), 0o700); createError != nil {
			test.Fatal(createError)
		}
		if linkError := os.Symlink(target, path); linkError != nil {
			test.Fatal(linkError)
		}
	}
	hub := newTestHub(test)
	stateDirectory := test.TempDir()
	if saveError := SaveState(stateDirectory, enrolledState(test, hub.pin)); saveError != nil {
		test.Fatal(saveError)
	}

	client := dialAgent(test, startRunUnder(test, stateDirectory, hostRoot), hubTLSConfig(test, hub.presented(), nil))
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	response, reportError := client.GetConnectionReport(timeoutContext, &agentprotocol.GetConnectionReportRequest{})
	if reportError != nil {
		test.Fatal(reportError)
	}
	report := response.GetConnectionReport()
	got := MachineDetails{
		OSVersion: report.GetOsVersion(), OSID: report.GetOsId(), HardwareModel: report.GetHardwareModel(), CPUModel: report.GetCpuModel(),
	}
	want := MachineDetails{
		OSVersion: "13", OSID: "debian", HardwareModel: "Raspberry Pi 5 Model B Rev 1.0", CPUModel: "11th Gen Intel(R) Core(TM) i5-11500 @ 2.70GHz",
	}
	if got != want {
		test.Errorf("the agent reports %+v, want its host's %+v", got, want)
	}
}
