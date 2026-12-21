package plugin

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"elohim/sdk"
	"elohim/sdk/internal/moduleprotocol"
)

// AC-3: a module started through go-plugin's handshake, in a process of its
// own, answers every method through the client as it does in process.
func TestClientCarriesEveryMethod(test *testing.T) {
	client, _, startError := startTestModule(test, "stub")
	if startError != nil {
		test.Fatal(startError)
	}
	testContext := test.Context()
	stub := &stubModule{}

	description, describeError := client.Describe(testContext)
	want, _ := stub.Describe(testContext) // the stub never fails
	if describeError != nil || !reflect.DeepEqual(description, want) {
		test.Errorf("Describe = %+v, %v; want %+v", description, describeError, want)
	}
	availability, detectError := client.Detect(testContext)
	if detectError != nil || availability != (sdk.Availability{Available: true, Reason: "found the stub"}) {
		test.Errorf("Detect = %+v, %v", availability, detectError)
	}
	if configureError := client.Configure(testContext, json.RawMessage(`{"note":"hello"}`)); configureError != nil {
		test.Errorf("Configure: %v", configureError)
	}
	samples, collectError := client.Collect(testContext)
	wantSamples, _ := stub.Collect(testContext) // the stub never fails
	if collectError != nil || len(samples) != 2 || !reflect.DeepEqual(samples[0], wantSamples[0]) ||
		samples[1].Name != "bare" || samples[1].Value != -2 || len(samples[1].Labels) != 0 {
		test.Errorf("Collect = %+v, %v; want %+v", samples, collectError, wantSamples)
	}
	output, executeError := client.Execute(testContext, "echo", json.RawMessage(`{"text":"hi"}`))
	if executeError != nil || string(output) != `{"text":"hi"}` {
		test.Errorf("Execute(echo) = %s, %v", output, executeError)
	}

	// Ended by the second event, or by the timeout if one doesn't come.
	eventsContext, stopEvents := context.WithTimeout(testContext, 10*time.Second)
	defer stopEvents()
	var events []sdk.Event
	eventsError := client.Events(eventsContext, func(event sdk.Event) {
		events = append(events, event)
		if len(events) == 2 {
			stopEvents()
		}
	})
	wantEvents := []sdk.Event{{Name: "tick", Summary: "the first"}, {Name: "tick", Summary: "the second"}}
	if eventsError != nil || !reflect.DeepEqual(events, wantEvents) {
		test.Errorf("Events = %v with %+v; want nil once its context ended, with %+v", eventsError, events, wantEvents)
	}
}

// AC-3 (settled: shape): each error the host tells apart arrives as the same
// error as in process, and anything else as the module's text, cut.
func TestClientCarriesErrors(test *testing.T) {
	client, _, startError := startTestModule(test, "stub")
	if startError != nil {
		test.Fatal(startError)
	}
	testContext := test.Context()

	_, unknownError := client.Execute(testContext, "nothing", json.RawMessage(`{}`))
	if !errors.Is(unknownError, sdk.ErrUnknownCapability) {
		test.Errorf("an unknown capability: %v, want sdk.ErrUnknownCapability", unknownError)
	}
	_, failError := client.Execute(testContext, "fail", json.RawMessage(`{}`))
	if failError == nil {
		test.Error("a module's own error came back as success")
	} else if text := failError.Error(); !strings.HasPrefix(text, "the module failed the module failed") || len(text) > maximumErrorTextSize ||
		errors.Is(failError, sdk.ErrUnknownCapability) {
		test.Errorf("a module's own error: %.100s (%d bytes), want its text, at most %d bytes", text, len(text), maximumErrorTextSize)
	}
	deadlineContext, cancel := context.WithTimeout(testContext, 200*time.Millisecond)
	defer cancel()
	if _, waitError := client.Execute(deadlineContext, "wait", json.RawMessage(`{}`)); !errors.Is(waitError, context.DeadlineExceeded) {
		test.Errorf("a call past its deadline: %v, want context.DeadlineExceeded", waitError)
	}
}

