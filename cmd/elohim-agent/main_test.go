package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"elohim/internal/agent"
	"elohim/internal/shared/loopbacktest"
	"elohim/sdk"
	"elohim/sdk/plugin"
)

// runMainVariable makes the test binary run the agent's main instead of the
// tests, so the tests can start the real agent process and signal it.
const runMainVariable = "ELOHIM_AGENT_TEST_RUN_MAIN"

const testPin = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestMain(testMain *testing.M) {
	// A module process gets no environment from the agent, so its command
	// line says what to run: the module command, with the test's modules.
	if len(os.Args) > 1 && os.Args[1] == moduleCommand {
		os.Exit(run(context.Background(), os.Args[1:], os.Getenv, os.Stdout, os.Stderr, testModules))
	}
	if os.Getenv(runMainVariable) == "1" {
		// The test binary's own flags aren't the agent's: the command line
		// comes from a variable.
		os.Args = append([]string{"elohim-agent"}, strings.Fields(os.Getenv("ELOHIM_AGENT_TEST_ARGUMENTS"))...)
		main()
		return
	}
	os.Exit(testMain.Run())
}

// testModules returns the built-in modules of the agent under test: the real
// ones, and a stub.
func testModules(stateDirectory string) map[string]sdk.Constructor {
	modules := builtInModules(stateDirectory)
	modules["stub"] = func() sdk.Module { return stubModule{} }
	return modules
}

// stubModule is a built-in module for the tests, which only describes itself.
type stubModule struct{}

func (stubModule) Describe(context.Context) (sdk.Description, error) {
	return sdk.Description{ID: "stub", Title: "Stub", Version: "1.0.0", ConfigSchema: json.RawMessage(`{"type":"object"}`)}, nil
}

func (stubModule) Detect(context.Context) (sdk.Availability, error) {
	return sdk.Availability{Available: true}, nil
}

func (stubModule) Configure(context.Context, json.RawMessage) error { return nil }

func (stubModule) Collect(context.Context) ([]sdk.Sample, error) { return nil, nil }

func (stubModule) Execute(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	return nil, sdk.ErrUnknownCapability
}

func (stubModule) Events(ctx context.Context, _ func(sdk.Event)) error {
	<-ctx.Done()
	return nil
}

// testToken returns a token's text that no real hub issued: a fixed pattern
// rather than a secret.
func testToken() string {
	return hex.EncodeToString(bytes.Repeat([]byte{0xa5, 0x3c}, 16))
}

type commandResult struct {
	exitCode       int
	standardOutput string
	standardError  string
}

// runCommand runs the agent's command line in-process with variables as its
// environment.
func runCommand(variables map[string]string, arguments ...string) commandResult {
	standardOutput := &bytes.Buffer{}
	standardError := &bytes.Buffer{}
	exitCode := run(context.Background(), arguments, func(name string) string { return variables[name] }, standardOutput, standardError, testModules)
	return commandResult{exitCode: exitCode, standardOutput: standardOutput.String(), standardError: standardError.String()}
}

// AC-8, AC-9 (settled: settings): a bare or unknown command prints usage
// and exits non-zero, without doing anything.
func TestBareOrUnknownCommandPrintsUsage(test *testing.T) {
	for _, arguments := range [][]string{nil, {"start"}, {"--state-dir", "state"}, {"-help"}} {
		result := runCommand(nil, arguments...)
		if result.exitCode == 0 {
			test.Errorf("%v: exit code 0, want non-zero", arguments)
		}
		if !strings.Contains(result.standardError, "elohim-agent enroll") || !strings.Contains(result.standardError, "elohim-agent run") {
			test.Errorf("%v: standard error %q, want the usage of both commands", arguments, result.standardError)
		}
		if result.standardOutput != "" {
			test.Errorf("%v: standard output %q, want nothing", arguments, result.standardOutput)
		}
	}
}

