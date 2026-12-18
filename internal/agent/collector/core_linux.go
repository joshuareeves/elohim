package collector

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

const (
	// maximumSmallFileBytes is how much of a file holding one value or one
	// line is read: a sysfs file is at most a page.
	maximumSmallFileBytes = 4096
	// maximumLineBytes is the longest line read from a file of many. The
	// ones used here are under 20 KB (a mount path of 4,096 bytes, each
	// escaped as four); an overlay mount's layers can make a line longer.
	maximumLineBytes = 64 * 1024
	// maximumLinesFileBytes is the largest file of lines read. A machine
	// with 50,000 mounted ZFS snapshots has a mountinfo of about 10 MB.
	maximumLinesFileBytes = 16 * 1024 * 1024
)

var (
	errNotNumber    = errors.New("the content isn't a number")
	errMalformed    = errors.New("the content doesn't have the expected form")
	errFileTooLarge = errors.New("the file is larger than the agent reads")
)

// fileSystemMeasure asks for the size and free space of the file system at
// path. Outside tests it is unix.Statfs.
type fileSystemMeasure func(path string, result *unix.Statfs_t) error

// coreReader reads the core series from /proc and /sys, and keeps the
// counters of the last collection, which the next one's rates need. It isn't
// safe for concurrent use.
type coreReader struct {
	// hostRoot is the folder the host's file system is seen under.
	hostRoot string
	// hostFiles is the host's file system, from its root.
	hostFiles         fs.FS
	measureFileSystem fileSystemMeasure
	failures          *sourceFailures

	// What the collection before this one read; all empty before the first.
	previousCollection time.Time
	previousCPUTimes   map[string]cpuTimes
	previousDisks      map[string]transferredBytes
	previousInterfaces map[string]transferredBytes
}

func newCoreReader(hostRoot string, logger *slog.Logger) *coreReader {
	return newCoreReaderWith(hostRoot, unix.Statfs, logger)
}

// newCoreReaderWith is newCoreReader with the one source that isn't a file
// chosen by the caller.
func newCoreReaderWith(hostRoot string, measureFileSystem fileSystemMeasure, logger *slog.Logger) *coreReader {
	return &coreReader{
		hostRoot:           hostRoot,
		hostFiles:          os.DirFS(hostRoot),
		measureFileSystem:  measureFileSystem,
		failures:           newSourceFailures(logger),
		previousCPUTimes:   map[string]cpuTimes{},
		previousDisks:      map[string]transferredBytes{},
		previousInterfaces: map[string]transferredBytes{},
	}
}

// read returns the core samples as of collectedAt, without timestamps. A
// source that can't be read costs only its own series. It returns early,
// with a part of them, when ctx is cancelled.
func (reader *coreReader) read(ctx context.Context, collectedAt time.Time) []*agentprotocol.MetricSample {
	elapsedSeconds := collectedAt.Sub(reader.previousCollection).Seconds()
	reader.previousCollection = collectedAt

	// The counters come first, right after collectedAt was taken: rates
	// divide by the time between two of those. What can be slow, asking
	// disks for their free space and temperature, comes last.
	samples := reader.cpuSamples()
	samples = append(samples, reader.diskTransferSamples(elapsedSeconds)...)
	samples = append(samples, reader.interfaceTransferSamples(elapsedSeconds)...)
	samples = append(samples, reader.loadSamples()...)
	samples = append(samples, reader.uptimeSamples()...)
	samples = append(samples, reader.memorySamples()...)
	samples = append(samples, reader.diskSpaceSamples(ctx)...)
	samples = append(samples, reader.temperatureSamples(ctx)...)
	reader.failures.endCollection()
	return samples
}

// coreSample returns a sample of a core series without labels.
func coreSample(name string, value float64) *agentprotocol.MetricSample {
	return &agentprotocol.MetricSample{Namespace: metrics.CoreNamespace, Name: name, Value: value}
}

// labeledCoreSample returns a sample of a core series with one label.
func labeledCoreSample(name, labelName, labelValue string, value float64) *agentprotocol.MetricSample {
	sample := coreSample(name, value)
	sample.Labels = map[string]string{labelName: labelValue}
	return sample
}

// hostPath returns where the host's absolute path is seen from here. It
// never leaves the host root: Clean drops any ".." that would.
func (reader *coreReader) hostPath(path string) string {
	return filepath.Join(reader.hostRoot, filepath.Clean("/"+path))
}

// requiredText returns the content of a small file every machine has,
// without the white space around it. A failure is reported.
func (reader *coreReader) requiredText(path string) (text string, found bool) {
	text, readError := reader.readSmallFile(path)
	if readError != nil {
		reader.failures.report(path, readError)
		return "", false
	}
	return text, true
}