// AC-3 (settled: shape): payloads over the SDK's size limits get
// sdk.ErrTooLarge both ways, just over the limit (the fields' own checks)
// and far over it (gRPC's limit on a message).
func TestClientAppliesTheSizeLimits(test *testing.T) {
	client, _, startError := startTestModule(test, "stub")
	if startError != nil {
		test.Fatal(startError)
	}
	testContext := test.Context()
	for _, size := range []int{sdk.MaximumOutputSize + 1, 1 << 20} {
		if _, executeError := client.Execute(testContext, "oversized", json.RawMessage(strconv.Itoa(size))); !errors.Is(executeError, sdk.ErrTooLarge) {
			test.Errorf("an output of %d bytes: %v, want sdk.ErrTooLarge", size, executeError)
		}
	}
	if output, executeError := client.Execute(testContext, "oversized", json.RawMessage(strconv.Itoa(sdk.MaximumOutputSize))); executeError != nil || len(output) != sdk.MaximumOutputSize {
		test.Errorf("an output of exactly the limit: %d bytes, %v; want it accepted", len(output), executeError)
	}
	for _, size := range []int{sdk.MaximumConfigSize + 1, 1 << 20} {
		if configureError := client.Configure(testContext, jsonString(size)); !errors.Is(configureError, sdk.ErrTooLarge) {
			test.Errorf("a config of %d bytes: %v, want sdk.ErrTooLarge", size, configureError)
		}
		if _, executeError := client.Execute(testContext, "echo", jsonString(size)); !errors.Is(executeError, sdk.ErrTooLarge) {
			test.Errorf("an input of %d bytes: %v, want sdk.ErrTooLarge", size, executeError)
		}
	}
	if output, executeError := client.Execute(testContext, "echo", jsonString(sdk.MaximumInputSize)); executeError != nil || len(output) != sdk.MaximumInputSize {
		test.Errorf("an input of exactly the limit: %d bytes back, %v; want it accepted", len(output), executeError)
	}

	// An answer without a check of its own, which only gRPC's limit stops.
	oversized, _, oversizedError := startTestModule(test, "oversized")
	if oversizedError != nil {
		test.Fatal(oversizedError)
	}
	if _, describeError := oversized.Describe(testContext); !errors.Is(describeError, sdk.ErrTooLarge) {
		test.Errorf("a Describe answer of 1 MiB: %v, want sdk.ErrTooLarge", describeError)
	}
}

// jsonString returns a JSON string of size bytes in all.
func jsonString(size int) json.RawMessage {
	return must(json.Marshal(strings.Repeat("z", size-2)))
}

func must(encoded []byte, encodeError error) []byte {
	if encodeError != nil {
		panic(encodeError)
	}
	return encoded
}

// AC-3 (settled: shape): when the module's process exits, a call in flight
// and the event stream end with an error, not as if the module had finished.
func TestClientReportsAnExitedModule(test *testing.T) {
	client, _, startError := startTestModule(test, "stub")
	if startError != nil {
		test.Fatal(startError)
	}
	testContext := test.Context()
	streaming := make(chan struct{})
	eventsEnded := make(chan error, 1)
	go func() {
		eventsEnded <- client.Events(testContext, func(event sdk.Event) {
			if event.Summary == "the first" {
				close(streaming)
			}
		})
	}()
	select {
	case <-streaming:
	case <-time.After(10 * time.Second):
		test.Fatal("no event within 10s")
	}
	if _, exitError := client.Execute(testContext, "exit", json.RawMessage(`{}`)); exitError == nil {
		test.Error("the call that ended the process succeeded")
	}
	select {
	case eventsError := <-eventsEnded:
		if eventsError == nil {
			test.Error("Events returned nil after the process exited, want an error")
		}
	case <-time.After(10 * time.Second):
		test.Fatal("Events didn't return within 10s of the process exiting")
	}
}

// AC-3 (settled: versions): a module that speaks only protocol version 2 is
// refused with ErrVersionMismatch, naming both versions and the module, and
// none of its methods is called.
func TestStartRefusesAnotherProtocolVersion(test *testing.T) {
	_, moduleLog, startError := startTestModule(test, "version2")
	if !errors.Is(startError, ErrVersionMismatch) {
		test.Fatalf("Start = %v, want ErrVersionMismatch", startError)
	}
	for _, part := range []string{"Plugin version: 2", "Client versions: [1]", `"stub"`} {
		if !strings.Contains(startError.Error(), part) {
			test.Errorf("the error %q doesn't say %s", startError, part)
		}
	}
	// Start has killed the process, and so read all it wrote.
	if strings.Contains(moduleLog.String(), "called") {
		test.Errorf("a method of the module was called: %s", moduleLog)
	}
}

