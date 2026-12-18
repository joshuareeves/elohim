package collector

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

// The names under which failures of the calls about the whole machine are
// logged. Those about one drive are logged under its letter, number or path.
const (
	processorsSource   = "processor times"
	memorySource       = "memory"
	pageFilesSource    = "page files"
	driveLettersSource = "drive letters"
	disksSource        = "physical drives"
	adaptersSource     = "network adapters"
)

const (
	// fileBackedBusType is BusTypeFileBackedVirtual of STORAGE_BUS_TYPE
	// (https://learn.microsoft.com/en-us/windows/win32/api/winioctl/ne-winioctl-storage_bus_type):
	// a disk image, such as a VHDX file.
	fileBackedBusType = 15
	// multipathMemberNumber is the device number of a disk that is only one
	// of the paths to a multipath disk, which has a number of its own
	// (https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntddstor/ns-ntddstor-_storage_device_number).
	multipathMemberNumber = 0xFFFFFFFF
)

// The bits of InterfaceAndOperStatusFlags and the value of OperStatus that
// matter here
// (https://learn.microsoft.com/en-us/windows/win32/api/netioapi/ns-netioapi-mib_if_row2).
const (
	hardwareInterfaceFlag = 1 << 0
	filterInterfaceFlag   = 1 << 1
	notPresentStatus      = 6
)

// windowsCPUStates are the states a processor's time is divided into.
// "dpc" is Windows' own name for deferred procedure calls: work that an
// interrupt left for later.
var windowsCPUStates = [...]string{"user", "privileged", "interrupt", "dpc", "idle"}

// windowsCPUTimes is the time spent in each of windowsCPUStates since boot.
type windowsCPUTimes [len(windowsCPUStates)]uint64

// processorTimes is what Windows counts for one processor since boot, all in
// the same unit.
type processorTimes struct {
	// kernel includes idle, interrupt and deferredCall
	// (https://learn.microsoft.com/en-us/windows/win32/api/processthreadsapi/nf-processthreadsapi-getsystemtimes).
	user, kernel, idle, interrupt, deferredCall uint64
}

// byState returns the times divided into states that don't overlap.
func (times processorTimes) byState() windowsCPUTimes {
	var privileged uint64
	// The parts aren't counted at the same moment as the whole.
	if counted := times.idle + times.interrupt + times.deferredCall; times.kernel > counted {
		privileged = times.kernel - counted
	}
	return windowsCPUTimes{times.user, privileged, times.interrupt, times.deferredCall, times.idle}
}

// memoryStatus is the machine's physical memory. What is available includes
// what Windows uses as a cache and can give up at once
// (https://learn.microsoft.com/en-us/windows/win32/api/sysinfoapi/ns-sysinfoapi-memorystatusex).
type memoryStatus struct {
	totalBytes, availableBytes uint64
}

// pageFileTotals is the sum of all page files, 0 without any.
type pageFileTotals struct {
	totalBytes, usedBytes uint64
}

// volumeSpace is the size of a volume and what is free on it for the agent's
// user.
type volumeSpace struct {
	totalBytes, availableBytes uint64
}

// diskIdentity says which disk a path leads to.
type diskIdentity struct {
	// number is the N in PhysicalDriveN.
	number  uint32
	busType uint32
}

// networkAdapter is what is read of a row of Windows' table of interfaces.
type networkAdapter struct {
	// identifier is the interface's LUID, which no other one has.
	identifier        uint64
	alias             []uint16
	flags             uint8
	operationalStatus uint32
	received, sent    uint64
}

// windowsCalls asks Windows for what the core series are made from. An
// answer is passed on as it came; windowsReader judges it. An error that
// matches fs.ErrNotExist means that what was asked about is gone.
type windowsCalls interface {
	// processorTimes returns every processor of every processor group, in the
	// order of their numbers.
	processorTimes() ([]processorTimes, error)
	timeSinceBoot() time.Duration
	memory() (memoryStatus, error)
	pageFiles() (pageFileTotals, error)
	// driveLetters returns the letters in use: bit 0 is A.
	driveLetters() (uint32, error)
	// isFixedDrive and driveSpace take a drive's root folder, such as C:\.
	isFixedDrive(root string) bool
	driveSpace(root string) (volumeSpace, error)
	// diskPaths returns where each disk can be opened, for identifyDisk and
	// diskTransfer.
	diskPaths() ([]string, error)
	identifyDisk(path string) (diskIdentity, error)
	// diskTransfer makes Windows count the disk's traffic if it doesn't yet.
	diskTransfer(path string) (transferredBytes, error)
	networkAdapters() ([]networkAdapter, error)
}

