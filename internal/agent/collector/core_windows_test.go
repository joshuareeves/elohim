package collector

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

// Tests for spec m2/ci, AC 9: what the collector reads with the real calls, on
// the machine that the tests run on. What it makes of the answers is tested with
// faked calls, in windowscore_test.go.

// windowsFigures is what Windows' own commands say about the machine.
type windowsFigures struct {
	MemoryTotalBytes    uint64
	MemoryFreeKilobytes uint64
	DriveTotalBytes     uint64
	DriveFreeBytes      uint64
	UptimeSeconds       uint64
}

// windowsFiguresScript prints a windowsFigures as JSON. The time since the start
// is Windows' counter: the time of the last start moves when the clock is
// corrected.
const windowsFiguresScript = `
$ErrorActionPreference = 'Stop'
$drive = Get-CimInstance Win32_LogicalDisk -Filter ('DeviceID = ''{0}''' -f $env:SystemDrive)
[ordered]@{
  MemoryTotalBytes = (Get-CimInstance Win32_ComputerSystem).TotalPhysicalMemory
  MemoryFreeKilobytes = (Get-CimInstance Win32_OperatingSystem).FreePhysicalMemory
  DriveTotalBytes = $drive.Size
  DriveFreeBytes = $drive.FreeSpace
  UptimeSeconds = (Get-CimInstance Win32_PerfFormattedData_PerfOS_System).SystemUpTime
} | ConvertTo-Json -Compress
`