// AC-3: a program that doesn't answer with a handshake fails to start, and
// isn't taken for a version mismatch.
func TestStartRefusesAProgramWithoutAHandshake(test *testing.T) {
	_, _, startError := startTestModule(test, "notaplugin")
	if startError == nil || errors.Is(startError, ErrVersionMismatch) {
		test.Errorf("Start = %v, want an error that isn't ErrVersionMismatch", startError)
	}
}

// AC-3 (settled: the socket): the module listens on a Unix socket in a folder
// of its own inside the folder given, or loopback TCP on Windows, which Kill
// removes.
func TestModuleListensOnALocalSocket(test *testing.T) {
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	folder := socketFolder(test)
	client, startError := Start(test.Context(), Options{
		ModuleID: "stub", Program: executable, Arguments: []string{serveArgument, "stub"}, SocketFolder: folder, Logger: slog.New(slog.DiscardHandler),
	})
	if startError != nil {
		test.Fatal(startError)
	}
	address := client.pluginClient.ReattachConfig().Addr
	if runtime.GOOS == "windows" {
		if host, _, splitError := net.SplitHostPort(address.String()); address.Network() != "tcp" || splitError != nil || !net.ParseIP(host).IsLoopback() {
			test.Errorf("the module listens on %s %s, want loopback TCP", address.Network(), address)
		}
	} else if address.Network() != "unix" || filepath.Dir(filepath.Dir(address.String())) != folder {
		test.Errorf("the module listens on %s %s, want a Unix socket in a folder in %s", address.Network(), address, folder)
	}
	client.Kill()
	if entries, listError := os.ReadDir(folder); listError != nil || len(entries) != 0 {
		test.Errorf("after Kill the socket folder holds %v (%v), want nothing", entries, listError)
	}
}

// AC-3 (settled: the socket): with go-plugin's mutual TLS, a connection to
// the module's socket without the agent's certificate is refused, as is one
// without TLS, while the agent's own client works.
func TestModuleRefusesConnectionsWithoutTheAgentsCertificate(test *testing.T) {
	client, _, startError := startTestModule(test, "stub")
	if startError != nil {
		test.Fatal(startError)
	}
	address := client.pluginClient.ReattachConfig().Addr
	transports := map[string]credentials.TransportCredentials{
		//nolint:gosec // G402: the test checks the module's side only; it can't know the module's certificate.
		"TLS without a client certificate": credentials.NewTLS(&tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}),
		"no TLS":                           insecure.NewCredentials(),
	}
	for name, transport := range transports {
		connection, dialError := grpc.NewClient("passthrough:///module", grpc.WithTransportCredentials(transport),
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, address.Network(), address.String())
			}))
		if dialError != nil {
			test.Fatal(dialError)
		}
		callContext, cancel := context.WithTimeout(test.Context(), 5*time.Second)
		_, callError := moduleprotocol.NewModuleClient(connection).Describe(callContext, &moduleprotocol.DescribeRequest{})
		cancel()
		if status.Code(callError) != codes.Unavailable {
			test.Errorf("%s: Describe = %v, want the connection refused (Unavailable)", name, callError)
		}
		if closeError := connection.Close(); closeError != nil {
			test.Error(closeError)
		}
	}
	if _, describeError := client.Describe(test.Context()); describeError != nil {
		test.Errorf("the agent's client: %v", describeError)
	}
}

// AC-3 (settled: environment): the module's process gets none of the
// agent's environment, only go-plugin's variables.
func TestModuleGetsNoneOfTheAgentsEnvironment(test *testing.T) {
	test.Setenv("ELOHIM_AGENT_TOKEN", "a-value-the-module-must-not-see")
	client, _, startError := startTestModule(test, "stub")
	if startError != nil {
		test.Fatal(startError)
	}
	output, executeError := client.Execute(test.Context(), "environment", json.RawMessage(`{}`))
	if executeError != nil {
		test.Fatal(executeError)
	}
	var environment []string
	if parseError := json.Unmarshal(output, &environment); parseError != nil {
		test.Fatal(parseError)
	}
	for _, variable := range environment {
		name, _, _ := strings.Cut(variable, "=")
		// Go adds SYSTEMROOT on Windows, which a process can't start without.
		if name != CookieKey && !strings.HasPrefix(name, "PLUGIN_") && name != "SYSTEMROOT" {
			test.Errorf("the module's environment has %s", name)
		}
	}
}

