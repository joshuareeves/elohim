package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests for spec m1/install-bundles, AC-6: the Windows service's logic, with
// the test as the service manager.

// testTimeout bounds every wait in these tests.
const testTimeout = 20 * time.Second

// interrogateControl asks a service for its state (winsvc.h). The service
// manager may send it at any time.
const interrogateControl uint32 = 4

// The statuses the service may report, as the service manager receives them.
var (
	startPendingStatus = serviceStatus{state: 2, acceptedControls: 0, waitHintMilliseconds: 10_000}
	runningStatus      = serviceStatus{state: 4, acceptedControls: 1 + 4}
	stopPendingStatus  = serviceStatus{state: 3, acceptedControls: 0, waitHintMilliseconds: 10_000}
)

// testRequest is a service manager's request, as svc.ChangeRequest is on
// Windows.
type testRequest struct{ control uint32 }

// testService is runService running under a test's service manager.
type testService struct {
	requests chan testRequest
	statuses chan serviceStatus
	// returnedCodes gets runService's result, after which Windows is told the
	// service has stopped.
	returnedCodes chan int
	// processCodes gets the exit code when the service ends the process instead.
	processCodes chan int
}

// startService runs runService with runAgent as the agent.
func startService(runAgent func(ctx context.Context, notifyListening func()) int) testService {
	service := testService{
		requests: make(chan testRequest), statuses: make(chan serviceStatus), returnedCodes: make(chan int, 1), processCodes: make(chan int, 1),
	}
	go func() {
		service.returnedCodes <- runService(service.requests,
			func(request testRequest) uint32 { return request.control },
			func(status serviceStatus) { service.statuses <- status },
			func(exitCode int) {
				service.processCodes <- exitCode
				// Like os.Exit, this doesn't return.
				runtime.Goexit()
			}, runAgent)
	}()
	return service
}

// receive returns the next value of values, or fails the test if none comes.
func receive[TValue any](test *testing.T, what string, values <-chan TValue) TValue {
	test.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(testTimeout):
		test.Fatalf("no %s within %v", what, testTimeout)
		panic("unreachable")
	}
}

// wantStatus fails the test unless want is what the service reports next.
func (service testService) wantStatus(test *testing.T, want serviceStatus) {
	test.Helper()
	if status := receive(test, "status", service.statuses); status != want {
		test.Fatalf("reported %+v, want %+v", status, want)
	}
}

// request sends a control the way Windows does: it waits until the service
// has received it.
func (service testService) request(test *testing.T, control uint32) {
	test.Helper()
	select {
	case service.requests <- testRequest{control: control}:
	case <-time.After(testTimeout):
		test.Fatalf("the service didn't receive control %d within %v", control, testTimeout)
	}
}

// wantStopped fails the test unless the service ends with exitCode in the
// way that has Windows told it stopped.
func (service testService) wantStopped(test *testing.T, exitCode int) {
	test.Helper()
	select {
	case returnedCode := <-service.returnedCodes:
		if returnedCode != exitCode {
			test.Errorf("stopped with exit code %d, want %d", returnedCode, exitCode)
		}
	case processCode := <-service.processCodes:
		test.Errorf("the process was ended with exit code %d, which Windows counts as a failure", processCode)
	case <-time.After(testTimeout):
		test.Fatal("the service didn't stop")
	}
}

// wantFailed fails the test unless the service ends the process with
// exitCode, without having returned: returning has Windows told it stopped,
// and it wouldn't be restarted.
func (service testService) wantFailed(test *testing.T, exitCode int) {
	test.Helper()
	select {
	case returnedCode := <-service.returnedCodes:
		test.Errorf("stopped with exit code %d, want the process ended without reporting it", returnedCode)
	case processCode := <-service.processCodes:
		if processCode != exitCode {
			test.Errorf("the process was ended with exit code %d, want %d", processCode, exitCode)
		}
	case <-time.After(testTimeout):
		test.Fatal("the service didn't end")
	}
}

