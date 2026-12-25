package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"elohim/internal/hub/database"
	"elohim/internal/shared/loopbacktest"
)

// runMainVariable makes the test binary run the hub's main instead of the
// tests, so the tests can start the real hub process and signal it.
const runMainVariable = "ELOHIM_HUB_TEST_RUN_MAIN"

func TestMain(testMain *testing.M) {
	if os.Getenv(runMainVariable) == "1" {
		main()
		return
	}
	os.Exit(testMain.Run())
}

// processOutput is what a process has written to one of its streams. It can be read
// while the process writes.
type processOutput struct {
	// mutex guards content.
	mutex   sync.Mutex
	content bytes.Buffer
}

func (output *processOutput) Write(written []byte) (int, error) {
	output.mutex.Lock()
	defer output.mutex.Unlock()
	return output.content.Write(written)
}

// String returns everything written so far.
func (output *processOutput) String() string { return string(output.Bytes()) }

// Bytes returns a copy of everything written so far.
func (output *processOutput) Bytes() []byte {
	output.mutex.Lock()
	defer output.mutex.Unlock()
	return bytes.Clone(output.content.Bytes())
}

type hubProcess struct {
	command        *exec.Cmd
	standardOutput *processOutput
	standardError  *processOutput
	done           chan error
	// exited is set once wait has seen the process end.
	exited bool
}

// startHubProcess runs the hub as a child process with exactly the given
// environment variables (plus the switch into main).
func startHubProcess(test *testing.T, environment ...string) *hubProcess {
	test.Helper()
	return startProcess(test, nil, environment...)
}

// startProcess is startHubProcess with the command line's arguments after the
// program name.
func startProcess(test *testing.T, arguments []string, environment ...string) *hubProcess {
	test.Helper()
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	return startProgram(test, executable, arguments, append([]string{runMainVariable + "=1"}, environment...)...)
}

// startProgram is startProcess for a program that is built already, with exactly the
// given environment variables.
func startProgram(test *testing.T, path string, arguments []string, environment ...string) *hubProcess {
	test.Helper()
	//nolint:gosec // G204: the program is this test binary, re-run as the hub (see TestMain), or a hub that the test has built, and the arguments are the tests' own.
	command := exec.CommandContext(context.Background(), path, arguments...)
	command.Env = environment
	standardOutput, standardError := &processOutput{}, &processOutput{}
	command.Stdout = standardOutput
	command.Stderr = standardError
	if startError := command.Start(); startError != nil {
		test.Fatal(startError)
	}
	process := &hubProcess{command: command, standardOutput: standardOutput, standardError: standardError, done: make(chan error, 1)}
	go func() { process.done <- command.Wait() }()
	test.Cleanup(func() {
		if !process.exited {
			// The test has already failed; this only stops a leaked process.
			killError := command.Process.Kill()
			waitError := <-process.done
			test.Logf("stopped the hub process left running (kill: %v, exit: %v)", killError, waitError)
		}
	})
	return process
}

// wait returns the exit code once the process ends. Only then do standardOutput and
// standardError have everything.
func (process *hubProcess) wait(test *testing.T) int {
	test.Helper()
	select {
	case waitError := <-process.done:
		process.exited = true
		if exitError, isExitError := errors.AsType[*exec.ExitError](waitError); isExitError {
			return exitError.ExitCode()
		}
		if waitError != nil {
			test.Fatal(waitError)
		}
		return 0
	case <-time.After(20 * time.Second):
		test.Fatal("hub process didn't exit within 20s")
		return -1
	}
}

// freeLoopbackAddress returns an address for a child process that must be told its
// port up front. It stays free for the processes of this test, also between two.
func freeLoopbackAddress(test *testing.T) string {
	test.Helper()
	return loopbacktest.ReserveAddress(test, "127.0.0.1")
}

// hubClient calls the hub processes that these tests start. It doesn't check
// their certificates, and so connects to loopback addresses only.
var hubClient = &http.Client{Transport: &http.Transport{
	DialContext:       (&net.Dialer{Control: refuseOtherMachines}).DialContext,
	ForceAttemptHTTP2: true,
	//nolint:gosec // G402: a test client that can't leave this machine.
	TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
}}

