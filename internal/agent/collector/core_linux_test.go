package collector

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"elohim/internal/shared/agentprotocol"
)

// AC-4, AC-5, AC-7: each fixture machine produces exactly its series, with
// their labels and values: none missing, none extra (containers' interfaces
// and mounts, bridges, tunnels, arrays, snapshots, mirrored thermal zones,
// implausible temperatures). A first collection has no rates or ratios. Nothing
// is logged, because nothing on these machines is out of order.
func TestFixtureMachinesProduceExactlyTheirSeries(test *testing.T) {
	for _, name := range []string{"docker-host", "raspberry-pi", "many-core-host", "raid-host", "zfs-host"} {
		test.Run(name, func(test *testing.T) {
			machine := fixtureMachine(test, name)
			expected := expectedSeries(test, name)

			first := machine.collect()
			wantedFirst := without(expected, intervalSeries...)
			for series := range wantedFirst {
				if _, found := first[series]; !found {
					test.Errorf("the first collection lacks %s", series)
				}
			}
			for series := range first {
				if _, isWanted := wantedFirst[series]; !isWanted {
					test.Errorf("the first collection has %s", series)
				}
			}

			machine.addArchive(readFixture(test, name, "second.txt"))
			wantValues(test, machine.collectAfter(15*time.Second), expected)
			for _, sample := range machine.delivered {
				if sample.GetTimestampUnixMilliseconds() != machine.now.UnixMilli() {
					test.Fatalf("%s has the timestamp %d, want the collection's %d", sample.GetName(), sample.GetTimestampUnixMilliseconds(), machine.now.UnixMilli())
				}
				if rejection := agentprotocol.CheckMetricSample(sample); rejection != "" {
					test.Errorf("%s breaks the protocol's limits: %s", sample.GetName(), rejection)
				}
			}
			machine.wantNoLogs()
		})
	}
}

// AC-4: used, cached and free memory add up to the total, with ZFS' cache
// counted as cached.
func TestMemoryAddsUp(test *testing.T) {
	for _, name := range []string{"docker-host", "zfs-host"} {
		values := fixtureMachine(test, name).collect()
		sum := values["core.memory_used_bytes{}"] + values["core.memory_cached_bytes{}"] + values["core.memory_free_bytes{}"]
		if total := values["core.memory_total_bytes{}"]; sum != total || total == 0 {
			test.Errorf("%s: used, cached and free are %v together, want the total %v", name, sum, total)
		}
	}
}

// AC-4: amounts that the kernel counted at different moments never make
// used or cached memory negative.
func TestMemoryIsNeverNegative(test *testing.T) {
	const form = "MemTotal: 1000 kB\nMemFree: 400 kB\nBuffers: 0 kB\nCached: %d kB\nSReclaimable: 0 kB\nShmem: %d kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n"
	cases := map[string]struct {
		cached, shared                         int
		wantCachedKibibytes, wantUsedKibibytes float64
	}{
		"more cache than memory in use": {cached: 700, wantCachedKibibytes: 600},
		"more shared memory than cache": {cached: 10, shared: 30, wantUsedKibibytes: 600},
	}
	for name, memoryCase := range cases {
		machine := emptyMachine(test, test.TempDir())
		machine.write("proc/meminfo", fmt.Sprintf(form, memoryCase.cached, memoryCase.shared))
		values := machine.collect()
		if cached := values["core.memory_cached_bytes{}"]; cached != memoryCase.wantCachedKibibytes*1024 {
			test.Errorf("%s: cached is %v, want %v KiB", name, cached, memoryCase.wantCachedKibibytes)
		}
		if used := values["core.memory_used_bytes{}"]; used != memoryCase.wantUsedKibibytes*1024 {
			test.Errorf("%s: used is %v, want %v KiB", name, used, memoryCase.wantUsedKibibytes)
		}
	}
}