// AC-6: a service is start pending before the agent does anything, running
// once it listens, and stop pending from a stop or a system shutdown until
// the agent has finished; then it has stopped. Other requests, at any time,
// are received and change nothing.
func TestServiceRunsTheAgentUntilAskedToStop(test *testing.T) {
	for name, control := range map[string]uint32{"stop": 1, "shutdown": 5} {
		test.Run(name, func(test *testing.T) {
			agentStart, agentStop := make(chan struct{}), make(chan struct{})
			listenSignal, finishSignal := make(chan struct{}), make(chan struct{})
			service := startService(func(ctx context.Context, notifyListening func()) int {
				close(agentStart)
				<-listenSignal
				notifyListening()
				<-ctx.Done()
				close(agentStop)
				<-finishSignal
				return 0
			})

			select {
			case <-agentStart:
				test.Error("the agent started before the service reported that it starts")
			case status := <-service.statuses:
				if status != startPendingStatus {
					test.Errorf("reported %+v first, want %+v", status, startPendingStatus)
				}
			}
			receive(test, "start of the agent", agentStart)
			service.request(test, interrogateControl)
			close(listenSignal)
			service.wantStatus(test, runningStatus)
			service.request(test, interrogateControl)

			service.request(test, control)
			service.wantStatus(test, stopPendingStatus)
			receive(test, "stop of the agent", agentStop)
			service.request(test, interrogateControl)
			service.request(test, control)
			select {
			case returnedCode := <-service.returnedCodes:
				test.Errorf("stopped with exit code %d before the agent had finished", returnedCode)
			default:
			}
			close(finishSignal)
			service.wantStopped(test, 0)
		})
	}
}

// AC-6 (settled: any other end): an agent that ends by itself, before or
// after it was running, ends the process with its exit code, never 0, and
// nobody is told that the service stopped. An exit code of its own is kept,
// such as the one after an update (m1/agent-update AC-7).
func TestServiceEndsTheProcessWhenTheAgentEndsByItself(test *testing.T) {
	for agentExitCode, wantExitCode := range map[int]int{0: 1, 1: 1, replacedExitCode: 10} {
		beforeRunning := startService(func(context.Context, func()) int { return agentExitCode })
		beforeRunning.wantStatus(test, startPendingStatus)
		beforeRunning.wantFailed(test, wantExitCode)

		endSignal := make(chan struct{})
		afterRunning := startService(func(_ context.Context, notifyListening func()) int {
			notifyListening()
			<-endSignal
			return agentExitCode
		})
		afterRunning.wantStatus(test, startPendingStatus)
		afterRunning.wantStatus(test, runningStatus)
		close(endSignal)
		afterRunning.wantFailed(test, wantExitCode)
	}
}

// AC-6: a stop that arrives while the service starts is a requested stop
// too, and the service doesn't report running after it.
func TestServiceStopsWhileItStarts(test *testing.T) {
	service := startService(func(ctx context.Context, notifyListening func()) int {
		<-ctx.Done()
		notifyListening()
		// This returns only once the service has received the first one.
		notifyListening()
		return 0
	})
	service.wantStatus(test, startPendingStatus)
	service.request(test, 1)
	service.wantStatus(test, stopPendingStatus)
	// Nobody receives a status from here on, so a service that reported
	// running now would wait, and not stop.
	service.wantStopped(test, 0)
}

// AC-6: an agent that fails while it stops as asked isn't restarted: the
// service has stopped, with the agent's exit code.
func TestServiceReportsAnErrorWhileStoppingAsItsExitCode(test *testing.T) {
	service := startService(func(ctx context.Context, _ func()) int {
		<-ctx.Done()
		return 1
	})
	service.wantStatus(test, startPendingStatus)
	service.request(test, 1)
	service.wantStatus(test, stopPendingStatus)
	service.wantStopped(test, 1)
}

// recordedEvent is one event written to the Event Log.
type recordedEvent struct {
	level   string
	eventID uint32
	text    string
}

// eventRecorder stands in for the Event Log.
type eventRecorder struct {
	mutex  sync.Mutex // guards events
	events []recordedEvent
	// writeError is what each write returns, after recording the event.
	writeError error
}

// handler returns the agent's log handler writing to recorder.
func (recorder *eventRecorder) handler() slog.Handler {
	outputAt := func(level string) eventOutput {
		return func(eventID uint32, text string) error {
			recorder.mutex.Lock()
			defer recorder.mutex.Unlock()
			recorder.events = append(recorder.events, recordedEvent{level: level, eventID: eventID, text: text})
			return recorder.writeError
		}
	}
	return newEventHandler(outputAt("information"), outputAt("warning"), outputAt("error"))
}