// AC-3 (settled: logs): each line the module writes to its standard error is
// logged as a field, cut to 1 KiB, with the module's ID.
func TestModuleStandardErrorIsLogged(test *testing.T) {
	client, moduleLog, startError := startTestModule(test, "stub")
	if startError != nil {
		test.Fatal(startError)
	}
	if _, executeError := client.Execute(test.Context(), "log", json.RawMessage(`{}`)); executeError != nil {
		test.Fatal(executeError)
	}
	client.Kill() // which waits for the module's output to be read
	lines := make([]string, 0, 2)
	for _, entry := range strings.Split(strings.TrimSpace(moduleLog.String()), "\n") {
		var record struct {
			Message string `json:"msg"`
			Module  string
			Line    string
		}
		if parseError := json.Unmarshal([]byte(entry), &record); parseError != nil {
			test.Fatalf("log entry %q: %v", entry, parseError)
		}
		if record.Message != "module output" || record.Module != "stub" {
			test.Errorf("log entry %s, want module output of stub", entry)
		}
		lines = append(lines, record.Line)
	}
	if want := []string{"a line from the module", strings.Repeat("y", maximumLogLineSize)}; !reflect.DeepEqual(lines, want) {
		test.Errorf("logged lines %.200q, want the short line and 1 KiB of the long one", lines)
	}
}

// AC-3 (settled: shape): each error the protocol names maps to its code and
// back to the same error; any other becomes UNKNOWN and comes back as its
// text only.
func TestErrorsMapToFixedCodes(test *testing.T) {
	for _, want := range []error{context.DeadlineExceeded, context.Canceled, sdk.ErrTooLarge, sdk.ErrUnknownCapability} {
		if back := errorOf(statusOf(errors.Join(errors.New("wrapped"), want))); !errors.Is(back, want) {
			test.Errorf("%v came back as %v", want, back)
		}
	}
	other := errors.New("the service refused the key")
	back := errorOf(statusOf(other))
	if status.Code(statusOf(other)) != codes.Unknown || back.Error() != other.Error() || errors.Is(back, other) {
		test.Errorf("a module's own error came back as %v", back)
	}
	if errorOf(nil) != nil || statusOf(nil) != nil {
		test.Error("no error didn't stay no error")
	}
}

// AC-3 (review: the start): a cancelled ctx ends Start while it waits for a
// handshake that never comes, with the cancellation and the module's ID,
// and the process is gone.
func TestStartEndsWithItsContext(test *testing.T) {
	startContext, cancel := context.WithCancel(test.Context())
	defer cancel()
	moduleLog := &lockedBuffer{}
	// Cancelled once the process runs, as its first line shows, or after 20
	// seconds without it.
	var cancelledAt time.Time
	cancelled := make(chan struct{})
	go func() {
		defer close(cancelled)
		deadline := time.Now().Add(20 * time.Second)
		for !strings.Contains(moduleLog.String(), `"line":"process `) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		cancelledAt = time.Now()
		cancel()
	}()
	_, startError := startTestModuleWithLog(test, startContext, "silent", moduleLog)
	returnedAt := time.Now()
	<-cancelled
	if !errors.Is(startError, context.Canceled) || !strings.Contains(startError.Error(), `"stub"`) {
		test.Errorf("Start = %v, want the cancellation, naming the module", startError)
	}
	if elapsed := returnedAt.Sub(cancelledAt); elapsed > 10*time.Second {
		test.Errorf("Start returned %v after the cancellation, want at once", elapsed)
	}
	var processID int
	if _, scanError := fmt.Sscanf(logLines(test, moduleLog)[0], "process %d", &processID); scanError != nil {
		test.Fatalf("the module's process ID: %v; log %s", scanError, moduleLog)
	}
	// Signal(0) fails on Windows for a running process too, so there it
	// proves nothing; Start's own wait for the process to exit is all.
	if runtime.GOOS != "windows" {
		process, findError := os.FindProcess(processID)
		if findError == nil && process.Signal(syscall.Signal(0)) == nil {
			test.Errorf("process %d still runs", processID)
		}
	}
}