// AC-6: an agent in a container reads its host under the host root, and never
// its own files: here the container's are a Raspberry Pi's. The paths asked
// for their free space are under the host root too; the labels are the host's
// own paths.
func TestContainerAgentReadsTheHostRoot(test *testing.T) {
	containerRoot := test.TempDir()
	container := emptyMachine(test, containerRoot)
	container.addFixture("raspberry-pi")
	host := emptyMachine(test, filepath.Join(containerRoot, "host"))
	host.addFixture("docker-host")

	for name, machine := range map[string]*testMachine{"raspberry-pi": container, "docker-host": host} {
		machine.collect()
		machine.addArchive(readFixture(test, name, "second.txt"))
		for _, problem := range differences(machine.collectAfter(15*time.Second), expectedSeries(test, name)) {
			test.Errorf("%s: %s", name, problem)
		}
		machine.wantNoLogs()
	}
	hostRoot := host.root
	wantAsked := []string{hostRoot, filepath.Join(hostRoot, "boot"), filepath.Join(hostRoot, "boot/efi"), filepath.Join(hostRoot, "mnt/usb backup")}
	slices.Sort(host.asked)
	if asked := slices.Compact(host.asked); !slices.Equal(asked, wantAsked) {
		test.Errorf("statfs was called with %q, want %q", asked, wantAsked)
	}
}

// AC-6 (security: paths stay under their root): no mount path leads out of
// the host root.
func TestHostPathStaysUnderTheHostRoot(test *testing.T) {
	for hostRoot, cases := range map[string]map[string]string{
		"/":     {"/": "/", "/boot/efi": "/boot/efi", "/../etc": "/etc"},
		"/host": {"/": "/host", "/boot/efi": "/host/boot/efi", "/../etc": "/host/etc", "../../etc": "/host/etc"},
	} {
		reader := newCoreReaderWith(hostRoot, nil, nil)
		for path, want := range cases {
			if got := reader.hostPath(path); got != want {
				test.Errorf("under %s, %s is at %s, want %s", hostRoot, path, got, want)
			}
		}
	}
}

// AC-4: rates divide by the time measured between two collections, not by the
// interval they are meant to have.
func TestRatesUseTheMeasuredTime(test *testing.T) {
	machine := fixtureMachine(test, "docker-host")
	machine.collect()
	machine.addArchive(readFixture(test, "docker-host", "second.txt"))
	values := machine.collectAfter(30 * time.Second)
	for series, want := range map[string]float64{
		`core.disk_read_bytes_per_second{device="nvme0n1"}`:          512000,
		`core.network_receive_bytes_per_second{interface="eno1"}`:    50000,
		`core.network_transmit_bytes_per_second{interface="eno1"}`:   25000,
		`core.cpu_core_usage_ratio{core="0"}`:                        0.5,
		`core.disk_write_bytes_per_second{device="nvme0n1"}`:         1024000,
		`core.network_receive_bytes_per_second{interface="wlp58s0"}`: 0,
	} {
		if got, found := values[series]; !found || got != want {
			test.Errorf("%s is %v (found: %v), want %v", series, got, found, want)
		}
	}
}

// The rates of a transferMachine.
const (
	readRate     = `core.disk_read_bytes_per_second{device="sda"}`
	writeRate    = `core.disk_write_bytes_per_second{device="sda"}`
	receiveRate  = `core.network_receive_bytes_per_second{interface="eth0"}`
	transmitRate = `core.network_transmit_bytes_per_second{interface="eth0"}`
)

// transferMachine returns a machine with only a disk and an interface, and
// the function that sets their counters.
func transferMachine(test *testing.T) (
	machine *testMachine, writeCounters func(sectorsRead, sectorsWritten, bytesReceived, bytesTransmitted int),
) {
	test.Helper()
	machine = emptyMachine(test, test.TempDir())
	machine.write("sys/devices/sda/device/type", "0\n")
	machine.link("sys/block/sda", "../devices/sda")
	machine.write("sys/devices/eth0/device/uevent", "")
	machine.link("sys/class/net/eth0", "../../devices/eth0")
	return machine, func(sectorsRead, sectorsWritten, bytesReceived, bytesTransmitted int) {
		machine.write("sys/block/sda/stat", fmt.Sprintf("1 1 %d 1 1 1 %d 1 0 1 1\n", sectorsRead, sectorsWritten))
		machine.write("sys/class/net/eth0/statistics/rx_bytes", fmt.Sprintf("%d\n", bytesReceived))
		machine.write("sys/class/net/eth0/statistics/tx_bytes", fmt.Sprintf("%d\n", bytesTransmitted))
	}
}