// recorded returns the events so far.
func (recorder *eventRecorder) recorded() []recordedEvent {
	recorder.mutex.Lock()
	defer recorder.mutex.Unlock()
	return slices.Clone(recorder.events)
}

// listeningAddress returns the address the agent logged that it listens on.
func (recorder *eventRecorder) listeningAddress(test *testing.T) string {
	test.Helper()
	for _, event := range recorder.recorded() {
		var logged struct {
			Message string `json:"msg"`
			Address string `json:"address"`
		}
		if decodeError := json.Unmarshal([]byte(event.text), &logged); decodeError != nil {
			test.Fatalf("the event %q isn't JSON: %v", event.text, decodeError)
		}
		if logged.Message == "agent listening for the hub" {
			return logged.Address
		}
	}
	test.Fatal("the agent didn't log that it listens")
	return ""
}

// AC-6: the real run command as a service: it reports running only once the
// hub can connect, enrolled from its variables, logs to the Event Log, and
// stops when asked.
func TestServiceRunsTheRealAgent(test *testing.T) {
	variables := map[string]string{
		"ELOHIM_AGENT_STATE_DIR": filepath.Join(test.TempDir(), "state"), "ELOHIM_AGENT_LISTEN": "127.0.0.1:0", "ELOHIM_AGENT_HOST_ROOT": test.TempDir(),
		"ELOHIM_AGENT_HUB_PIN": testPin, "ELOHIM_AGENT_TOKEN": testToken(),
	}
	eventLog := &eventRecorder{}
	service := startService(func(ctx context.Context, notifyListening func()) int {
		return runAgent(ctx, nil, func(name string) string { return variables[name] }, slog.New(eventLog.handler()), &bytes.Buffer{}, builtInModules, notifyListening)
	})
	service.wantStatus(test, startPendingStatus)
	service.wantStatus(test, runningStatus)
	connection, dialError := (&net.Dialer{}).DialContext(context.Background(), "tcp", eventLog.listeningAddress(test))
	if dialError != nil {
		test.Fatalf("the service reported running, but nothing listens: %v", dialError)
	}
	if closeError := connection.Close(); closeError != nil {
		test.Error(closeError)
	}
	service.request(test, 1)
	service.wantStatus(test, stopPendingStatus)
	service.wantStopped(test, 0)

	events := eventLog.recorded()
	last := events[len(events)-1]
	if last.level != "information" || !strings.Contains(last.text, `"msg":"agent stopped"`) {
		test.Errorf("the last event is %+v, want the agent's stop", last)
	}
	for _, event := range events {
		if strings.Contains(event.text, testToken()) {
			test.Errorf("an event contains the token: %s", event.text)
		}
	}
}

// AC-6: the real run command as a service without an enrollment fails while
// it starts: it logs why to the Event Log and ends the process.
func TestServiceFailsWithoutAnEnrollment(test *testing.T) {
	eventLog := &eventRecorder{}
	service := startService(func(ctx context.Context, notifyListening func()) int {
		return runAgent(ctx, []string{"--state-dir", test.TempDir()}, func(string) string { return "" }, slog.New(eventLog.handler()), &bytes.Buffer{}, builtInModules, notifyListening)
	})
	service.wantStatus(test, startPendingStatus)
	service.wantFailed(test, 1)
	events := eventLog.recorded()
	if len(events) != 1 || events[0].level != "error" || !strings.Contains(events[0].text, "no enrollment found") {
		test.Errorf("events = %+v, want one error saying there is no enrollment", events)
	}
}

