package collector

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"elohim/internal/shared/agentprotocol"
)

// AC-9: an over-long mount path costs its own two series and nothing else.
func TestOverlongMountPathIsDropped(test *testing.T) {
	machine := emptyMachine(test, test.TempDir())
	overlongPath := "/" + strings.Repeat("a", agentprotocol.MaximumLabelValueBytes)
	machine.fileSystems["/"] = unix.Statfs_t{Frsize: 1, Blocks: 10, Bfree: 4, Bavail: 3}
	machine.fileSystems[overlongPath] = machine.fileSystems["/"]
	machine.write("proc/1/mountinfo", fmt.Sprintf("1 1 8:1 / / rw - ext4 a rw\n2 1 8:2 / %s rw - ext4 b rw\n", overlongPath))
	want := map[string]float64{`core.disk_used_bytes{mount="/"}`: 6, `core.disk_total_bytes{mount="/"}`: 9}
	for range 3 {
		wantValues(test, machine.collectAfter(15*time.Second), want)
	}
	if count := strings.Count(machine.logs.String(), `"reason":"labelValueTooLong"`); count != 2 {
		test.Errorf("logged %d lines about the path, want one for each of its two series:\n%s", count, machine.logs)
	}
}

// AC-9 (settled: the order within core): a machine with more cores than an
// agent may have series loses cores, the last ones, and nothing else.
func TestManyCoresLoseOnlyCores(test *testing.T) {
	const coreCount = 600
	machine := fixtureMachine(test, "docker-host")
	expected := without(expectedSeries(test, "docker-host"), "core.cpu_")
	cpuLines := func(busy, idle int) string {
		var lines strings.Builder
		fmt.Fprintf(&lines, "cpu %d 0 0 %d 0 0 0 0 0 0\n", busy*coreCount, idle*coreCount)
		for core := range coreCount {
			fmt.Fprintf(&lines, "cpu%d %d 0 0 %d 0 0 0 0 0 0\n", core, busy, idle)
		}
		return lines.String()
	}
	machine.write("proc/stat", cpuLines(100, 100))
	machine.collect()
	machine.addArchive(readFixture(test, "docker-host", "second.txt"))
	machine.write("proc/stat", cpuLines(400, 1300))

	expected["core.cpu_usage_ratio{}"] = 0.2
	for _, state := range cpuStates {
		expected[fmt.Sprintf("core.cpu_time_ratio{state=%q}", state)] = 0
	}
	expected[`core.cpu_time_ratio{state="user"}`] = 0.2
	expected[`core.cpu_time_ratio{state="idle"}`] = 0.8
	for core := 0; len(expected) < agentprotocol.MaximumSeriesPerAgent; core++ {
		expected[fmt.Sprintf(`core.cpu_core_usage_ratio{core="%d"}`, core)] = 0.2
	}
	wantValues(test, machine.collectAfter(15*time.Second), expected)
}