// AC-9 of m1/agent-update (settled: the helper): the command of an update's
// helper exists, but isn't in the usage text. Without its arguments it fails
// before it looks for Docker.
func TestHelperCommandIsNotInTheUsage(test *testing.T) {
	result := runCommand(nil, "replace-container")
	if result.exitCode != 25 || !strings.Contains(result.standardOutput, "only for the agent itself") {
		test.Errorf("without arguments: exit code %d, standard output %q; want 25 and whom it is for", result.exitCode, result.standardOutput)
	}
	if bare := runCommand(nil); strings.Contains(bare.standardError, "replace-container") {
		test.Errorf("the usage text has the helper's command: %s", bare.standardError)
	}
}

// m1/module-sdk AC-3: "elohim-agent module <id>" serves a built-in module
// in plugin mode: the real process, through go-plugin's handshake on its
// socket, answers the agent's calls.
func TestModuleCommandServesABuiltInModule(test *testing.T) {
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	// Not test.TempDir, whose long path could make the socket's too long.
	socketFolder, folderError := os.MkdirTemp("", "module-test")
	if folderError != nil {
		test.Fatal(folderError)
	}
	test.Cleanup(func() {
		if removeError := os.RemoveAll(socketFolder); removeError != nil {
			test.Error(removeError)
		}
	})
	client, startError := plugin.Start(test.Context(), plugin.Options{
		ModuleID: "stub", Program: executable, Arguments: []string{"module", "stub"},
		SocketFolder: socketFolder, Logger: slog.New(slog.DiscardHandler),
	})
	if startError != nil {
		test.Fatal(startError)
	}
	description, describeError := client.Describe(test.Context())
	client.Kill()
	if describeError != nil || description.ID != "stub" || description.Version != "1.0.0" {
		test.Errorf("Describe = %+v, %v; want the stub module's answer", description, describeError)
	}
}

// m1/module-sdk AC-3 (settled: the command): the module command without a
// built-in module's ID exits 2 and says why on standard error, leaving
// standard output to the handshake; it isn't in the usage text.
func TestModuleCommandRefusesAnUnknownModule(test *testing.T) {
	for _, arguments := range [][]string{{"module", "nothing"}, {"module"}, {"module", "stub", "extra"}} {
		result := runCommand(nil, arguments...)
		if result.exitCode != 2 || result.standardOutput != "" || !strings.Contains(result.standardError, `"level":"ERROR"`) {
			test.Errorf("%v: exit code %d, standard output %q, standard error %q; want 2, nothing and an error log line", arguments, result.exitCode, result.standardOutput, result.standardError)
		}
	}
	if bare := runCommand(nil); strings.Contains(bare.standardError, "module") {
		test.Errorf("the usage text has the module command: %s", bare.standardError)
	}
}

// AC-8: "elohim-agent enroll" stores the enrollment in the state folder
// with mode 0600, taking the token from the flag or from
// ELOHIM_AGENT_TOKEN, and logs JSON to standard output without the token.
func TestEnrollCommandStoresTheEnrollment(test *testing.T) {
	cases := map[string]struct {
		variables func(stateDirectory string) map[string]string
		arguments func(stateDirectory string) []string
	}{
		"flags": {
			variables: func(string) map[string]string { return nil },
			arguments: func(stateDirectory string) []string {
				return []string{"enroll", "--state-dir", stateDirectory, "--hub-pin", testPin, "--token", testToken()}
			},
		},
		"variables": {
			variables: func(stateDirectory string) map[string]string {
				return map[string]string{"ELOHIM_AGENT_STATE_DIR": stateDirectory, "ELOHIM_AGENT_HUB_PIN": testPin, "ELOHIM_AGENT_TOKEN": testToken()}
			},
			arguments: func(string) []string { return []string{"enroll"} },
		},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			stateDirectory := unenrolledStateDirectory(test)
			result := runCommand(testCase.variables(stateDirectory), testCase.arguments(stateDirectory)...)
			if result.exitCode != 0 {
				test.Fatalf("exit code %d; standard output %s, standard error %s", result.exitCode, result.standardOutput, result.standardError)
			}
			entries, listError := os.ReadDir(stateDirectory)
			if listError != nil {
				test.Fatal(listError)
			}
			if len(entries) != 1 {
				test.Fatalf("the state folder holds %v, want one state file", entries)
			}
			details, inspectError := entries[0].Info()
			if inspectError != nil {
				test.Fatal(inspectError)
			}
			wantMode := fs.FileMode(0o600)
			if runtime.GOOS == "windows" {
				// Windows has no modes: Go makes up this one for a file that isn't read-only.
				wantMode = 0o666
			}
			if details.Mode().Perm() != wantMode {
				test.Errorf("the state file has mode %04o, want %04o", details.Mode().Perm(), wantMode)
			}
			if !strings.Contains(result.standardOutput, `"msg":"enrollment stored`) || !strings.Contains(result.standardOutput, `"level":"INFO"`) {
				test.Errorf("standard output %q, want a JSON log line about the stored enrollment", result.standardOutput)
			}
			if strings.Contains(result.standardOutput+result.standardError, testToken()) {
				test.Error("the output contains the token")
			}
		})
	}
}