// AC-6 (settled: the Event Log): each log record is one event with ID 1, the
// record's level, and, for a record without a "%", exactly the JSON text a
// process of its own writes to standard output. Debug records aren't logged, as there.
func TestEventHandlerWritesOneEventPerRecord(test *testing.T) {
	eventLog := &eventRecorder{}
	standardOutput := &bytes.Buffer{}
	loggedAt := time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	levels := []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError}
	for _, handler := range []slog.Handler{eventLog.handler(), newJSONHandler(standardOutput)} {
		derivedHandler := handler.WithAttrs([]slog.Attr{slog.String("agent", "test")}).WithGroup("details")
		for _, level := range levels {
			if !derivedHandler.Enabled(context.Background(), level) {
				continue
			}
			record := slog.NewRecord(loggedAt, level, "two\nlines", 0)
			record.AddAttrs(slog.String("path", `C:\ProgramData`))
			if handleError := derivedHandler.Handle(context.Background(), record); handleError != nil {
				test.Fatal(handleError)
			}
		}
	}

	lines := strings.Split(strings.TrimSuffix(standardOutput.String(), "\n"), "\n")
	if len(lines) != 3 {
		test.Fatalf("standard output has %d lines, want 3: %s", len(lines), standardOutput)
	}
	want := []recordedEvent{
		{level: "information", eventID: 1, text: lines[0]}, {level: "warning", eventID: 1, text: lines[1]}, {level: "error", eventID: 1, text: lines[2]},
	}
	if events := eventLog.recorded(); !slices.Equal(events, want) {
		test.Errorf("events:\n%+v\nwant:\n%+v", events, want)
	}
}

// AC-6 (settled: the Event Log): Event Viewer would expand a "%1", so an
// event's text holds no "%", wherever the record had one, and still decodes to
// the record's own values. What a process of its own writes keeps it.
func TestEventHandlerEscapesPercentSigns(test *testing.T) {
	want := map[string]string{
		"msg": "dialed from %1", "address": "[fe80::1%12]:7475", `folder\%2`: `C:\%SystemRoot%\%3`, "literal": `\u0025 and \\%4`, "%5": "100%",
	}
	eventLog := &eventRecorder{}
	standardOutput := &bytes.Buffer{}
	for _, handler := range []slog.Handler{eventLog.handler(), newJSONHandler(standardOutput)} {
		record := slog.NewRecord(time.Time{}, slog.LevelInfo, want["msg"], 0)
		for key, value := range want {
			if key != "msg" {
				record.AddAttrs(slog.String(key, value))
			}
		}
		if handleError := handler.Handle(context.Background(), record); handleError != nil {
			test.Fatal(handleError)
		}
	}

	events := eventLog.recorded()
	if len(events) != 1 {
		test.Fatalf("%d events, want 1", len(events))
	}
	if strings.Contains(events[0].text, "%") {
		test.Errorf("the event's text holds a percent sign: %s", events[0].text)
	}
	if !strings.Contains(standardOutput.String(), "[fe80::1%12]:7475") {
		test.Errorf("standard output %s, want the percent signs kept", standardOutput)
	}
	want["level"] = "INFO"
	var decoded map[string]string
	if decodeError := json.Unmarshal([]byte(events[0].text), &decoded); decodeError != nil {
		test.Fatalf("the event %s isn't JSON: %v", events[0].text, decodeError)
	}
	if !maps.Equal(decoded, want) {
		test.Errorf("the event decodes to %q, want %q", decoded, want)
	}
}

// AC-6 (settled: the Event Log): a log that can't be written never stops the
// agent, which runs, and stops when asked, as with a log that works.
func TestServiceRunsWithAnEventLogThatCannotBeWritten(test *testing.T) {
	variables := map[string]string{
		"ELOHIM_AGENT_STATE_DIR": test.TempDir(), "ELOHIM_AGENT_LISTEN": "127.0.0.1:0", "ELOHIM_AGENT_HOST_ROOT": test.TempDir(),
		"ELOHIM_AGENT_HUB_PIN": testPin, "ELOHIM_AGENT_TOKEN": testToken(),
	}
	eventLog := &eventRecorder{writeError: os.ErrClosed}
	service := startService(func(ctx context.Context, notifyListening func()) int {
		return runAgent(ctx, nil, func(name string) string { return variables[name] }, slog.New(eventLog.handler()), &bytes.Buffer{}, builtInModules, notifyListening)
	})
	service.wantStatus(test, startPendingStatus)
	service.wantStatus(test, runningStatus)
	service.request(test, 1)
	service.wantStatus(test, stopPendingStatus)
	service.wantStopped(test, 0)
	if events := eventLog.recorded(); len(events) < 2 || !strings.Contains(events[len(events)-1].text, `"msg":"agent stopped"`) {
		test.Errorf("the events tried are %+v, want every record tried, up to the agent's stop", events)
	}
}
