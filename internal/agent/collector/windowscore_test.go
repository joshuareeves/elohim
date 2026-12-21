package collector

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/metrics-collection; AC numbers refer to it. The Windows
// collector runs here against faked calls; only the calls themselves are
// Windows code.

// errRefused is how a faked call fails when it isn't about a missing drive.
var errRefused = errors.New("refused")

// fakeDrive is what the calls answer about a drive letter.
type fakeDrive struct {
	isFixed      bool
	space        volumeSpace
	measureError error
}

// fakeDisk is what the calls answer about a disk's path.
type fakeDisk struct {
	identity    diskIdentity
	transferred transferredBytes
	// identifyError and transferError are how the calls about it fail, if
	// they do.
	identifyError, transferError error
}

// fakeWindows answers the calls for a machine described by its fields.
type fakeWindows struct {
	test       *testing.T
	processors []processorTimes
	running    time.Duration
	physical   memoryStatus
	pageTotals pageFileTotals
	// letters are the drive letters in use, as the call returns them.
	letters uint32
	// drives are the drives by their root folder.
	drives map[string]fakeDrive
	// paths are the disks in the order Windows lists them.
	paths    []string
	disks    map[string]fakeDisk
	adapters []networkAdapter
	// failing are the calls about the whole machine that fail, by the name
	// their failure is logged under.
	failing map[string]error
	// duringMeasuring, if set, is called each time a drive's space is asked.
	duringMeasuring func()
	// measuredCount is how often that was.
	measuredCount int
}

func (windows *fakeWindows) processorTimes() ([]processorTimes, error) {
	if failure := windows.failing[processorsSource]; failure != nil {
		return nil, failure
	}
	return slices.Clone(windows.processors), nil
}

func (windows *fakeWindows) timeSinceBoot() time.Duration { return windows.running }

func (windows *fakeWindows) memory() (memoryStatus, error) {
	return windows.physical, windows.failing[memorySource]
}

func (windows *fakeWindows) pageFiles() (pageFileTotals, error) {
	return windows.pageTotals, windows.failing[pageFilesSource]
}

func (windows *fakeWindows) driveLetters() (uint32, error) {
	return windows.letters, windows.failing[driveLettersSource]
}

func (windows *fakeWindows) isFixedDrive(root string) bool {
	return windows.drives[root].isFixed
}

// driveSpace fails the test for a drive that isn't fixed: on a real machine
// it could be a dead network share.
func (windows *fakeWindows) driveSpace(root string) (volumeSpace, error) {
	windows.measuredCount++
	if windows.duringMeasuring != nil {
		windows.duringMeasuring()
	}
	drive := windows.drives[root]
	if !drive.isFixed {
		windows.test.Errorf("asked how full %s is, which isn't a fixed drive", root)
	}
	return drive.space, drive.measureError
}

func (windows *fakeWindows) diskPaths() ([]string, error) {
	if failure := windows.failing[disksSource]; failure != nil {
		return nil, failure
	}
	return windows.paths, nil
}

func (windows *fakeWindows) identifyDisk(path string) (diskIdentity, error) {
	return windows.disks[path].identity, windows.disks[path].identifyError
}

func (windows *fakeWindows) diskTransfer(path string) (transferredBytes, error) {
	return windows.disks[path].transferred, windows.disks[path].transferError
}

func (windows *fakeWindows) networkAdapters() ([]networkAdapter, error) {
	if failure := windows.failing[adaptersSource]; failure != nil {
		return nil, failure
	}
	return slices.Clone(windows.adapters), nil
}

// aliasBuffer returns text as Windows hands over an alias: in UTF-16, in a
// buffer of fixed size, with leftovers after the NUL that ends it.
func aliasBuffer(text string) []uint16 {
	buffer := make([]uint16, 257)
	length := copy(buffer, utf16.Encode([]rune(text)))
	copy(buffer[length+1:], utf16.Encode([]rune("left over")))
	return buffer
}

// hardwareAdapter returns an adapter that is up and counted.
func hardwareAdapter(identifier uint64, alias string, received, sent uint64) networkAdapter {
	const hardwareWithConnector = 0b101
	return networkAdapter{
		identifier: identifier, alias: aliasBuffer(alias), flags: hardwareWithConnector, operationalStatus: 1, received: received, sent: sent,
	}
}