// unenrolledStateDirectory returns the path of a state folder before the first
// enrollment: a missing one, except on Windows, where only the installer may
// create it.
func unenrolledStateDirectory(test *testing.T) string {
	test.Helper()
	stateDirectory := filepath.Join(test.TempDir(), "state")
	if runtime.GOOS == "windows" {
		if createError := os.Mkdir(stateDirectory, 0o700); createError != nil {
			test.Fatal(createError)
		}
	}
	return stateDirectory
}

// AC-8: "elohim-agent enroll" with an invalid pin or token exits non-zero,
// stores nothing and never repeats the token.
func TestEnrollCommandRefusesInvalidFormats(test *testing.T) {
	invalidToken := strings.ToUpper(testToken())
	cases := map[string][]string{
		"invalid pin":   {"--hub-pin", "sha256:abc", "--token", testToken()},
		"invalid token": {"--hub-pin", testPin, "--token", invalidToken},
	}
	for name, settings := range cases {
		test.Run(name, func(test *testing.T) {
			stateDirectory := filepath.Join(test.TempDir(), "state")
			result := runCommand(nil, append([]string{"enroll", "--state-dir", stateDirectory}, settings...)...)
			if result.exitCode == 0 {
				test.Error("exit code 0, want non-zero")
			}
			if _, inspectError := os.Stat(stateDirectory); !errors.Is(inspectError, os.ErrNotExist) {
				test.Errorf("the state folder was created (stat error: %v)", inspectError)
			}
			output := result.standardOutput + result.standardError
			if strings.Contains(output, invalidToken) || strings.Contains(output, testToken()) {
				test.Errorf("the output contains the token: %s", output)
			}
			if !strings.Contains(result.standardOutput, `"msg":"invalid configuration"`) {
				test.Errorf("standard output %q, want an error log line", result.standardOutput)
			}
		})
	}
}

// AC-9: "elohim-agent run" exits with an error if the state folder holds
// neither a certificate nor a pending enrollment.
func TestRunCommandFailsWithoutAnEnrollment(test *testing.T) {
	result := runCommand(nil, "run", "--state-dir", test.TempDir(), "--listen", "127.0.0.1:0")
	if result.exitCode == 0 {
		test.Error("exit code 0, want non-zero")
	}
	if !strings.Contains(result.standardOutput, "no enrollment found") || !strings.Contains(result.standardOutput, `"level":"ERROR"`) {
		test.Errorf("standard output %q, want an error log line saying there is no enrollment", result.standardOutput)
	}
}

