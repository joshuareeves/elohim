package collector

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/metrics-collection; AC numbers refer to it. They read
// the machines in testdata (see its README), never the one they run on.

// firstCollection is when the tests' first collection is made.
var firstCollection = time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC)

// testMachine is a host whose files are in a folder of the test's, read by a
// collector as an agent in a container would.
type testMachine struct {
	test *testing.T
	// root is the host root.
	root string
	// fileSystems is what statfs answers, by the host's own path.
	fileSystems map[string]unix.Statfs_t
	// asked are the paths statfs was called with.
	asked       []string
	reader      *coreReader
	collections *schedule
	now         time.Time
	logs        *bytes.Buffer
	// delivered is the last collection, nil if there was none.
	delivered []*agentprotocol.MetricSample
}

// emptyMachine returns a machine without any file.
func emptyMachine(test *testing.T, root string) *testMachine {
	test.Helper()
	machine := &testMachine{test: test, root: root, fileSystems: map[string]unix.Statfs_t{}, now: firstCollection, logs: &bytes.Buffer{}}
	logger := slog.New(slog.NewJSONHandler(machine.logs, nil))
	machine.reader = newCoreReaderWith(root, machine.measureFileSystem, logger)
	machine.collections = &schedule{
		readCore: machine.reader.read,
		limits:   newSampleLimits(logger),
		now:      func() time.Time { return machine.now },
		deliver:  func(samples []*agentprotocol.MetricSample) { machine.delivered = samples },
	}
	return machine
}

// fixtureMachine returns the machine in testdata/name at the time of its first
// collection, in a folder named host beside nothing else.
func fixtureMachine(test *testing.T, name string) *testMachine {
	test.Helper()
	machine := emptyMachine(test, filepath.Join(test.TempDir(), "host"))
	machine.addFixture(name)
	return machine
}

// addFixture gives the machine the files and file systems of testdata/name.
func (machine *testMachine) addFixture(name string) {
	machine.test.Helper()
	machine.addArchive(readFixture(machine.test, name, "first.txt"))
	for line := range strings.Lines(readFixture(machine.test, name, "statfs.txt")) {
		// Each line is the size of a block, then the number of blocks, of free
		// ones and of those available to users, then the path.
		fields := strings.SplitN(strings.TrimSpace(line), " ", 5)
		var fileSystem unix.Statfs_t
		numbers := strings.Join(fields[:4], " ")
		if _, scanError := fmt.Sscan(numbers, &fileSystem.Frsize, &fileSystem.Blocks, &fileSystem.Bfree, &fileSystem.Bavail); scanError != nil {
			machine.test.Fatal(scanError)
		}
		machine.fileSystems[fields[4]] = fileSystem
	}
}

func readFixture(test *testing.T, machineName, file string) string {
	test.Helper()
	content, readError := fs.ReadFile(os.DirFS("testdata"), path.Join(machineName, file))
	if readError != nil {
		test.Fatal(readError)
	}
	return string(content)
}

// addArchive writes the files of a fixture: each begins with a line
// "-- path --", or is a link if that line is "-- path -> target --".
func (machine *testMachine) addArchive(archive string) {
	machine.test.Helper()
	filePath := ""
	var content strings.Builder
	finishFile := func() {
		if filePath != "" {
			machine.write(filePath, content.String())
		}
		filePath = ""
		content.Reset()
	}
	for line := range strings.Lines(archive) {
		header, isHeader := strings.CutPrefix(line, "-- ")
		if !isHeader {
			content.WriteString(line)
			continue
		}
		finishFile()
		entry := strings.TrimSuffix(header, " --\n")
		linkPath, target, isLink := strings.Cut(entry, " -> ")
		if isLink {
			machine.link(linkPath, target)
		} else {
			filePath = entry
		}
	}
	finishFile()
}

// write puts a file on the machine, in place of what was there.
func (machine *testMachine) write(path, content string) {
	machine.test.Helper()
	fullPath := filepath.Join(machine.root, path)
	if createError := os.MkdirAll(filepath.Dir(fullPath), 0o700); createError != nil {
		machine.test.Fatal(createError)
	}
	if writeError := os.WriteFile(fullPath, []byte(content), 0o600); writeError != nil {
		machine.test.Fatal(writeError)
	}
}

func (machine *testMachine) read(path string) string {
	machine.test.Helper()
	content, readError := fs.ReadFile(os.DirFS(machine.root), path)
	if readError != nil {
		machine.test.Fatal(readError)
	}
	return string(content)
}