// refuseOtherMachines is a net.Dialer's Control that lets it connect to
// loopback addresses only.
func refuseOtherMachines(_, address string, _ syscall.RawConn) error {
	destination, parseError := netip.ParseAddrPort(address)
	if parseError != nil {
		return parseError
	}
	if !destination.Addr().IsLoopback() {
		return fmt.Errorf("%s isn't a loopback address", address)
	}
	return nil
}

func waitUntilServing(test *testing.T, process *hubProcess, address string) {
	test.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		request, requestError := http.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("https://%s/api/v1/setup", address), nil)
		if requestError != nil {
			test.Fatal(requestError)
		}
		response, getError := hubClient.Do(request)
		if getError == nil {
			closeError := response.Body.Close()
			if response.StatusCode == http.StatusOK && closeError == nil {
				return
			}
		}
		select {
		case waitError := <-process.done:
			process.exited = true
			test.Fatalf("hub exited before serving: %v\nstdout:\n%s", waitError, process.standardOutput)
		case <-time.After(20 * time.Millisecond):
		}
	}
	test.Fatal("hub didn't serve within 20s")
}

// logLines decodes standardOutput as JSON lines, failing on any line that isn't.
func logLines(test *testing.T, standardOutput string) []map[string]any {
	test.Helper()
	var entries []map[string]any
	scanner := bufio.NewScanner(strings.NewReader(standardOutput))
	for scanner.Scan() {
		var entry map[string]any
		if decodeError := json.Unmarshal(scanner.Bytes(), &entry); decodeError != nil {
			test.Fatalf("stdout line %q isn't JSON: %v", scanner.Text(), decodeError)
		}
		entries = append(entries, entry)
	}
	return entries
}

// loggedMessages is the set of messages among entries.
func loggedMessages(entries []map[string]any) map[string]struct{} {
	messages := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if message, isString := entry["msg"].(string); isString {
			messages[message] = struct{}{}
		}
	}
	return messages
}

// AC-1, AC-4, AC-17: the hub reads its settings from the environment, logs
// JSON lines to standard output, and on SIGTERM or SIGINT shuts down, closes its
// database without leaving a -wal file, and exits 0.
func TestHubExitsCleanlyOnSignals(test *testing.T) {
	for _, stopSignal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		test.Run(stopSignal.String(), func(test *testing.T) {
			dataDirectory := filepath.Join(test.TempDir(), "data") // the hub creates it
			address := freeLoopbackAddress(test)
			process := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+address)
			waitUntilServing(test, process, address)

			if signalError := process.command.Process.Signal(stopSignal); signalError != nil {
				test.Fatal(signalError)
			}

			if exitCode := process.wait(test); exitCode != 0 {
				test.Errorf("exit code %d, want 0; stdout:\n%s", exitCode, process.standardOutput)
			}
			messages := loggedMessages(logLines(test, process.standardOutput.String()))
			for _, message := range []string{"hub started", "http request", "shutting down", "hub stopped"} {
				if _, logged := messages[message]; !logged {
					test.Errorf("no %q log line; stdout:\n%s", message, process.standardOutput)
				}
			}
			if _, inspectError := os.Stat(filepath.Join(dataDirectory, "elohim.db-wal")); !errors.Is(inspectError, os.ErrNotExist) {
				test.Errorf("-wal file left behind (stat error: %v)", inspectError)
			}
		})
	}
}

// AC-4: nothing below the configured level is logged.
func TestHubLogsAtTheConfiguredLevel(test *testing.T) {
	address := freeLoopbackAddress(test)
	process := startHubProcess(test, "ELOHIM_DATA_DIR="+filepath.Join(test.TempDir(), "data"), "ELOHIM_LISTEN="+address, "ELOHIM_LOG_LEVEL=warn")
	waitUntilServing(test, process, address)
	if signalError := process.command.Process.Signal(syscall.SIGTERM); signalError != nil {
		test.Fatal(signalError)
	}
	if exitCode := process.wait(test); exitCode != 0 {
		test.Fatalf("exit code %d, want 0", exitCode)
	}

	for _, entry := range logLines(test, process.standardOutput.String()) {
		if entry["level"] == "INFO" || entry["level"] == "DEBUG" {
			test.Errorf("logged %v at log level warn", entry)
		}
	}
}