// m1/install-bundles AC-5: "elohim-agent run" with only one of the two
// variables, or a malformed one, exits with an error that quotes neither, and
// leaves the state folder alone.
func TestRunCommandRefusesIncompleteOrMalformedVariables(test *testing.T) {
	malformedToken := testToken() + "0"
	cases := map[string]map[string]string{
		"pin only":        {"ELOHIM_AGENT_HUB_PIN": testPin},
		"token only":      {"ELOHIM_AGENT_TOKEN": testToken()},
		"malformed token": {"ELOHIM_AGENT_HUB_PIN": testPin, "ELOHIM_AGENT_TOKEN": malformedToken},
		"swapped":         {"ELOHIM_AGENT_HUB_PIN": testToken(), "ELOHIM_AGENT_TOKEN": testPin},
	}
	for name, variables := range cases {
		test.Run(name, func(test *testing.T) {
			stateDirectory := filepath.Join(test.TempDir(), "state")
			result := runCommand(variables, "run", "--state-dir", stateDirectory, "--listen", "127.0.0.1:0")
			if result.exitCode != 1 || !strings.Contains(result.standardOutput, `"msg":"invalid configuration"`) {
				test.Errorf("exit code %d, standard output %q; want 1 and an invalid configuration", result.exitCode, result.standardOutput)
			}
			output := result.standardOutput + result.standardError
			if strings.Contains(output, testToken()) || strings.Contains(output, testPin) {
				test.Errorf("the output quotes a value: %s", output)
			}
			if _, inspectError := os.Stat(stateDirectory); !errors.Is(inspectError, os.ErrNotExist) {
				test.Errorf("the state folder was created (stat error: %v)", inspectError)
			}
		})
	}
}

// m1/install-bundles (settled: enroll with the token already used): pasting
// the same bundle twice runs "elohim-agent enroll" twice with one token. The
// second says that nothing changes and succeeds.
func TestEnrollCommandTwiceWithOneToken(test *testing.T) {
	arguments := []string{"enroll", "--state-dir", unenrolledStateDirectory(test), "--hub-pin", testPin, "--token", testToken()}
	for _, wantMessage := range []string{`"msg":"enrollment stored`, `"msg":"nothing to enroll`} {
		result := runCommand(nil, arguments...)
		if result.exitCode != 0 || !strings.Contains(result.standardOutput, wantMessage) {
			test.Errorf("exit code %d, standard output %q; want 0 and %s", result.exitCode, result.standardOutput, wantMessage)
		}
	}
}

// m1/agent-update AC-6, AC-7 (settled: exit code 10): an agent that an update
// replaced exits with 10 and logs that it restarts for it. If a stop was
// requested at the same moment, it's a stop. What isn't an update keeps its
// exit code.
func TestExitCodeAfterAnUpdate(test *testing.T) {
	stoppedContext, stop := context.WithCancel(context.Background())
	stop()
	for name, testCase := range map[string]struct {
		runContext   context.Context
		runError     error
		wantExitCode int
		wantLog      string
	}{
		"an update":              {context.Background(), agent.ErrReplaced, 10, "restarting for an update"},
		"an update and a stop":   {stoppedContext, agent.ErrReplaced, 0, "agent stopped"},
		"a stop":                 {stoppedContext, nil, 0, "agent stopped"},
		"an error":               {context.Background(), errors.New("the port is in use"), 1, "the port is in use"},
		"an error while stopped": {stoppedContext, errors.New("the port is in use"), 1, "the port is in use"},
	} {
		logOutput := &bytes.Buffer{}
		exitCode := exitCodeOf(testCase.runContext, testCase.runError, slog.New(newJSONHandler(logOutput)))
		if exitCode != testCase.wantExitCode || !strings.Contains(logOutput.String(), testCase.wantLog) {
			test.Errorf("%s: exit code %d, log %s; want %d and %q", name, exitCode, logOutput, testCase.wantExitCode, testCase.wantLog)
		}
	}
}

// freeLoopbackAddress returns an address for a child process that must be told its
// port up front. It stays free for the processes of this test, also between two.
func freeLoopbackAddress(test *testing.T) string {
	test.Helper()
	return loopbacktest.ReserveAddress(test, "127.0.0.1")
}