// logLines returns the lines a module's log holds, in order.
func logLines(test *testing.T, moduleLog *lockedBuffer) []string {
	test.Helper()
	entries := strings.Split(strings.TrimSpace(moduleLog.String()), "\n")
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		var record struct{ Line string }
		if parseError := json.Unmarshal([]byte(entry), &record); parseError != nil {
			test.Fatalf("log entry %q: %v", entry, parseError)
		}
		lines = append(lines, record.Line)
	}
	return lines
}

// AC-3 (review: status text): the agent advertises its header limit, and
// grpc-go enforces it: a status whose text is past the limit fails the call
// without the text reaching the caller. A peer that ignores the advertised
// limit is grpc-go's to refuse; this module, built on grpc-go, honours it.
func TestClientRefusesAnOversizedStatusText(test *testing.T) {
	client, _, startError := startTestModule(test, "hostile")
	if startError != nil {
		test.Fatal(startError)
	}
	_, executeError := client.Execute(test.Context(), "echo", json.RawMessage(`{}`))
	if executeError == nil || strings.Contains(executeError.Error(), "eeee") {
		test.Errorf("Execute = %.200v, want an error without the module's text", executeError)
	}
	if _, describeError := client.Describe(test.Context()); describeError != nil {
		test.Errorf("Describe after it: %v", describeError)
	}
}

// AC-3 (review: stdio): a module that writes more than a pipe holds to
// os.Stdout after Serve still answers: go-plugin's stdio stream drains it.
func TestModuleOutputAfterServeDoesNotBlock(test *testing.T) {
	client, _, startError := startTestModule(test, "stub")
	if startError != nil {
		test.Fatal(startError)
	}
	callContext, cancel := context.WithTimeout(test.Context(), 10*time.Second)
	defer cancel()
	if _, printError := client.Execute(callContext, "print", json.RawMessage(`{}`)); printError != nil {
		test.Errorf("a module that wrote 256 KiB to os.Stdout: %v, want its answer", printError)
	}
	if _, describeError := client.Describe(callContext); describeError != nil {
		test.Errorf("Describe after it: %v", describeError)
	}
}

// AC-3 (review: the broker): go-plugin's broker never runs on the agent's
// side, so a module that offers connections through it gets nothing kept for
// them there, and the calls still work.
func TestClientRefusesTheBroker(test *testing.T) {
	before := runtime.NumGoroutine()
	client, _, startError := startTestModule(test, "hostile")
	if startError != nil {
		test.Fatal(startError)
	}
	// Each connection go-plugin's broker takes in it keeps for 5 seconds.
	time.Sleep(2 * time.Second)
	if added := runtime.NumGoroutine() - before; added > 50 {
		test.Errorf("%d goroutines more with the module running, want only its connection's", added)
	}
	if _, describeError := client.Describe(test.Context()); describeError != nil {
		test.Errorf("Describe: %v", describeError)
	}
}

// AC-3 (review: mutual TLS): a module started with the magic cookie but
// without the agent's certificate refuses to serve, rather than serve
// without mutual TLS.
func TestServeRefusesToRunWithoutTheAgentsCertificate(test *testing.T) {
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	runContext, cancel := context.WithTimeout(test.Context(), 20*time.Second)
	defer cancel()
	//nolint:gosec // G204: the program is this test binary, run as a module (see TestMain).
	command := exec.CommandContext(runContext, executable, serveArgument, "stub")
	command.Env = []string{
		CookieKey + "=" + CookieValue, "PLUGIN_PROTOCOL_VERSIONS=1", "PLUGIN_MIN_PORT=10000", "PLUGIN_MAX_PORT=25000",
		"PLUGIN_UNIX_SOCKET_DIR=" + socketFolder(test),
	}
	standardError := &bytes.Buffer{}
	command.Stderr = standardError
	output, runError := command.Output()
	var exitError *exec.ExitError
	if !errors.As(runError, &exitError) || exitError.ExitCode() != 1 || len(output) != 0 || !strings.Contains(standardError.String(), "mutual TLS") {
		test.Errorf("the module ended with %v, standard output %q, standard error %q; want exit code 1, no handshake and why", runError, output, standardError)
	}
}