// AC-4: a disk or network counter that went backwards drops its own rate for
// that interval and nothing else, and the next interval has it again.
func TestCounterThatWentBackwardsDropsItsRate(test *testing.T) {
	machine, writeCounters := transferMachine(test)
	writeCounters(1000, 1000, 1000, 1000)
	machine.collect()
	writeCounters(10, 1030, 1150, 20)
	wantValues(test, machine.collectAfter(15*time.Second), map[string]float64{writeRate: 1024, receiveRate: 10, diskWriteTotal: 1024, receiveTotal: 10})
	writeCounters(40, 1060, 1300, 170)
	wantValues(test, machine.collectAfter(15*time.Second), map[string]float64{
		readRate: 1024, writeRate: 1024, receiveRate: 10, transmitRate: 10, diskReadTotal: 1024, diskWriteTotal: 1024, receiveTotal: 10, transmitTotal: 10,
	})

	// A device needs to have been there in the collection just before.
	machine.remove("sys/block/sda")
	wantValues(test, only(machine.collectAfter(15*time.Second), "core.disk"), map[string]float64{})
	machine.link("sys/block/sda", "../devices/sda")
	writeCounters(1000, 2000, 1300, 170)
	wantValues(test, only(machine.collectAfter(15*time.Second), "core.disk"), map[string]float64{})
}

// AC-4: a clock that was set back or stands still between two collections
// makes no rates, which would be negative or infinite. The next interval has
// them again, over the time since that collection.
func TestNoRatesWithoutElapsedTime(test *testing.T) {
	for name, elapsed := range map[string]time.Duration{"set back": -time.Hour, "standing still": 0} {
		test.Run(name, func(test *testing.T) {
			machine, writeCounters := transferMachine(test)
			writeCounters(1000, 1000, 1000, 1000)
			machine.collect()
			// Over no time, the disk's reads would be infinite and the others,
			// which haven't moved, not a number.
			writeCounters(1030, 1000, 1000, 1000)
			wantValues(test, machine.collectAfter(elapsed), map[string]float64{})
			writeCounters(1060, 1060, 1150, 1300)
			wantValues(test, machine.collectAfter(15*time.Second), map[string]float64{
				readRate: 1024, writeRate: 2048, receiveRate: 10, transmitRate: 20, diskReadTotal: 1024, diskWriteTotal: 2048, receiveTotal: 10, transmitTotal: 20,
			})
			// The limits stage would drop infinite rates too, but with a
			// warning.
			if logged := machine.logs.String(); strings.Contains(logged, "dropping") {
				test.Errorf("logged a dropped series:\n%s", logged)
			}
		})
	}
}

// AC-4 (settled: CPU): a state that went backwards counts as 0 and the others
// keep their shares; without any growth there are no ratios.
func TestTimeRatios(test *testing.T) {
	before := cpuTimes{100, 100, 100, 100, 100, 100, 100, 100}
	ratios, usage, hasRatios := timeRatios(before, cpuTimes{110, 110, 110, 150, 40, 110, 105, 105})
	if want := [8]float64{0.1, 0.1, 0.1, 0.5, 0, 0.1, 0.05, 0.05}; !hasRatios || ratios != want {
		test.Errorf("ratios are %v (%v), want %v", ratios, hasRatios, want)
	}
	if usage < 0.499999 || usage > 0.500001 {
		test.Errorf("usage is %v, want 0.5: all but idle and iowait", usage)
	}
	for name, after := range map[string]cpuTimes{"no growth": before, "a reset": {1, 1, 1, 1, 1, 1, 1, 1}} {
		if _, _, hasRatios := timeRatios(before, after); hasRatios {
			test.Errorf("%s has ratios", name)
		}
	}
	if _, usage, _ := timeRatios(cpuTimes{}, cpuTimes{1, 1, 1, 0, 0, 1, 1, 1}); usage > 1 {
		test.Errorf("a busy CPU's usage is %v, want at most 1", usage)
	}
}