// windowsReader reads the core series of a Windows machine, and keeps the
// counters of the last collection, which the next one's rates need. It is
// built for every platform, so its tests run wherever the tests do; only the
// calls it is given are Windows code. It isn't safe for concurrent use.
type windowsReader struct {
	calls    windowsCalls
	failures *sourceFailures

	// What the collection before this one read; all empty before the first.
	previousCollection time.Time
	previousProcessors []processorTimes
	previousDisks      map[string]transferredBytes
	previousAdapters   map[string]transferredBytes
}

func newWindowsReader(calls windowsCalls, logger *slog.Logger) *windowsReader {
	return &windowsReader{
		calls:            calls,
		failures:         newSourceFailures(logger),
		previousDisks:    map[string]transferredBytes{},
		previousAdapters: map[string]transferredBytes{},
	}
}

// read returns the core samples as of collectedAt, without timestamps. A
// source that can't be read costs only its own series. It returns early,
// with a part of them, when ctx is cancelled.
func (reader *windowsReader) read(ctx context.Context, collectedAt time.Time) []*agentprotocol.MetricSample {
	elapsedSeconds := collectedAt.Sub(reader.previousCollection).Seconds()
	reader.previousCollection = collectedAt

	// The counters come first, right after collectedAt was taken: rates
	// divide by the time between two of those. What can be slow, asking
	// drives for their free space, comes last.
	samples := reader.processorSamples()
	samples = append(samples, reader.diskTransferSamples(elapsedSeconds)...)
	samples = append(samples, reader.adapterTransferSamples(elapsedSeconds)...)
	samples = append(samples, coreSample(metrics.UptimeSeconds, reader.calls.timeSinceBoot().Seconds()))
	samples = append(samples, reader.memorySamples()...)
	samples = append(samples, reader.pageFileSamples()...)
	samples = append(samples, reader.driveSpaceSamples(ctx)...)
	reader.failures.endCollection()
	return samples
}

// processorSamples returns the share of time since the last collection that
// the CPU was in each state, and that it and each processor were busy.
func (reader *windowsReader) processorSamples() []*agentprotocol.MetricSample {
	current, readError := reader.calls.processorTimes()
	if readError != nil {
		reader.failures.report(processorsSource, readError)
	}
	previous := reader.previousProcessors
	reader.previousProcessors = current
	if len(previous) != len(current) {
		// The first collection, or a processor was added, which can move the
		// numbers of those in the groups after its own.
		return nil
	}

	samples := make([]*agentprotocol.MetricSample, 0, len(current)+1+len(windowsCPUStates))
	ratios := make([]float64, len(windowsCPUStates))
	var machineBefore, machineAfter windowsCPUTimes
	for processorIndex := range current {
		before, after := previous[processorIndex].byState(), current[processorIndex].byState()
		for stateIndex := range windowsCPUStates {
			machineBefore[stateIndex] += before[stateIndex]
			machineAfter[stateIndex] += after[stateIndex]
		}
		if usage, hasRatios := fillTimeRatios(ratios, windowsCPUStates[:], before[:], after[:]); hasRatios {
			samples = append(samples, labeledCoreSample(metrics.CPUCoreUsageRatio, "core", fmt.Sprintf("%d", processorIndex), usage))
		}
	}
	usage, hasRatios := fillTimeRatios(ratios, windowsCPUStates[:], machineBefore[:], machineAfter[:])
	if !hasRatios {
		return samples
	}
	samples = append(samples, coreSample(metrics.CPUUsageRatio, usage))
	for stateIndex, state := range windowsCPUStates {
		samples = append(samples, labeledCoreSample(metrics.CPUTimeRatio, "state", state, ratios[stateIndex]))
	}
	return samples
}

// memorySamples returns how memory is used. Its cache is already in what is
// available, so there is no series for it: a 0 would be wrong.
func (reader *windowsReader) memorySamples() []*agentprotocol.MetricSample {
	status, readError := reader.calls.memory()
	if readError != nil {
		reader.failures.report(memorySource, readError)
		return nil
	}
	total, available := float64(status.totalBytes), float64(status.availableBytes)
	return []*agentprotocol.MetricSample{
		coreSample(metrics.MemoryUsedBytes, total-available),
		coreSample(metrics.MemoryFreeBytes, available),
		coreSample(metrics.MemoryTotalBytes, total),
	}
}

func (reader *windowsReader) pageFileSamples() []*agentprotocol.MetricSample {
	totals, readError := reader.calls.pageFiles()
	if readError != nil {
		reader.failures.report(pageFilesSource, readError)
		return nil
	}
	return []*agentprotocol.MetricSample{
		coreSample(metrics.SwapUsedBytes, float64(totals.usedBytes)),
		coreSample(metrics.SwapTotalBytes, float64(totals.totalBytes)),
	}
}