// optionalText is requiredText for a file that may not exist, which isn't a
// failure: not every device has it, or the device was just removed.
func (reader *coreReader) optionalText(path string) (text string, found bool) {
	text, readError := reader.readSmallFile(path)
	if readError != nil {
		if !errors.Is(readError, fs.ErrNotExist) {
			reader.failures.report(path, readError)
		}
		return "", false
	}
	return text, true
}

func (reader *coreReader) readSmallFile(path string) (string, error) {
	file, openError := reader.hostFiles.Open(path)
	if openError != nil {
		return "", openError
	}
	// Nothing was written, so a failed close loses nothing.
	defer func() { _ = file.Close() }()
	content, readError := io.ReadAll(io.LimitReader(file, maximumSmallFileBytes))
	if readError != nil {
		return "", readError
	}
	return strings.TrimSpace(string(content)), nil
}

// optionalCounter returns the number a small file holds, if it exists.
func (reader *coreReader) optionalCounter(path string) (count uint64, found bool) {
	text, found := reader.optionalText(path)
	if !found {
		return 0, false
	}
	count, parseError := strconv.ParseUint(text, 10, 64)
	if parseError != nil {
		// Its own text quotes the content.
		reader.failures.report(path, errNotNumber)
		return 0, false
	}
	return count, true
}

// exists reports whether there is something at path. A failure other than
// that is reported.
func (reader *coreReader) exists(path string) bool {
	_, checkError := fs.Stat(reader.hostFiles, path)
	if checkError != nil && !errors.Is(checkError, fs.ErrNotExist) {
		reader.failures.report(path, checkError)
	}
	return checkError == nil
}

// requiredEntries returns what a folder every machine has holds, sorted by
// name. A failure is reported.
func (reader *coreReader) requiredEntries(path string) []fs.DirEntry {
	entries, listError := fs.ReadDir(reader.hostFiles, path)
	if listError != nil {
		reader.failures.report(path, listError)
	}
	return entries
}

// optionalEntries is requiredEntries for a folder that may not exist.
func (reader *coreReader) optionalEntries(path string) []fs.DirEntry {
	entries, listError := fs.ReadDir(reader.hostFiles, path)
	if listError != nil && !errors.Is(listError, fs.ErrNotExist) {
		reader.failures.report(path, listError)
	}
	return entries
}

// forEachLine calls handleLine with each line of the file at path until it
// returns false. Lines over maximumLineBytes are skipped. After an error,
// drop what handleLine was given: the last line may have been cut.
func (reader *coreReader) forEachLine(path string, handleLine func(line string) (proceed bool)) error {
	file, openError := reader.hostFiles.Open(path)
	if openError != nil {
		return openError
	}
	// Nothing was written, so a failed close loses nothing.
	defer func() { _ = file.Close() }()
	limited := &io.LimitedReader{R: file, N: maximumLinesFileBytes + 1}
	lines := bufio.NewReaderSize(limited, maximumLineBytes)
	isContinuation := false
	for {
		line, isUnfinished, readError := lines.ReadLine()
		if errors.Is(readError, io.EOF) {
			if limited.N == 0 {
				return errFileTooLarge
			}
			return nil
		}
		if readError != nil {
			return readError
		}
		isWhole := !isContinuation && !isUnfinished
		isContinuation = isUnfinished
		if isWhole && !handleLine(string(line)) {
			return nil
		}
	}
}

// sourceFailures logs each source that can't be read once, until it can be
// read again. It remembers only the sources that failed in the last
// collection.
type sourceFailures struct {
	logger *slog.Logger
	// failedBefore are the sources that failed in the collection before this
	// one, failedNow those that failed in this one.
	failedBefore, failedNow map[string]struct{}
}

func newSourceFailures(logger *slog.Logger) *sourceFailures {
	return &sourceFailures{logger: logger, failedBefore: map[string]struct{}{}, failedNow: map[string]struct{}{}}
}

// report logs that source, a path on the host, couldn't be read, unless that
// was logged and it hasn't been read since.
func (failures *sourceFailures) report(source string, failure error) {
	_, isKnown := failures.failedBefore[source]
	_, isRepeated := failures.failedNow[source]
	failures.failedNow[source] = struct{}{}
	if isKnown || isRepeated {
		return
	}
	// The source says which file it was. The error's own path is sometimes
	// that one, and sometimes has the host root before it.
	if pathError := (*fs.PathError)(nil); errors.As(failure, &pathError) {
		failure = pathError.Err
	}
	// Escaped, because others can choose a mount's path.
	failures.logger.Warn("reading a source of metrics failed: its series are missing until it can be read",
		"source", shortened(escaped(source)), "error", failure)
}

// endCollection forgets the sources that could be read in this collection.
func (failures *sourceFailures) endCollection() {
	failures.failedBefore, failures.failedNow = failures.failedNow, map[string]struct{}{}
}