// move makes a disk read and write that many more bytes.
func (windows *fakeWindows) move(path string, read, written uint64) {
	disk := windows.disks[path]
	disk.transferred.inbound += read
	disk.transferred.outbound += written
	windows.disks[path] = disk
}

const (
	systemDiskPath   = `\\?\scsi#disk&ven_nvme&prod_samsung#5&1#{53f56307-b6bf-11d0-94f2-00a0c91efb8b}`
	externalDiskPath = `\\?\usbstor#disk&ven_wd&prod_elements#6&2#{53f56307-b6bf-11d0-94f2-00a0c91efb8b}`
	imagePath        = `\\?\scsi#disk&ven_msft&prod_virtual_disk#2&3#{53f56307-b6bf-11d0-94f2-00a0c91efb8b}`
	multipathPath    = `\\?\scsi#disk&ven_hpe&prod_array#7&4#{53f56307-b6bf-11d0-94f2-00a0c91efb8b}`
	processorSecond  = 10_000_000 // a second, in the 100 ns units of processorTimes
)

// workstation returns a PC with two processors, a fixed drive C:, a USB disk
// as D:, an optical drive and a network share, a mounted disk image (VHD), a
// path to a multipath disk, and what Windows lists beside its two network
// adapters.
func workstation(test *testing.T) *fakeWindows {
	test.Helper()
	return &fakeWindows{
		test: test,
		processors: []processorTimes{
			{user: 1000, kernel: 5000, idle: 4000, interrupt: 100, deferredCall: 200},
			{user: 2000, kernel: 9000, idle: 8000, interrupt: 300, deferredCall: 400},
		},
		running:    36*time.Hour + 500*time.Millisecond,
		physical:   memoryStatus{totalBytes: 34_000_000_000, availableBytes: 20_000_000_000},
		pageTotals: pageFileTotals{totalBytes: 5_000_000_000, usedBytes: 100_000_000},
		letters:    0b10_0000_0000_0000_0000_0001_1100, // C, D, E and Z
		drives: map[string]fakeDrive{
			`C:\`: {isFixed: true, space: volumeSpace{totalBytes: 1000, availableBytes: 400}},
			`D:\`: {isFixed: true, space: volumeSpace{totalBytes: 8000, availableBytes: 7000}},
			`E:\`: {},
			`Z:\`: {},
		},
		paths: []string{imagePath, externalDiskPath, multipathPath, systemDiskPath},
		disks: map[string]fakeDisk{
			systemDiskPath:   {identity: diskIdentity{number: 0, busType: 17}, transferred: transferredBytes{inbound: 1 << 40, outbound: 5000}},
			externalDiskPath: {identity: diskIdentity{number: 2, busType: 7}, transferred: transferredBytes{inbound: 70, outbound: 80}},
			imagePath:        {identity: diskIdentity{number: 1, busType: 15}, transferred: transferredBytes{inbound: 1, outbound: 1}},
			multipathPath:    {identity: diskIdentity{number: 0xFFFFFFFF, busType: 10}, transferred: transferredBytes{inbound: 1, outbound: 1}},
		},
		adapters: []networkAdapter{
			hardwareAdapter(30, "Ethernet", 1000, 2000),
			hardwareAdapter(20, "Wi-Fi", 10, 20),
			// The filters on the first one, which Windows marks as hardware too.
			{identifier: 31, alias: aliasBuffer("Ethernet-WFP Native MAC Layer LightWeight Filter-0000"), flags: 0b11, operationalStatus: 1, received: 1000, sent: 2000},
			{identifier: 40, alias: aliasBuffer("vEthernet (WSL)"), flags: 0, operationalStatus: 1, received: 1, sent: 1},
			{identifier: 41, alias: aliasBuffer("Team 1"), flags: 0b100, operationalStatus: 1, received: 1, sent: 1},
			{identifier: 42, alias: aliasBuffer("Ethernet 7"), flags: 0b101, operationalStatus: 6, received: 1, sent: 1},
		},
		failing: map[string]error{},
	}
}

// advance changes the workstation's counters as in 15 seconds of work.
func (windows *fakeWindows) advance() {
	for processorIndex, spent := range []processorTimes{
		// 3 s of user time, 2 s of DPCs, 1 s of interrupts, and 1.5 s of other
		// work in the kernel.
		{user: 3 * processorSecond, kernel: 12 * processorSecond, idle: 7.5 * processorSecond, interrupt: 1 * processorSecond, deferredCall: 2 * processorSecond},
		{kernel: 15 * processorSecond, idle: 15 * processorSecond},
	} {
		processor := &windows.processors[processorIndex]
		processor.user += spent.user
		processor.kernel += spent.kernel
		processor.idle += spent.idle
		processor.interrupt += spent.interrupt
		processor.deferredCall += spent.deferredCall
	}
	windows.running += 15 * time.Second
	windows.move(systemDiskPath, 15_000, 30_000)
	windows.move(externalDiskPath, 0, 150)
	windows.move(imagePath, 15_000, 15_000)
	for adapterIndex := range windows.adapters {
		windows.adapters[adapterIndex].received += 1500
		windows.adapters[adapterIndex].sent += 3000
	}
}

// workstationSeries is what the workstation's second collection must hold, 15
// seconds after the first.
func workstationSeries() map[string]float64 {
	return map[string]float64{
		`core.cpu_usage_ratio{}`:                  0.25,
		`core.cpu_time_ratio{state="user"}`:       0.1,
		`core.cpu_time_ratio{state="privileged"}`: 0.05,
		`core.cpu_time_ratio{state="interrupt"}`:  1.0 / 30,
		`core.cpu_time_ratio{state="dpc"}`:        2.0 / 30,
		`core.cpu_time_ratio{state="idle"}`:       0.75,
		`core.cpu_core_usage_ratio{core="0"}`:     0.5,
		`core.cpu_core_usage_ratio{core="1"}`:     0,
		`core.memory_used_bytes{}`:                14_000_000_000,
		`core.memory_free_bytes{}`:                20_000_000_000,
		`core.memory_total_bytes{}`:               34_000_000_000,
		`core.swap_used_bytes{}`:                  100_000_000,
		`core.swap_total_bytes{}`:                 5_000_000_000,
		`core.disk_used_bytes{mount="C:"}`:        600,
		`core.disk_total_bytes{mount="C:"}`:       1000,
		`core.disk_used_bytes{mount="D:"}`:        1000,
		`core.disk_total_bytes{mount="D:"}`:       8000,
		readRateOf("PhysicalDrive0"):              1000,
		writeRateOf("PhysicalDrive0"):             2000,
		readRateOf("PhysicalDrive2"):              0,
		writeRateOf("PhysicalDrive2"):             10,
		receiveRateOf("Ethernet"):                 100,
		transmitRateOf("Ethernet"):                200,
		receiveRateOf("Wi-Fi"):                    100,
		transmitRateOf("Wi-Fi"):                   200,
		diskReadTotal:                             1000,
		diskWriteTotal:                            2010,
		receiveTotal:                              200,
		transmitTotal:                             400,
		`core.uptime_seconds{}`:                   36*3600 + 15.5,
	}
}

func readRateOf(disk string) string {
	return fmt.Sprintf("core.disk_read_bytes_per_second{device=%+q}", disk)
}

func writeRateOf(disk string) string {
	return fmt.Sprintf("core.disk_write_bytes_per_second{device=%+q}", disk)
}

func receiveRateOf(alias string) string {
	return fmt.Sprintf("core.network_receive_bytes_per_second{interface=%+q}", alias)
}

func transmitRateOf(alias string) string {
	return fmt.Sprintf("core.network_transmit_bytes_per_second{interface=%+q}", alias)
}

// windowsMachine collects from faked calls through the whole collector: the
// reader, the order and the limits.
type windowsMachine struct {
	*fakeWindows
	collections *schedule
	now         time.Time
	logs        *bytes.Buffer
	delivered   []*agentprotocol.MetricSample
}

func newWindowsMachine(calls *fakeWindows) *windowsMachine {
	machine := &windowsMachine{fakeWindows: calls, now: time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC), logs: &bytes.Buffer{}}
	logger := slog.New(slog.NewJSONHandler(machine.logs, nil))
	machine.collections = &schedule{
		readCore: newWindowsReader(calls, logger).read,
		modules:  noModules{},
		limits:   newSampleLimits(logger),
		now:      func() time.Time { return machine.now },
		deliver:  func(samples []*agentprotocol.MetricSample) { machine.delivered = samples },
	}
	return machine
}

// collect makes a collection and returns its values by series.
func (machine *windowsMachine) collect() map[string]float64 {
	machine.test.Helper()
	machine.delivered = nil
	machine.collections.collect(context.Background())
	values := make(map[string]float64, len(machine.delivered))
	for _, sample := range machine.delivered {
		series := seriesText(sample)
		if _, isRepeated := values[series]; isRepeated {
			machine.test.Errorf("%s has two samples in one collection", series)
		}
		values[series] = sample.GetValue()
	}
	return values
}

// collectAfter makes a collection that much later than the last.
func (machine *windowsMachine) collectAfter(elapsed time.Duration) map[string]float64 {
	machine.test.Helper()
	machine.now = machine.now.Add(elapsed)
	return machine.collect()
}

// wantLogLines fails the test unless that many lines were logged so far.
func (machine *windowsMachine) wantLogLines(want int) {
	machine.test.Helper()
	if lines := strings.Count(machine.logs.String(), "\n"); lines != want {
		machine.test.Errorf("logged %d lines, want %d:\n%s", lines, want, machine.logs)
	}
}

// AC-8: a Windows machine produces exactly these series: CPU, memory, page
// file, fixed drives, physical disks and network adapters, and uptime. Left
// out are temperatures, load averages and cached memory, other kinds of
// drives, mounted disk images, paths to a multipath disk, and filters, virtual
// and removed adapters. The first collection has no rates or ratios.
func TestWindowsMachineProducesExactlyItsSeries(test *testing.T) {
	machine := newWindowsMachine(workstation(test))
	first := workstationSeries()
	first["core.uptime_seconds{}"] -= 15
	wantValues(test, machine.collect(), without(first, intervalSeries...))
	machine.advance()
	wantValues(test, machine.collectAfter(15*time.Second), workstationSeries())
	machine.wantLogLines(0)
}

// AC-8 (settled: rates): they divide by the time measured between two
// collections, not by the interval they are meant to have.
func TestWindowsRatesUseTheMeasuredTime(test *testing.T) {
	machine := newWindowsMachine(workstation(test))
	machine.collect()
	machine.advance()
	values := machine.collectAfter(30 * time.Second)
	for series, want := range map[string]float64{
		readRateOf("PhysicalDrive0"): 500, writeRateOf("PhysicalDrive0"): 1000, receiveRateOf("Ethernet"): 50, transmitRateOf("Ethernet"): 100,
		`core.cpu_usage_ratio{}`: 0.25,
	} {
		if got, found := values[series]; !found || got != want {
			test.Errorf("%s is %v (found: %v), want %v", series, got, found, want)
		}
	}
}

// AC-8 (settled: CPU): the states of a processor don't overlap. Counters that
// were read at different moments don't make one negative.
func TestWindowsProcessorStates(test *testing.T) {
	cases := map[string]struct {
		times processorTimes
		want  windowsCPUTimes
	}{
		"kernel time includes the rest": {processorTimes{user: 5, kernel: 100, idle: 60, interrupt: 3, deferredCall: 7}, windowsCPUTimes{5, 30, 3, 7, 60}},
		"more idle than kernel time":    {processorTimes{user: 5, kernel: 59, idle: 60}, windowsCPUTimes{5, 0, 0, 0, 60}},
	}
	for name, stateCase := range cases {
		if got := stateCase.times.byState(); got != stateCase.want {
			test.Errorf("%s: states are %v, want %v", name, got, stateCase.want)
		}
	}
}

// AC-8 (settled: CPU): cores are numbered on across processor groups, as the
// call lists them. One that is added may move the numbers of others, so that
// interval has no ratios.
func TestWindowsProcessorIsAdded(test *testing.T) {
	calls := workstation(test)
	calls.processors = make([]processorTimes, 70)
	machine := newWindowsMachine(calls)
	work := func() {
		for processorIndex := range calls.processors {
			calls.processors[processorIndex].user += uint64(processorIndex)
			calls.processors[processorIndex].kernel += 100 - uint64(processorIndex)
			calls.processors[processorIndex].idle += 100 - uint64(processorIndex)
		}
	}
	coreUsages := func() map[string]float64 {
		values := machine.collectAfter(15 * time.Second)
		usages := map[string]float64{}
		for series, value := range values {
			if strings.HasPrefix(series, "core.cpu_core_") {
				usages[series] = value
			}
		}
		return usages
	}
	machine.collect()
	work()
	usages := coreUsages()
	if len(usages) != 70 || usages[`core.cpu_core_usage_ratio{core="69"}`] != 0.69 {
		test.Errorf("cores are %v, want 70 with core 69 at 0.69", usages)
	}
	calls.processors = slices.Insert(calls.processors, 64, processorTimes{})
	work()
	if usages := coreUsages(); len(usages) != 0 {
		test.Errorf("cores are %v, want none after one was added", usages)
	}
	work()
	if usages := coreUsages(); len(usages) != 71 {
		test.Errorf("cores are %v, want 71", usages)
	}
}

// AC-8 (settled: memory): a machine without a page file sends 0 for swap.
func TestWindowsWithoutPageFile(test *testing.T) {
	calls := workstation(test)
	calls.pageTotals = pageFileTotals{}
	machine := newWindowsMachine(calls)
	values := machine.collect()
	for _, series := range []string{"core.swap_used_bytes{}", "core.swap_total_bytes{}"} {
		if value, found := values[series]; !found || value != 0 {
			test.Errorf("%s is %v (found: %v), want 0", series, value, found)
		}
	}
	machine.wantLogLines(0)
}

// AC-8 (settled: a source that can't be read): it costs only its own series,
// and is logged when it starts failing, not again until it has recovered.
func TestWindowsCallThatFailsCostsOnlyItsOwnSeries(test *testing.T) {
	failingCall := func(source string) func(*fakeWindows, error) {
		return func(calls *fakeWindows, failure error) { calls.failing[source] = failure }
	}
	cases := map[string]struct {
		// setFailure makes the source fail, or work again with nil.
		setFailure func(*fakeWindows, error)
		// lost are the prefixes of the series that go missing.
		lost []string
	}{
		"the processors": {failingCall(processorsSource), []string{"core.cpu_"}},
		"memory":         {failingCall(memorySource), []string{"core.memory_"}},
		"the page files": {failingCall(pageFilesSource), []string{"core.swap_"}},
		"the letters":    {failingCall(driveLettersSource), []string{"core.disk_used_", "core.disk_total_"}},
		"the disks":      {failingCall(disksSource), []string{"core.disk_read_", "core.disk_write_"}},
		"the adapters":   {failingCall(adaptersSource), []string{"core.network_"}},
		"a locked BitLocker volume": {func(calls *fakeWindows, failure error) {
			drive := calls.drives[`D:\`]
			drive.measureError = failure
			calls.drives[`D:\`] = drive
		}, []string{`core.disk_used_bytes{mount="D:"}`, `core.disk_total_bytes{mount="D:"}`}},
		"a disk that can't be opened": {func(calls *fakeWindows, failure error) {
			disk := calls.disks[externalDiskPath]
			disk.identifyError = failure
			calls.disks[externalDiskPath] = disk
		}, []string{readRateOf("PhysicalDrive2"), writeRateOf("PhysicalDrive2")}},
		"a disk without counters": {func(calls *fakeWindows, failure error) {
			disk := calls.disks[externalDiskPath]
			disk.transferError = failure
			calls.disks[externalDiskPath] = disk
		}, []string{readRateOf("PhysicalDrive2"), writeRateOf("PhysicalDrive2")}},
	}
	for name, sourceCase := range cases {
		test.Run(name, func(test *testing.T) {
			machine := newWindowsMachine(workstation(test))
			machine.collect()
			machine.advance()
			sourceCase.setFailure(machine.fakeWindows, errRefused)
			want := without(workstationSeries(), sourceCase.lost...)
			if strings.HasPrefix(name, "a disk") {
				// The other disk still counts: without PhysicalDrive2's 10.
				want[diskWriteTotal] = 2000
			}
			wantValues(test, machine.collectAfter(15*time.Second), want)
			machine.collectAfter(15 * time.Second)
			machine.wantLogLines(1)

			sourceCase.setFailure(machine.fakeWindows, nil)
			machine.collectAfter(15 * time.Second)
			sourceCase.setFailure(machine.fakeWindows, errRefused)
			machine.collectAfter(15 * time.Second)
			machine.wantLogLines(2)
		})
	}
}

// AC-8 (settled: devices that come and go): a drive that is removed between
// being listed and being asked isn't a failure. One that comes back has no
// rate for its first interval.
func TestWindowsDriveIsRemovedWhileCollecting(test *testing.T) {
	gone := &fs.PathError{Op: "open", Path: "D:", Err: fs.ErrNotExist}
	driveSeries := []string{`core.disk_used_bytes{mount="D:"}`, `core.disk_total_bytes{mount="D:"}`}
	rateSeries := []string{readRateOf("PhysicalDrive2"), writeRateOf("PhysicalDrive2")}
	for name, removedDisk := range map[string]fakeDisk{
		"before it is opened":    {identifyError: gone},
		"after it is identified": {identity: diskIdentity{number: 2}, transferError: gone},
	} {
		test.Run(name, func(test *testing.T) {
			machine := newWindowsMachine(workstation(test))
			machine.collect()
			presentDrive, presentDisk := machine.drives[`D:\`], machine.disks[externalDiskPath]
			machine.drives[`D:\`] = fakeDrive{isFixed: true, measureError: gone}
			machine.disks[externalDiskPath] = removedDisk
			values := machine.collectAfter(15 * time.Second)
			for _, series := range slices.Concat(driveSeries, rateSeries) {
				if _, found := values[series]; found {
					test.Errorf("%s is still there", series)
				}
			}
			machine.wantLogLines(0)

			machine.drives[`D:\`], machine.disks[externalDiskPath] = presentDrive, presentDisk
			values = machine.collectAfter(15 * time.Second)
			if _, found := values[driveSeries[0]]; !found {
				test.Errorf("%s isn't there again", driveSeries[0])
			}
			if _, found := values[rateSeries[0]]; found {
				test.Errorf("%s has a rate without a collection just before", rateSeries[0])
			}
		})
	}
}

// AC-8 (settled: counters that go backwards): one drops its own rate for that
// interval and nothing else.
func TestWindowsCounterThatWentBackwards(test *testing.T) {
	machine := newWindowsMachine(workstation(test))
	machine.collect()
	machine.advance()
	disk := machine.disks[systemDiskPath]
	disk.transferred.inbound = 5
	machine.disks[systemDiskPath] = disk
	machine.adapters[0].sent = 5
	// The total of a direction has the rates that are left: the other disk's
	// 0 read, the other adapter's 200 transmitted.
	want := without(workstationSeries(), readRateOf("PhysicalDrive0"), transmitRateOf("Ethernet"))
	want[diskReadTotal], want[transmitTotal] = 0, 200
	want[diskWriteTotal], want[receiveTotal] = 2010, 200
	wantValues(test, machine.collectAfter(15*time.Second), want)
}

// AC-8 (settled: devices that come and go): a disk that takes over the number
// of a removed one doesn't go on from the other's counters.
func TestWindowsDiskNumberPassesToAnotherDisk(test *testing.T) {
	const newDiskPath = `\\?\usbstor#disk&ven_new#8&5#{53f56307-b6bf-11d0-94f2-00a0c91efb8b}`
	machine := newWindowsMachine(workstation(test))
	machine.collect()
	machine.advance()
	machine.paths = []string{systemDiskPath, newDiskPath}
	machine.disks[newDiskPath] = fakeDisk{identity: diskIdentity{number: 2, busType: 7}, transferred: transferredBytes{inbound: 1 << 40, outbound: 1 << 40}}
	lost := []string{readRateOf("PhysicalDrive2"), writeRateOf("PhysicalDrive2")}
	// The new disk adds nothing to the totals in its first interval.
	want := without(workstationSeries(), lost...)
	want[diskReadTotal], want[diskWriteTotal] = 1000, 2000
	wantValues(test, machine.collectAfter(15*time.Second), want)
	machine.move(newDiskPath, 150, 300)
	values := machine.collectAfter(15 * time.Second)
	if values[lost[0]] != 10 || values[lost[1]] != 20 {
		test.Errorf("the new disk's rates are %v and %v, want 10 and 20", values[lost[0]], values[lost[1]])
	}
}

// adapterRates collects 15 seconds after the last time, in which each adapter
// received 1500 bytes and sent 3000, and returns the rates of them all.
func (machine *windowsMachine) adapterRates() map[string]float64 {
	machine.test.Helper()
	for adapterIndex := range machine.adapters {
		machine.adapters[adapterIndex].received += 1500
		machine.adapters[adapterIndex].sent += 3000
	}
	rates := map[string]float64{}
	for series, value := range machine.collectAfter(15 * time.Second) {
		if strings.HasPrefix(series, "core.network_") {
			rates[series] = value
		}
	}
	return rates
}

// AC-8 (settled: network): an adapter that was renamed starts a new series,
// also when it takes over the name of another one.
func TestWindowsAdapterIsRenamed(test *testing.T) {
	calls := workstation(test)
	calls.adapters = []networkAdapter{hardwareAdapter(1, "Ethernet", 0, 0), hardwareAdapter(2, "Ethernet 2", 1<<40, 1<<40)}
	machine := newWindowsMachine(calls)
	machine.collect()
	calls.adapters[0].alias, calls.adapters[1].alias = aliasBuffer("Heimnetz Süd"), aliasBuffer("Ethernet")
	wantValues(test, machine.adapterRates(), map[string]float64{})
	wantValues(test, machine.adapterRates(), map[string]float64{
		receiveRateOf("Heimnetz Süd"): 100, transmitRateOf("Heimnetz Süd"): 200, receiveRateOf("Ethernet"): 100, transmitRateOf("Ethernet"): 200,
		receiveTotal: 200, transmitTotal: 400,
	})
}

// AC-8 (settled: network): two adapters with one alias are one series with the
// traffic of both, whatever order Windows lists them in, and the total has it
// once.
func TestWindowsAdaptersShareAnAlias(test *testing.T) {
	calls := workstation(test)
	calls.adapters = []networkAdapter{hardwareAdapter(1, "Ethernet", 10, 20), hardwareAdapter(2, "Ethernet", 1<<40, 1<<40)}
	both := map[string]float64{receiveRateOf("Ethernet"): 200, transmitRateOf("Ethernet"): 400, receiveTotal: 200, transmitTotal: 400}
	machine := newWindowsMachine(calls)
	machine.collect()
	wantValues(test, machine.adapterRates(), both)
	slices.Reverse(calls.adapters)
	wantValues(test, machine.adapterRates(), both)
	// With one of them gone, the sum isn't of the same adapters any more.
	calls.adapters = calls.adapters[:1]
	wantValues(test, machine.adapterRates(), map[string]float64{})
	wantValues(test, machine.adapterRates(), map[string]float64{
		receiveRateOf("Ethernet"): 100, transmitRateOf("Ethernet"): 200, receiveTotal: 100, transmitTotal: 200,
	})
	// Nor is it with one that joins, whose bytes so far aren't traffic.
	calls.adapters = append(calls.adapters, hardwareAdapter(3, "Ethernet", 1<<40, 1<<40))
	wantValues(test, machine.adapterRates(), map[string]float64{})
	wantValues(test, machine.adapterRates(), both)
}

// AC-8, AC-9 (security: untrusted text): an alias that isn't valid UTF-16 or
// holds a control character costs only that adapter's series, and is logged
// once per series.
func TestWindowsMalformedAliasIsDropped(test *testing.T) {
	unpairedSurrogate := aliasBuffer("Ethernet")
	unpairedSurrogate[3] = 0xD800
	withoutTerminator := slices.Repeat([]uint16{'a'}, agentprotocol.MaximumLabelValueBytes+1)
	for name, alias := range map[string][]uint16{
		"an unpaired surrogate": unpairedSurrogate, "a control character": aliasBuffer("Ether\x1bnet"), "nothing": aliasBuffer(""), "no NUL": withoutTerminator,
	} {
		test.Run(name, func(test *testing.T) {
			calls := workstation(test)
			malformed := hardwareAdapter(1, "", 0, 0)
			malformed.alias = alias
			calls.adapters = []networkAdapter{malformed, hardwareAdapter(2, "Wi-Fi", 0, 0)}
			machine := newWindowsMachine(calls)
			machine.collect()
			for range 2 {
				// The adapter without a series still counts in the totals.
				wantValues(test, machine.adapterRates(), map[string]float64{
					receiveRateOf("Wi-Fi"): 100, transmitRateOf("Wi-Fi"): 200, receiveTotal: 200, transmitTotal: 400,
				})
			}
			machine.wantLogLines(2)
		})
	}
}

// AC-8: a collection that is cut short by the agent stopping isn't delivered,
// and asks no further drives.
func TestWindowsCancelledCollectionIsNotDelivered(test *testing.T) {
	machine := newWindowsMachine(workstation(test))
	collectContext, cancelCollecting := context.WithCancel(context.Background())
	defer cancelCollecting()
	machine.duringMeasuring = cancelCollecting
	machine.collections.collect(collectContext)
	if machine.delivered != nil || machine.measuredCount != 1 {
		test.Errorf("delivered %d samples after asking %d drives, want none after 1", len(machine.delivered), machine.measuredCount)
	}
}