// AC-4 (settled: a source that can't be read): it costs only its own series,
// and is logged when it starts failing, not again until it has recovered.
func TestUnreadableSourceCostsOnlyItsOwnSeries(test *testing.T) {
	cases := map[string]struct {
		path string
		// lost are the prefixes of the series that go missing.
		lost []string
	}{
		"the CPU's times":      {"proc/stat", []string{"core.cpu_"}},
		"the load averages":    {"proc/loadavg", []string{"core.load_"}},
		"the uptime":           {"proc/uptime", []string{"core.uptime_"}},
		"memory":               {"proc/meminfo", []string{"core.memory_", "core.swap_"}},
		"ZFS' cache":           {"proc/spl/kstat/zfs/arcstats", []string{"core.memory_used_", "core.memory_cached_"}},
		"the mounts":           {"proc/1/mountinfo", []string{"core.disk_used_", "core.disk_total_"}},
		"a disk's statistics":  {"sys/devices/pci0000:00/0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0/block/sda/stat", []string{`core.disk_read_bytes_per_second{device="sda"}`, `core.disk_write_bytes_per_second{device="sda"}`}},
		"an interface's bytes": {"sys/devices/pci0000:00/0000:00:02.1/0000:02:00.0/net/enp2s0/statistics/rx_bytes", []string{"core.network_"}},
		"a sensor":             {"sys/devices/pci0000:00/0000:00:18.3/hwmon/hwmon1/temp1_input", []string{`core.temperature_celsius{sensor="k10temp_tctl"}`}},
		"a threshold":          {"sys/devices/pci0000:00/0000:00:01.1/0000:01:00.0/nvme/nvme0/hwmon0/temp1_max", []string{"core.temperature_high_"}},
	}
	for name, sourceCase := range cases {
		contents := map[string]string{"can't be read": "", "holds something else": "\x00\xffnot what it should be\n\n"}
		for failure, content := range contents {
			test.Run(name+" "+failure, func(test *testing.T) {
				machine := fixtureMachine(test, "zfs-host")
				machine.collect()
				machine.addArchive(readFixture(test, "zfs-host", "second.txt"))
				original := machine.read(sourceCase.path)
				if content == "" {
					machine.makeUnreadable(sourceCase.path)
				} else {
					machine.write(sourceCase.path, content)
				}
				wanted := without(expectedSeries(test, "zfs-host"), sourceCase.lost...)
				if name == "a disk's statistics" {
					// The other two disks still add up: without sda's 5120000
					// read and 1024000 written.
					wanted[diskReadTotal], wanted[diskWriteTotal] = 5_120_000, 1_536_000
				}
				wantValues(test, machine.collectAfter(15*time.Second), wanted)
				if name == "the mounts" && content != "" {
					return // not an error: a list without any mount the agent knows
				}

				// Failing on, then recovering, then failing again.
				machine.collectAfter(15 * time.Second)
				if lines := strings.Count(machine.logs.String(), "\n"); lines != 1 {
					test.Errorf("logged %d lines for two failures in a row, want 1:\n%s", lines, machine.logs)
				}
				machine.remove(sourceCase.path)
				machine.write(sourceCase.path, original)
				machine.collectAfter(15 * time.Second)
				machine.makeUnreadable(sourceCase.path)
				machine.collectAfter(15 * time.Second)
				if lines := strings.Count(machine.logs.String(), "\n"); lines != 2 {
					test.Errorf("logged %d lines after recovering and failing again, want 2:\n%s", lines, machine.logs)
				}
			})
		}
	}
}

// AC-4: a machine without any of the files, such as under a wrong host root,
// delivers nothing and says so once.
func TestMachineWithoutFilesDeliversNothing(test *testing.T) {
	machine := emptyMachine(test, test.TempDir())
	for range 3 {
		machine.collectAfter(15 * time.Second)
		if machine.delivered != nil {
			test.Errorf("delivered %v, want no collection", machine.delivered)
		}
	}
	for _, source := range []string{"proc/stat", "proc/loadavg", "proc/uptime", "proc/meminfo", "proc/1/mountinfo", "sys/block", "sys/class/net"} {
		if count := strings.Count(machine.logs.String(), fmt.Sprintf(`"source":%q`, source)); count != 1 {
			test.Errorf("%s was logged %d times, want once:\n%s", source, count, machine.logs)
		}
	}
}