func readWindowsFigures(test *testing.T) windowsFigures {
	test.Helper()
	timeoutContext, cancel := context.WithTimeout(test.Context(), 2*time.Minute)
	defer cancel()
	command := exec.CommandContext(timeoutContext, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", windowsFiguresScript)
	// Apart from the figures: PowerShell also writes its progress there.
	standardError := &bytes.Buffer{}
	command.Stderr = standardError
	output, commandError := command.Output()
	if commandError != nil {
		test.Fatalf("asking Windows for its figures: %v\n%s", commandError, standardError)
	}
	test.Logf("Windows' own figures: %s", bytes.TrimSpace(output))
	var figures windowsFigures
	if decodeError := json.Unmarshal(output, &figures); decodeError != nil {
		test.Fatalf("decoding Windows' figures: %v", decodeError)
	}
	return figures
}

// newRealReader returns the agent's own reader for this machine. The test fails
// if it logs anything, such as a source that it couldn't read.
func newRealReader(test *testing.T) *windowsReader {
	test.Helper()
	logOutput := &bytes.Buffer{}
	test.Cleanup(func() {
		if logOutput.Len() > 0 {
			test.Errorf("the collector logged:\n%s", logOutput)
		}
	})
	return newCoreReader("", slog.New(slog.NewTextHandler(logOutput, nil)))
}

// collect returns the values of the reader's next collection by their series.
func collect(test *testing.T, reader *windowsReader) map[string]float64 {
	test.Helper()
	values := map[string]float64{}
	for _, sample := range reader.read(test.Context(), time.Now()) {
		values[seriesText(sample)] = sample.GetValue()
	}
	return values
}

// AC-9: the memory, the system drive and the time since the start agree with
// what Windows' own commands say. What changes meanwhile lies between what the
// agent reads before and after them, give or take a tolerance.
func TestRealFiguresAgreeWithWindows(test *testing.T) {
	const bytesPerKilobyte = 1 << 10
	reader := newRealReader(test)
	before := collect(test, reader)
	figures := readWindowsFigures(test)
	after := collect(test, reader)

	memoryTotal, driveTotal := float64(figures.MemoryTotalBytes), float64(figures.DriveTotalBytes)
	systemDrive := os.Getenv("SystemDrive")
	for _, windowsSays := range []struct {
		sample    *agentprotocol.MetricSample
		tolerance float64
	}{
		{coreSample(metrics.MemoryTotalBytes, memoryTotal), 0},
		{coreSample(metrics.MemoryUsedBytes, memoryTotal-float64(figures.MemoryFreeKilobytes)*bytesPerKilobyte), memoryTotal / 10},
		{labeledCoreSample(metrics.DiskTotalBytes, "mount", systemDrive, driveTotal), 0},
		{labeledCoreSample(metrics.DiskUsedBytes, "mount", systemDrive, driveTotal-float64(figures.DriveFreeBytes)), 1 << 30},
		{coreSample(metrics.UptimeSeconds, float64(figures.UptimeSeconds)), 2},
	} {
		series, windowsValue := seriesText(windowsSays.sample), windowsSays.sample.GetValue()
		valueBefore, wasReadBefore := before[series]
		valueAfter, wasReadAfter := after[series]
		if !wasReadBefore || !wasReadAfter || windowsValue <= 0 {
			test.Errorf("%s: read before: %t, after: %t; Windows says %.0f; want a value from each", series, wasReadBefore, wasReadAfter, windowsValue)
			continue
		}
		test.Logf("%s: %.0f before, %.0f after; Windows says %.0f", series, valueBefore, valueAfter, windowsValue)
		lowest, highest := min(valueBefore, valueAfter)-windowsSays.tolerance, max(valueBefore, valueAfter)+windowsSays.tolerance
		if windowsValue < lowest || windowsValue > highest {
			test.Errorf("%s: Windows says %.0f, want it from %.0f to %.0f", series, windowsValue, lowest, highest)
		}
	}
}

// transferSum returns what all of devices have moved together.
func transferSum(devices map[string]transferredBytes) transferredBytes {
	var sum transferredBytes
	for _, transferred := range devices {
		sum.inbound += transferred.inbound
		sum.outbound += transferred.outbound
	}
	return sum
}

// wantNoneFallen fails the test if a device's counter is lower than before. One
// that wasn't there before isn't compared.
func wantNoneFallen(test *testing.T, before, after map[string]transferredBytes) {
	test.Helper()
	for name, transferred := range after {
		earlier, wasPresent := before[name]
		if !wasPresent || earlier.device != transferred.device {
			continue
		}
		if transferred.inbound < earlier.inbound || transferred.outbound < earlier.outbound {
			test.Errorf("the counters of %s fell from %+v to %+v", name, earlier, transferred)
		}
	}
}

// AC-9: the counters of the disks never fall, and what is written to a disk
// shows in them.
func TestRealDiskCountersOnlyRise(test *testing.T) {
	const writtenBytes = 32 << 20
	reader := newRealReader(test)
	collect(test, reader)
	before := reader.previousDisks
	test.Logf("before writing: %+v", before)

	file, createError := os.Create(filepath.Join(test.TempDir(), "written"))
	if createError != nil {
		test.Fatal(createError)
	}
	content := make([]byte, writtenBytes)
	if _, randomError := rand.Read(content); randomError != nil {
		test.Fatal(randomError)
	}
	_, writeError := file.Write(content)
	syncError := file.Sync()
	closeError := file.Close()
	if writeError != nil || syncError != nil || closeError != nil {
		test.Fatalf("writing a file: %v, syncing it: %v, closing it: %v", writeError, syncError, closeError)
	}

	collect(test, reader)
	after := reader.previousDisks
	test.Logf("after writing: %+v", after)
	wantNoneFallen(test, before, after)
	sumBefore, sumAfter := transferSum(before), transferSum(after)
	if sumAfter.outbound < sumBefore.outbound+writtenBytes {
		test.Errorf("the disks have written %d bytes, before it was %d; want at least the file's %d more", sumAfter.outbound, sumBefore.outbound, writtenBytes)
	}
	// Reading the file back would only show whether Windows still had it in
	// memory. But the system was started from a disk.
	if sumAfter.inbound == 0 {
		test.Error("the disks have read nothing, want at least what Windows needed to start")
	}
}

// makeTraffic has the machine send and receive something. It asks the machine's
// name server for a name that can't exist (RFC 6761), and a new one each time,
// since Windows remembers the answer.
func makeTraffic(ctx context.Context) {
	// Any answer is traffic. Without one the caller asks again.
	_, _ = net.DefaultResolver.LookupHost(ctx, fmt.Sprintf("%s.invalid", strings.ToLower(rand.Text())))
}

// AC-9: the counters of the network adapters never fall, and rise in both
// directions with traffic. An adapter that Windows shows twice (a known limit on
// virtual machines, spec m1/metrics-collection) shows in the test's output.
func TestRealAdapterCountersOnlyRise(test *testing.T) {
	adapters, listError := systemCalls{}.networkAdapters()
	if listError != nil {
		test.Fatal(listError)
	}
	for _, adapter := range adapters {
		test.Logf("adapter %q: flags %08b, status %d, received %d, sent %d, counted: %t",
			textUntilTerminator(adapter.alias), adapter.flags, adapter.operationalStatus, adapter.received, adapter.sent, adapter.isPhysical())
	}

	reader := newRealReader(test)
	collect(test, reader)
	first := reader.previousAdapters
	if len(first) == 0 {
		test.Fatal("no network adapter is counted, want at least one")
	}
	sumBefore, sumAfter := transferSum(first), transferSum(first)
	timeoutContext, cancel := context.WithTimeout(test.Context(), time.Minute)
	defer cancel()
	for sumAfter.inbound <= sumBefore.inbound || sumAfter.outbound <= sumBefore.outbound {
		if timeoutContext.Err() != nil {
			test.Fatalf("the adapters have moved %+v, before it was %+v; want more in both directions", sumAfter, sumBefore)
		}
		makeTraffic(timeoutContext)
		// Windows doesn't update the counters with every packet.
		time.Sleep(100 * time.Millisecond)
		previous := reader.previousAdapters
		collect(test, reader)
		wantNoneFallen(test, previous, reader.previousAdapters)
		sumAfter = transferSum(reader.previousAdapters)
	}
	test.Logf("before the traffic: %+v", first)
	test.Logf("after the traffic: %+v", reader.previousAdapters)
}

// usageDuring returns the processor's usage over the next few seconds, and fails
// the test if any share of its time isn't one from 0 to 1.
func usageDuring(test *testing.T, reader *windowsReader) float64 {
	test.Helper()
	collect(test, reader)
	time.Sleep(3 * time.Second)
	values := collect(test, reader)
	for series, value := range values {
		if strings.Contains(series, "_ratio") && (value < 0 || value > 1) {
			test.Errorf("%s is %v, want it from 0 to 1", series, value)
		}
	}
	usage, wasRead := values[seriesText(coreSample(metrics.CPUUsageRatio, 0))]
	if !wasRead {
		test.Fatal("the processor's usage is missing")
	}
	test.Logf("the processor's usage: %.3f", usage)
	return usage
}

// AC-9: the processor's usage is a share from 0 to 1, low at rest and nearly 1
// with every processor at work. tools/test-windows.sh runs this test by its name,
// after all others: they would keep the machine busy.
func TestRealProcessorUsageRisesUnderLoad(test *testing.T) {
	const atRest, underLoad = 0.5, 0.9
	reader := newRealReader(test)
	// What Windows still does after the other tests ends by itself.
	deadline := time.Now().Add(time.Minute)
	for usageDuring(test, reader) > atRest {
		if time.Now().After(deadline) {
			test.Fatalf("the machine didn't come to rest within a minute: its usage stayed over %v", atRest)
		}
	}

	var isDone atomic.Bool
	var workers sync.WaitGroup
	for range runtime.NumCPU() {
		workers.Go(func() {
			for !isDone.Load() {
			}
		})
	}
	usage := usageDuring(test, reader)
	isDone.Store(true)
	workers.Wait()
	if usage < underLoad {
		test.Errorf("with %d processors at work the usage is %.3f, want at least %v", runtime.NumCPU(), usage, underLoad)
	}
}