func (machine *testMachine) link(path, target string) {
	machine.test.Helper()
	fullPath := filepath.Join(machine.root, path)
	if createError := os.MkdirAll(filepath.Dir(fullPath), 0o700); createError != nil {
		machine.test.Fatal(createError)
	}
	if linkError := os.Symlink(target, fullPath); linkError != nil {
		machine.test.Fatal(linkError)
	}
}

func (machine *testMachine) remove(path string) {
	machine.test.Helper()
	if removeError := os.RemoveAll(filepath.Join(machine.root, path)); removeError != nil {
		machine.test.Fatal(removeError)
	}
}

// makeUnreadable puts a folder in a file's place: opening it succeeds and
// reading it fails, as with a sensor that doesn't answer.
func (machine *testMachine) makeUnreadable(path string) {
	machine.test.Helper()
	machine.remove(path)
	if createError := os.MkdirAll(filepath.Join(machine.root, path), 0o700); createError != nil {
		machine.test.Fatal(createError)
	}
}

// measureFileSystem stands in for unix.Statfs. Asking about a path that the
// fixture doesn't list fails the test: on a real machine it could be a dead
// network share.
func (machine *testMachine) measureFileSystem(path string, result *unix.Statfs_t) error {
	machine.asked = append(machine.asked, path)
	hostPath, isOnHost := strings.CutPrefix(path, machine.root)
	if !isOnHost {
		machine.test.Errorf("statfs was called with %s, which isn't under the host root %s", path, machine.root)
		return unix.ENOENT
	}
	if hostPath == "" {
		hostPath = "/"
	}
	fileSystem, isListed := machine.fileSystems[hostPath]
	if !isListed {
		machine.test.Errorf("statfs was called for %s, which the fixture doesn't list", hostPath)
		return unix.ENOENT
	}
	*result = fileSystem
	return nil
}

// collect makes a collection and returns its values by series, written
// core.name{label="value"}.
func (machine *testMachine) collect() map[string]float64 {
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
func (machine *testMachine) collectAfter(elapsed time.Duration) map[string]float64 {
	machine.test.Helper()
	machine.now = machine.now.Add(elapsed)
	return machine.collect()
}

// wantNoLogs fails the test if anything was logged.
func (machine *testMachine) wantNoLogs() {
	machine.test.Helper()
	if machine.logs.Len() > 0 {
		machine.test.Errorf("logged:\n%s", machine.logs)
	}
}

// expectedSeries returns what testdata/name's second collection must hold.
func expectedSeries(test *testing.T, name string) map[string]float64 {
	test.Helper()
	expected := map[string]float64{}
	for line := range strings.Lines(readFixture(test, name, "expected.txt")) {
		text := strings.TrimSpace(line)
		separator := strings.LastIndexByte(text, ' ')
		value, parseError := strconv.ParseFloat(text[separator+1:], 64)
		if parseError != nil {
			test.Fatal(parseError)
		}
		expected[text[:separator]] = value
	}
	return expected
}

// wantValues fails the test for every series that is missing, extra or has
// another value.
func wantValues(test *testing.T, got, want map[string]float64) {
	test.Helper()
	problems := differences(got, want)
	for _, problem := range problems {
		test.Error(problem)
	}
}

func differences(got, want map[string]float64) []string {
	var problems []string
	for series, wantValue := range want {
		gotValue, found := got[series]
		if !found {
			problems = append(problems, fmt.Sprintf("%s is missing", series))
		} else if math.Abs(gotValue-wantValue) > 1e-9*math.Max(1, math.Abs(wantValue)) {
			problems = append(problems, fmt.Sprintf("%s is %v, want %v", series, gotValue, wantValue))
		}
	}
	for series, gotValue := range got {
		if _, isWanted := want[series]; !isWanted {
			problems = append(problems, fmt.Sprintf("%s (%v) isn't wanted", series, gotValue))
		}
	}
	slices.Sort(problems)
	return problems
}

// without returns the values whose series doesn't start with any of prefixes.
func without(values map[string]float64, prefixes ...string) map[string]float64 {
	rest := maps.Clone(values)
	for series := range values {
		for _, prefix := range prefixes {
			if strings.HasPrefix(series, prefix) {
				delete(rest, series)
			}
		}
	}
	return rest
}

// only returns the values whose series start with prefix.
func only(values map[string]float64, prefix string) map[string]float64 {
	matching := maps.Clone(values)
	maps.DeleteFunc(matching, func(series string, _ float64) bool { return !strings.HasPrefix(series, prefix) })
	return matching
}

// intervalSeries are the series computed over an interval, which a first
// collection can't have.
var intervalSeries = []string{"core.cpu_", "core.disk_read_", "core.disk_write_", "core.network_"}

var errNoAnswer = errors.New("no answer")