// driveSpaceSamples returns how full each fixed volume with a drive letter
// is. Removable and optical drives and network shares aren't asked.
func (reader *windowsReader) driveSpaceSamples(ctx context.Context) []*agentprotocol.MetricSample {
	letters, listError := reader.calls.driveLetters()
	if listError != nil {
		reader.failures.report(driveLettersSource, listError)
		return nil
	}
	var samples []*agentprotocol.MetricSample
	for letterIndex := range 26 {
		if letters&(1<<letterIndex) == 0 {
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		drive := fmt.Sprintf("%c:", 'A'+letterIndex)
		// Without the backslash it would be the drive's current folder.
		root := fmt.Sprintf(`%s\`, drive)
		if !reader.calls.isFixedDrive(root) {
			continue
		}
		space, measureError := reader.calls.driveSpace(root)
		if measureError != nil {
			reader.reportUnlessGone(drive, measureError)
			continue
		}
		total, available := float64(space.totalBytes), float64(space.availableBytes)
		samples = append(samples,
			labeledCoreSample(metrics.DiskUsedBytes, "mount", drive, total-available),
			labeledCoreSample(metrics.DiskTotalBytes, "mount", drive, total))
	}
	return samples
}

func (reader *windowsReader) diskTransferSamples(elapsedSeconds float64) []*agentprotocol.MetricSample {
	paths, listError := reader.calls.diskPaths()
	if listError != nil {
		reader.failures.report(disksSource, listError)
	}
	previous := reader.previousDisks
	reader.previousDisks = make(map[string]transferredBytes, len(paths))
	for _, path := range paths {
		identity, identifyError := reader.calls.identifyDisk(path)
		if identifyError != nil {
			reader.reportUnlessGone(path, identifyError)
			continue
		}
		// The drive an image is stored on already counts its traffic, as a
		// multipath disk does for its paths.
		if identity.busType == fileBackedBusType || identity.number == multipathMemberNumber {
			continue
		}
		disk := fmt.Sprintf("PhysicalDrive%d", identity.number)
		transferred, readError := reader.calls.diskTransfer(path)
		if readError != nil {
			reader.reportUnlessGone(disk, readError)
			continue
		}
		// Another disk can get the number of one that was removed.
		transferred.device = path
		reader.previousDisks[disk] = transferred
	}
	return diskTransferSeries.rates(previous, reader.previousDisks, elapsedSeconds)
}

func (reader *windowsReader) adapterTransferSamples(elapsedSeconds float64) []*agentprotocol.MetricSample {
	adapters, listError := reader.calls.networkAdapters()
	if listError != nil {
		reader.failures.report(adaptersSource, listError)
	}
	// Adapters with one alias are compared below as a group, which is the same
	// only in the same order. Windows doesn't promise one.
	slices.SortFunc(adapters, func(first, second networkAdapter) int {
		return cmp.Compare(first.identifier, second.identifier)
	})
	previous := reader.previousAdapters
	reader.previousAdapters = make(map[string]transferredBytes, len(adapters))
	identifiersByAlias := make(map[string][]string, len(adapters))
	for _, adapter := range adapters {
		if !adapter.isPhysical() {
			continue
		}
		alias := textUntilTerminator(adapter.alias)
		// Adapters that share an alias share a series, with the traffic of
		// them all. An alias can pass from one to another by renaming them.
		sum := reader.previousAdapters[alias]
		sum.inbound += adapter.received
		sum.outbound += adapter.sent
		reader.previousAdapters[alias] = sum
		identifiersByAlias[alias] = append(identifiersByAlias[alias], fmt.Sprintf("%d", adapter.identifier))
	}
	for alias, identifiers := range identifiersByAlias {
		sum := reader.previousAdapters[alias]
		sum.device = strings.Join(identifiers, " ")
		reader.previousAdapters[alias] = sum
	}
	return interfaceTransferSeries.rates(previous, reader.previousAdapters, elapsedSeconds)
}

// isPhysical reports whether the adapter is a piece of hardware in the
// machine. Windows also lists the filters on top of each adapter, with the
// same traffic, virtual ones, and those that were removed or disabled.
func (adapter networkAdapter) isPhysical() bool {
	return adapter.flags&(hardwareInterfaceFlag|filterInterfaceFlag) == hardwareInterfaceFlag &&
		adapter.operationalStatus != notPresentStatus
}

// reportUnlessGone reports a failure to read one drive, unless it was just
// removed, which isn't one.
func (reader *windowsReader) reportUnlessGone(source string, failure error) {
	if !errors.Is(failure, fs.ErrNotExist) {
		reader.failures.report(source, failure)
	}
}

// textUntilTerminator returns the text before the first NUL of a UTF-16
// buffer. What isn't valid becomes U+FFFD, which the limits stage refuses.
func textUntilTerminator(buffer []uint16) string {
	for index, unit := range buffer {
		if unit == 0 {
			return string(utf16.Decode(buffer[:index]))
		}
	}
	return string(utf16.Decode(buffer))
}