// AC-3 (review: logs): past 20 lines at once the module's lines are
// dropped, 5 a second come through again, and the count dropped is logged
// before the next line.
func TestModuleStandardErrorIsRateLimited(test *testing.T) {
	moduleLog := &lockedBuffer{}
	current := time.Unix(1_000_000, 0)
	log := newStandardErrorLog(slog.New(slog.NewJSONHandler(moduleLog, nil)), "stub", func() time.Time { return current })
	write := func(count int) {
		for range count {
			if _, writeError := log.Write([]byte("a line\n")); writeError != nil {
				test.Fatal(writeError)
			}
		}
	}
	write(30)
	if logged := strings.Count(moduleLog.String(), `"msg":"module output"`); logged != logLineBurst {
		test.Errorf("30 lines at once: %d logged, want %d", logged, logLineBurst)
	}
	current = current.Add(time.Second)
	write(6)
	if logged := strings.Count(moduleLog.String(), `"msg":"module output"`); logged != logLineBurst+logLinesPerSecond {
		test.Errorf("6 more a second later: %d logged in all, want %d", logged, logLineBurst+logLinesPerSecond)
	}
	if !strings.Contains(moduleLog.String(), `"droppedLines":10`) {
		test.Errorf("no count of the 10 lines dropped: %s", moduleLog)
	}
}

// AC-3 (review: start): Start makes no call to the module, and after Kill
// the process has exited.
func TestStartCallsNothingAndKillEndsTheProcess(test *testing.T) {
	client, moduleLog, startError := startTestModule(test, "reporting")
	if startError != nil {
		test.Fatal(startError)
	}
	client.Kill()
	if strings.Contains(moduleLog.String(), "called") {
		test.Errorf("Start called the module: %s", moduleLog)
	}
	if client.Command().ProcessState == nil {
		test.Error("after Kill the process hasn't exited")
	}
}

// AC-3 (review: empty answers): an answer with empty lists comes through
// with them nil, as in process.
func TestClientKeepsEmptyAnswersNil(test *testing.T) {
	client, _, startError := startTestModule(test, "empty")
	if startError != nil {
		test.Fatal(startError)
	}
	stub := &stubModule{empty: true}
	description, describeError := client.Describe(test.Context())
	want, _ := stub.Describe(test.Context()) // the stub never fails
	if describeError != nil || !reflect.DeepEqual(description, want) {
		test.Errorf("Describe = %#v, %v; want %#v", description, describeError, want)
	}
	if samples, collectError := client.Collect(test.Context()); collectError != nil || samples != nil {
		test.Errorf("Collect = %#v, %v; want nil", samples, collectError)
	}
}

// AC-5 (settled: kill and restart): a process that couldn't be started is
// told apart from a failed handshake, so the self-test can name the stage:
// no such program, or no socket folder or one Start can't use, wraps
// ErrProcessNotStarted; a program that started but didn't answer with a
// handshake doesn't.
func TestStartTellsAProcessNotStartedFromAFailedHandshake(test *testing.T) {
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	start := func(program, folder string, arguments ...string) error {
		client, startError := Start(test.Context(), Options{
			ModuleID: "stub", Program: program, Arguments: arguments, SocketFolder: folder,
			Logger: slog.New(slog.DiscardHandler),
		})
		if startError == nil {
			client.Kill()
		}
		return startError
	}
	missingProgram := filepath.Join(test.TempDir(), "no-such-program")
	if startError := start(missingProgram, socketFolder(test)); !errors.Is(startError, ErrProcessNotStarted) {
		test.Errorf("a missing program: Start = %v, want ErrProcessNotStarted", startError)
	}
	missingFolder := filepath.Join(socketFolder(test), "missing")
	if startError := start(executable, missingFolder, serveArgument, "stub"); !errors.Is(startError, ErrProcessNotStarted) {
		test.Errorf("a missing socket folder: Start = %v, want ErrProcessNotStarted", startError)
	}
	if startError := start(executable, "", serveArgument, "stub"); !errors.Is(startError, ErrProcessNotStarted) {
		test.Errorf("no socket folder: Start = %v, want ErrProcessNotStarted", startError)
	}
	if startError := start(executable, socketFolder(test), serveArgument, "notaplugin"); startError == nil || errors.Is(startError, ErrProcessNotStarted) {
		test.Errorf("no handshake: Start = %v, want an error that isn't ErrProcessNotStarted", startError)
	}
}