// Security (untrusted content): what others can put into these files costs at
// most its own line. An overlay mount's options can be longer than the agent
// reads, and a list can be endless.
func TestOverlongContentIsBounded(test *testing.T) {
	const ext4Mount = "27 1 253:0 / / rw shared:1 - ext4 /dev/sda1 rw\n"
	overlayMount := fmt.Sprintf("30 27 0:60 / /merged rw - overlay overlay rw,lowerdir=%s\n", strings.Repeat("/layer:", 100_000))
	machine := emptyMachine(test, test.TempDir())
	machine.fileSystems["/"] = unix.Statfs_t{Frsize: 1, Blocks: 10, Bfree: 4, Bavail: 3}
	want := map[string]float64{`core.disk_used_bytes{mount="/"}`: 6, `core.disk_total_bytes{mount="/"}`: 9}

	machine.write("proc/1/mountinfo", overlayMount+ext4Mount+overlayMount)
	wantValues(test, machine.collect(), want)

	machine.write("proc/1/mountinfo", ext4Mount+strings.Repeat(overlayMount, maximumLinesFileBytes/len(overlayMount)+1))
	wantValues(test, machine.collect(), map[string]float64{})
	if !strings.Contains(machine.logs.String(), errFileTooLarge.Error()) {
		test.Errorf("the file that is too large isn't logged:\n%s", machine.logs)
	}

	// The line about interrupts, after the CPU's, grows with the machine.
	interrupts := "intr " + strings.Repeat("0 ", maximumLineBytes) + "\nctxt 1\n"
	machine.write("proc/stat", "cpu 0 0 0 0 0 0 0 0\n"+interrupts)
	machine.collect()
	machine.write("proc/stat", "cpu 1 0 0 1 0 0 0 0\n"+interrupts)
	if usage := machine.collect()["core.cpu_usage_ratio{}"]; usage != 0.5 {
		test.Errorf("CPU usage is %v, want 0.5", usage)
	}
}

// A collection that is cut short by the agent stopping isn't delivered: its
// sums and lists would look complete.
func TestCancelledCollectionIsNotDelivered(test *testing.T) {
	machine := fixtureMachine(test, "docker-host")
	collectContext, cancelCollecting := context.WithCancel(context.Background())
	defer cancelCollecting()
	askedCount := 0
	machine.reader.measureFileSystem = func(path string, result *unix.Statfs_t) error {
		askedCount++
		cancelCollecting()
		return machine.measureFileSystem(path, result)
	}
	machine.collections.collect(collectContext)
	if machine.delivered != nil || askedCount != 1 {
		test.Errorf("delivered %d samples after asking %d file systems, want none after 1", len(machine.delivered), askedCount)
	}
}

// addTransferDevices adds disks and interfaces to a machine and sets their
// counters (see setTransferCounters). An interface whose name starts with
// "bond" has no hardware, as a bond hasn't.
func addTransferDevices(machine *testMachine, disks map[string][2]int, interfaces map[string][2]int) {
	for disk := range disks {
		machine.write("sys/devices/"+disk+"/device/type", "0\n")
		machine.link("sys/block/"+disk, "../devices/"+disk)
	}
	for name := range interfaces {
		if strings.HasPrefix(name, "bond") {
			machine.write("sys/devices/virtual/net/"+name+"/uevent", "DEVTYPE=bond\n")
			machine.link("sys/class/net/"+name, "../../devices/virtual/net/"+name)
		} else {
			machine.write("sys/devices/"+name+"/device/uevent", "")
			machine.link("sys/class/net/"+name, "../../devices/"+name)
		}
	}
	setTransferCounters(machine, disks, interfaces)
}