// AC-9, and AC-5 and AC-6 of m1/install-bundles: the real agent process,
// enrolled through "elohim-agent enroll" or by itself from its variables,
// listens on ELOHIM_AGENT_LISTEN and, on SIGTERM or SIGINT, stops and exits
// 0.
func TestRunCommandListensAndStopsOnSignals(test *testing.T) {
	if runtime.GOOS == "windows" {
		test.Skip("Windows has no SIGTERM or SIGINT to send to a process; TestServiceRunsTheRealAgent stops the agent as its services do")
	}
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	cases := map[string]struct {
		stopSignal    syscall.Signal
		enrollsItself bool
	}{
		"SIGTERM": {stopSignal: syscall.SIGTERM}, "SIGINT": {stopSignal: syscall.SIGINT},
		"SIGTERM after enrolling itself": {stopSignal: syscall.SIGTERM, enrollsItself: true},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			stateDirectory := filepath.Join(test.TempDir(), "state")
			if !testCase.enrollsItself {
				enrolled := runCommand(nil, "enroll", "--state-dir", stateDirectory, "--hub-pin", testPin, "--token", testToken())
				if enrolled.exitCode != 0 {
					test.Fatalf("enroll: exit code %d: %s", enrolled.exitCode, enrolled.standardOutput)
				}
			}
			address := freeLoopbackAddress(test)

			//nolint:gosec // G204: the "variable" is this test binary, re-run as the agent (see TestMain).
			command := exec.CommandContext(context.Background(), executable)
			command.Env = []string{
				runMainVariable + "=1", "ELOHIM_AGENT_TEST_ARGUMENTS=run",
				"ELOHIM_AGENT_STATE_DIR=" + stateDirectory, "ELOHIM_AGENT_LISTEN=" + address,
				// An empty one, so that no metrics are read from the machine the tests run on.
				"ELOHIM_AGENT_HOST_ROOT=" + test.TempDir(),
			}
			if testCase.enrollsItself {
				command.Env = append(command.Env, "ELOHIM_AGENT_HUB_PIN="+testPin, "ELOHIM_AGENT_TOKEN="+testToken())
			}
			standardOutput := &bytes.Buffer{}
			command.Stdout = standardOutput
			if startError := command.Start(); startError != nil {
				test.Fatal(startError)
			}
			exited := make(chan error, 1)
			go func() { exited <- command.Wait() }()
			stopped := false
			test.Cleanup(func() {
				if !stopped {
					// The test has already failed; this only stops a leaked process.
					killError := command.Process.Kill()
					test.Logf("stopped the agent process left running (kill: %v, exit: %v)", killError, <-exited)
				}
			})

			listening, processEnded := waitUntilListening(test, address, exited)
			if !listening {
				stopped = processEnded
				test.Fatalf("the agent exited before listening, or didn't listen within 20s; standard output:\n%s", standardOutput)
			}
			if signalError := command.Process.Signal(testCase.stopSignal); signalError != nil {
				test.Fatal(signalError)
			}
			select {
			case waitError := <-exited:
				stopped = true
				if waitError != nil {
					test.Errorf("the agent exited with %v, want exit code 0; standard output:\n%s", waitError, standardOutput)
				}
			case <-time.After(20 * time.Second):
				test.Fatal("the agent didn't exit within 20s of the signal")
			}
			for _, message := range []string{`"msg":"agent listening for the hub"`, `"msg":"agent stopped"`} {
				if !strings.Contains(standardOutput.String(), message) {
					test.Errorf("no %s log line; standard output:\n%s", message, standardOutput)
				}
			}
		})
	}
}

// waitUntilListening reports whether something accepts TCP connections at
// address within 20 seconds, and whether it gave up because the process
// ended (its exit then having been read from exited).
func waitUntilListening(test *testing.T, address string, exited <-chan error) (listening, processEnded bool) {
	test.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		connection, dialError := (&net.Dialer{}).DialContext(context.Background(), "tcp", address)
		if dialError == nil {
			// Only the connect mattered; the agent may already have closed it.
			_ = connection.Close()
			return true, false
		}
		select {
		case waitError := <-exited:
			test.Logf("the agent exited before listening: %v", waitError)
			return false, true
		case <-time.After(20 * time.Millisecond):
		}
	}
	return false, false
}