// AC-5 (settled: kill and restart, exited): Exited is closed once the
// module's process has ended by itself, and not before.
func TestExitedIsClosedWhenTheProcessEnds(test *testing.T) {
	client, _, startError := startTestModule(test, "stub")
	if startError != nil {
		test.Fatal(startError)
	}
	select {
	case <-client.Exited():
		test.Fatal("Exited is closed while the module runs")
	default:
	}
	if _, exitError := client.Execute(test.Context(), "exit", json.RawMessage(`{}`)); exitError == nil {
		test.Error("the call that ended the process succeeded")
	}
	select {
	case <-client.Exited():
	case <-time.After(10 * time.Second):
		test.Fatal("Exited isn't closed 10s after the process exited")
	}
}

// AC-5 (settled: kill is go-plugin's Kill): a module that never answers
// go-plugin's request to stop doesn't hold Kill: its process is ended after
// killTimeout.
func TestKillEndsAModuleThatDoesNotAnswer(test *testing.T) {
	client, _, startError := startTestModule(test, "deaf")
	if startError != nil {
		test.Fatal(startError)
	}
	killed := make(chan struct{})
	go func() {
		defer close(killed)
		client.Kill()
	}()
	select {
	case <-killed:
	case <-time.After(killTimeout + 10*time.Second):
		test.Fatalf("Kill hasn't returned %s after its timeout", 10*time.Second)
	}
	if client.Command().ProcessState == nil {
		test.Error("after Kill the process hasn't exited")
	}
}

// AC-5 (review: a bounded Kill): a child the module started, which holds the
// module's standard output and standard error open, holds up neither Exited,
// when the module exits by itself, nor Kill.
func TestAChildOfTheModuleHoldsUpNothing(test *testing.T) {
	beforeKill := map[string]func(test *testing.T, client *Client){
		"the module exits": func(test *testing.T, client *Client) {
			// The process ends in the call, which fails.
			_, _ = client.Execute(test.Context(), "exit", json.RawMessage(`{}`))
			select {
			case <-client.Exited():
			case <-time.After(10 * time.Second):
				test.Error("Exited isn't closed 10s after the module exited")
			}
		},
		"the module is killed": func(*testing.T, *Client) {},
	}
	for name, prepare := range beforeKill {
		test.Run(name, func(test *testing.T) {
			// Start directly: startTestModule's cleanup would call Kill, and
			// hang with it.
			executable, executableError := os.Executable()
			if executableError != nil {
				test.Fatal(executableError)
			}
			moduleLog := &lockedBuffer{}
			client, startError := Start(test.Context(), Options{
				ModuleID: "stub", Program: executable, Arguments: []string{serveArgument, "parent"},
				SocketFolder: socketFolder(test), Logger: slog.New(slog.NewJSONHandler(moduleLog, nil)),
			})
			if startError != nil {
				test.Fatal(startError)
			}
			endTestChild(test, moduleLog)
			prepare(test, client)
			killed := make(chan struct{})
			go func() {
				defer close(killed)
				client.Kill()
			}()
			select {
			case <-killed:
			case <-time.After(killTimeout + outputGrace + 5*time.Second):
				test.Fatal("Kill hasn't returned while the module's child runs")
			}
			select {
			case <-client.Exited():
			default:
				test.Error("after Kill, Exited isn't closed")
			}
		})
	}
}

// endTestChild ends the child of a "parent" module as the test ends, by the
// process ID the module wrote to moduleLog.
func endTestChild(test *testing.T, moduleLog *lockedBuffer) {
	test.Helper()
	for deadline := time.Now().Add(10 * time.Second); moduleLog.String() == ""; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			test.Fatal("the module wrote no process ID in 10s")
		}
	}
	var processID int
	if _, scanError := fmt.Sscanf(logLines(test, moduleLog)[0], "process %d", &processID); scanError != nil {
		test.Fatalf("the child's process ID: %v; log %s", scanError, moduleLog)
	}
	child, findError := os.FindProcess(processID)
	if findError != nil {
		test.Fatal(findError)
	}
	test.Cleanup(func() {
		if killError := child.Kill(); killError != nil {
			test.Errorf("ending the module's child, process %d: %v", processID, killError)
		}
	})
}