// setTransferCounters sets the counters of devices that are there: a disk's
// sectors read and written, an interface's bytes received and transmitted.
func setTransferCounters(machine *testMachine, disks map[string][2]int, interfaces map[string][2]int) {
	for disk, counters := range disks {
		machine.write("sys/block/"+disk+"/stat", fmt.Sprintf("1 1 %d 1 1 1 %d 1 0 1 1\n", counters[0], counters[1]))
	}
	for name, counters := range interfaces {
		machine.write("sys/class/net/"+name+"/statistics/rx_bytes", fmt.Sprintf("%d\n", counters[0]))
		machine.write("sys/class/net/"+name+"/statistics/tx_bytes", fmt.Sprintf("%d\n", counters[1]))
	}
}

// AC-4, AC-5 (settled: the totals): a total is the sum of the rates of the
// devices that have one, in one direction. A device that is new, gone, or
// whose counter went backwards in one direction adds nothing there, and a
// bond isn't counted again beside the interfaces under it. Without any rate
// there is no total.
func TestTotalsAddTheRatesOfTheDevicesThatHaveOne(test *testing.T) {
	machine := emptyMachine(test, test.TempDir())
	addTransferDevices(machine,
		map[string][2]int{"sda": {1000, 1000}, "sdb": {1000, 1000}, "sdc": {1000, 1000}},
		map[string][2]int{"eth0": {1000, 1000}, "eth1": {1000, 1000}, "bond0": {1000, 1000}})
	first := machine.collect()
	for series := range first {
		if strings.Contains(series, "_total_") {
			test.Errorf("the first collection has %s, which nothing measured", series)
		}
	}
	// In bytes per second: sda reads 1024 and writes 2048; sdb's reads went
	// backwards and it writes 1024; sdc is gone; sdd is new. eth0 receives 10
	// and transmits 20; eth1 receives 20 and its transmitted went backwards;
	// the bond receives 20 and transmits 33, and isn't counted.
	machine.remove("sys/block/sdc")
	addTransferDevices(machine, map[string][2]int{"sdd": {1, 1}}, nil)
	setTransferCounters(machine,
		map[string][2]int{"sda": {1030, 1060}, "sdb": {10, 1030}},
		map[string][2]int{"eth0": {1150, 1300}, "eth1": {1300, 20}, "bond0": {1300, 1500}})
	values := machine.collectAfter(15 * time.Second)
	wantValues(test, only(values, "core.disk_read_total_"), map[string]float64{diskReadTotal: 1024})
	wantValues(test, only(values, "core.disk_write_total_"), map[string]float64{diskWriteTotal: 2048 + 1024})
	wantValues(test, only(values, "core.network_receive_total_"), map[string]float64{receiveTotal: 10 + 20})
	wantValues(test, only(values, "core.network_transmit_total_"), map[string]float64{transmitTotal: 20})
}

// AC-4 (settled: the totals): a machine whose only interface is a bond has
// its rates but no network total, and one without any disk has no disk total.
func TestNoCountedDeviceMakesNoTotal(test *testing.T) {
	machine := emptyMachine(test, test.TempDir())
	addTransferDevices(machine, nil, map[string][2]int{"bond0": {0, 0}})
	machine.collect()
	setTransferCounters(machine, nil, map[string][2]int{"bond0": {1500, 3000}})
	wantValues(test, only(machine.collectAfter(15*time.Second), "core."), map[string]float64{
		`core.network_receive_bytes_per_second{interface="bond0"}`:  100,
		`core.network_transmit_bytes_per_second{interface="bond0"}`: 200,
	})
}

// AC-4, AC-9 (settled: the totals): a device whose label is refused, for a
// control character in its name, has no series of its own, but counts.
func TestDeviceWithRefusedLabelStillCounts(test *testing.T) {
	machine := emptyMachine(test, test.TempDir())
	addTransferDevices(machine, nil, map[string][2]int{"eth0": {0, 0}, "eth\x1b1": {0, 0}})
	machine.collect()
	setTransferCounters(machine, nil, map[string][2]int{"eth0": {1500, 3000}, "eth\x1b1": {3000, 6000}})
	wantValues(test, machine.collectAfter(15*time.Second), map[string]float64{
		`core.network_receive_bytes_per_second{interface="eth0"}`:  100,
		`core.network_transmit_bytes_per_second{interface="eth0"}`: 200,
		receiveTotal:  300,
		transmitTotal: 600,
	})
}