// AC-2: a bad setting stops the hub with a non-zero exit and an error, on
// standard output as JSON, naming the setting.
func TestHubExitsNonZeroOnBadSettings(test *testing.T) {
	cases := []struct {
		name        string
		environment []string
		wantSetting string
	}{
		{"missing data directory", nil, "ELOHIM_DATA_DIR"},
		{"invalid log level", []string{"ELOHIM_DATA_DIR=" + test.TempDir(), "ELOHIM_LOG_LEVEL=loud"}, "ELOHIM_LOG_LEVEL"},
		{"unparsable listen address", []string{"ELOHIM_DATA_DIR=" + test.TempDir(), "ELOHIM_LISTEN=localhost"}, "ELOHIM_LISTEN"},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			process := startHubProcess(test, testCase.environment...)
			if exitCode := process.wait(test); exitCode == 0 {
				test.Error("exit code 0, want non-zero")
			}
			entries := logLines(test, process.standardOutput.String())
			if len(entries) != 1 {
				test.Fatalf("stdout %s, want one log line", process.standardOutput)
			}
			loggedError, _ := entries[0]["error"].(string)
			if entries[0]["level"] != "ERROR" || !strings.Contains(loggedError, testCase.wantSetting) {
				test.Errorf("stdout %s, want one ERROR line naming %s", process.standardOutput, testCase.wantSetting)
			}
		})
	}
}

// AC-7, AC-8: a database with a schema newer than the hub's migrations stops
// the hub before it serves: a non-zero exit, and an ERROR line stating both
// versions.
func TestHubExitsNonZeroOnANewerSchema(test *testing.T) {
	seedContext := context.Background()
	dataDirectory := filepath.Join(test.TempDir(), "data")
	if createDirectoryError := os.Mkdir(dataDirectory, 0o700); createDirectoryError != nil {
		test.Fatal(createDirectoryError)
	}
	pool, openError := database.Open(seedContext, filepath.Join(dataDirectory, "elohim.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	_, seedError := pool.ExecContext(seedContext, `
		CREATE TABLE goose_db_version (id INTEGER PRIMARY KEY AUTOINCREMENT, version_id INTEGER NOT NULL, is_applied INTEGER NOT NULL, tstamp TIMESTAMP DEFAULT (datetime('now')));
		INSERT INTO goose_db_version (version_id, is_applied) VALUES (0, 1), (99999, 1);`)
	if closeError := pool.Close(); seedError != nil || closeError != nil {
		test.Fatal(errors.Join(seedError, closeError))
	}

	process := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+freeLoopbackAddress(test))

	if exitCode := process.wait(test); exitCode == 0 {
		test.Error("exit code 0, want non-zero")
	}
	bothVersionsPattern := regexp.MustCompile(`schema version 99999, newer than this hub's newest migration \d+`)
	for _, entry := range logLines(test, process.standardOutput.String()) {
		if loggedError, _ := entry["error"].(string); entry["level"] == "ERROR" && bothVersionsPattern.MatchString(loggedError) {
			return
		}
	}
	test.Errorf("no ERROR line stating both schema versions; stdout:\n%s", process.standardOutput)
}

// m2/accounts-and-sessions AC-19: the hub tells Go's garbage collector to stay
// below 400 MiB, unless GOMEMLIMIT is set. Go has applied that one by itself when
// the program starts.
func TestTheHubLimitsItsMemoryUnlessGoIsToldToAlready(test *testing.T) {
	const limitBefore = 1 << 40
	cases := []struct {
		name, variable string
		wantLimit      int64
	}{
		{"without GOMEMLIMIT", "", 400 * 1024 * 1024},
		{"with GOMEMLIMIT", "1TiB", limitBefore},
		{"with GOMEMLIMIT off", "off", limitBefore},
	}
	originalLimit := debug.SetMemoryLimit(limitBefore)
	defer debug.SetMemoryLimit(originalLimit)
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			debug.SetMemoryLimit(limitBefore)
			lookupEnvironment := func(name string) string {
				if name == "GOMEMLIMIT" {
					return testCase.variable
				}
				return ""
			}

			// It has no data folder, so it stops right after its start.
			if exitCode := run(context.Background(), nil, lookupEnvironment, io.Discard, io.Discard); exitCode != 1 {
				test.Errorf("exit code %d, want 1", exitCode)
			}

			if memoryLimit := debug.SetMemoryLimit(-1); memoryLimit != testCase.wantLimit { // -1 only reads it
				test.Errorf("the memory limit is %d bytes, want %d", memoryLimit, testCase.wantLimit)
			}
		})
	}
}
