//go:build faultinjection

package modules

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	"elohim/sdk/conformance/faultinjection"
	"elohim/sdk/plugin"
)

// serveArgument makes the test binary serve a module instead of running the
// tests: the out-of-process tests start it with this as its first argument
// and the kind of module (serveTestModule) as its second.
const serveArgument = "serve-test-module"

func TestMain(testMain *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == serveArgument {
		serveTestModule(os.Args[2])
		os.Exit(0)
	}
	os.Exit(testMain.Run())
}

// serveTestModule serves one kind of module, as a module's program would:
// "faultinjection" the fault-injection module; "version2" a module that
// speaks only protocol version 2; "notaplugin" a program that writes
// something other than a handshake; "lingering" the fault-injection module in
// a process that doesn't stop when asked, so Kill ends it only by force, 2
// seconds later.
func serveTestModule(kind string) {
	switch kind {
	case "faultinjection":
		plugin.Serve(faultinjection.NewProbe().Constructor())
	case "lingering":
		plugin.Serve(faultinjection.NewProbe().Constructor())
		time.Sleep(time.Minute)
	case "version2":
		goplugin.Serve(&goplugin.ServeConfig{
			HandshakeConfig:  goplugin.HandshakeConfig{MagicCookieKey: plugin.CookieKey, MagicCookieValue: plugin.CookieValue},
			VersionedPlugins: map[int]goplugin.PluginSet{plugin.ProtocolVersion + 1: {"module": servedOnly{}}},
			GRPCServer:       goplugin.DefaultGRPCServer,
		})
	case "notaplugin":
		fmt.Println("hello")
	}
}

// servedOnly is a go-plugin plugin that serves nothing, for a module that
// fails at the handshake.
type servedOnly struct {
	goplugin.NetRPCUnsupportedPlugin
}

func (servedOnly) GRPCServer(*goplugin.GRPCBroker, *grpc.Server) error { return nil }

func (servedOnly) GRPCClient(context.Context, *goplugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, errors.New("served only")
}

// testClock is a clock a test moves by hand.
type testClock struct {
	// mutex guards current.
	mutex   sync.Mutex
	current time.Time
}

func (clock *testClock) now() time.Time {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	return clock.current
}

func (clock *testClock) advance(duration time.Duration) {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	clock.current = clock.current.Add(duration)
}

// restartWaits stands in for the timer of restart waits: it records each
// wait asked for, and ends it at once, or never once held.
type restartWaits struct {
	// mutex guards the fields after it.
	mutex  sync.Mutex
	delays []time.Duration
	isHeld bool
}

func (waits *restartWaits) start(delay time.Duration) *time.Timer {
	waits.mutex.Lock()
	defer waits.mutex.Unlock()
	waits.delays = append(waits.delays, delay)
	if waits.isHeld {
		return time.NewTimer(time.Hour)
	}
	return time.NewTimer(0)
}

// hold makes the waits asked for from now on never end.
func (waits *restartWaits) hold() {
	waits.mutex.Lock()
	defer waits.mutex.Unlock()
	waits.isHeld = true
}

// recorded returns the waits asked for so far.
func (waits *restartWaits) recorded() []time.Duration {
	waits.mutex.Lock()
	defer waits.mutex.Unlock()
	return append([]time.Duration(nil), waits.delays...)
}

// processFixture is a host that runs the fault-injection module out of
// process, as this test binary serving it.
type processFixture struct {
	host  *Host
	logs  *testLogs
	clock *testClock
	waits *restartWaits
}

// newProcessFixture makes the host, with the module served as kind, and
// closes it as the test ends. Its restart waits end at once unless the test
// holds them.
func newProcessFixture(test *testing.T, kind string) *processFixture {
	test.Helper()
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	logs := &testLogs{}
	clock := &testClock{current: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	programs := Programs{
		ByID:         map[string]Program{faultinjection.ModuleID: {Path: executable, Arguments: []string{serveArgument, kind}}},
		SocketFolder: socketFolder(test),
	}
	host := NewWithPrograms(context.Background(), nil, programs, clock.now, slog.New(slog.NewJSONHandler(logs, nil)))
	waits := &restartWaits{}
	host.startRestartWait = waits.start
	test.Cleanup(host.Close)
	return &processFixture{host: host, logs: logs, clock: clock, waits: waits}
}

// socketFolder returns a new folder for module sockets, with a short path:
// a Unix socket's path is at most about 100 bytes, which test.TempDir's
// folders, named after the test, can come close to.
func socketFolder(test *testing.T) string {
	test.Helper()
	folder, folderError := os.MkdirTemp("", "module-test")
	if folderError != nil {
		test.Fatal(folderError)
	}
	test.Cleanup(func() {
		if removeError := os.RemoveAll(folder); removeError != nil {
			test.Error(removeError)
		}
	})
	return folder
}

// serveAs makes the module's next starts serve it as kind.
func (fixture *processFixture) serveAs(kind string) {
	fixture.host.modules[faultinjection.ModuleID].program.Arguments[1] = kind
}

// apply applies settings and returns the statuses.
func (fixture *processFixture) apply(test *testing.T, settings ...Setting) []Status {
	test.Helper()
	statuses, applyError := fixture.host.Apply(context.Background(), settings)
	if applyError != nil {
		test.Fatal(applyError)
	}
	return statuses
}

// status returns the module's status.
func (fixture *processFixture) status() Status {
	return fixture.host.States()[0]
}

// waitFor waits up to 20 seconds for the module's status to satisfy
// condition, and returns it.
func (fixture *processFixture) waitFor(test *testing.T, what string, condition func(Status) bool) Status {
	test.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; {
		status := fixture.status()
		if condition(status) {
			return status
		}
		if time.Now().After(deadline) {
			test.Fatalf("waited 20s for the module to be %s; it's %+v. The log:\n%s", what, status, fixture.logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitForState waits for the module to be in state, for reason.
func (fixture *processFixture) waitForState(test *testing.T, state State, reason Reason) Status {
	test.Helper()
	return fixture.waitFor(test, fmt.Sprintf("%s (%q)", state, reason), func(status Status) bool {
		return status.State == state && status.Reason == reason
	})
}

// process returns the running module's process, or nil.
func (fixture *processFixture) process() *plugin.Client {
	fixture.host.mutex.Lock()
	defer fixture.host.mutex.Unlock()
	if running := fixture.host.modules[faultinjection.ModuleID].running; running != nil {
		return running.process
	}
	return nil
}

// isInANewProcess reports whether the module runs in a process other than
// old. Between the failure and the restart it runs in none: the status
// alone, read apart from the process, may still be the old instance's.
func (fixture *processFixture) isInANewProcess(old *plugin.Client) bool {
	current := fixture.process()
	return current != nil && current != old
}

// waitForRestartWaits waits up to 20 seconds for count waits for a restart
// to have been asked for.
func (fixture *processFixture) waitForRestartWaits(test *testing.T, count int) {
	test.Helper()
	for deadline := time.Now().Add(20 * time.Second); len(fixture.waits.recorded()) < count; {
		if time.Now().After(deadline) {
			test.Fatalf("waited 20s for %d restart waits; there are %v. The log:\n%s", count, fixture.waits.recorded(), fixture.logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// execute runs a capability of the module.
func (fixture *processFixture) execute(ctx context.Context, capability, input string) error {
	_, executeError := fixture.host.Execute(ctx, faultinjection.ModuleID, capability, []byte(input))
	return executeError
}

// wantEnded fails the test unless process ends within 10 seconds.
func wantEnded(test *testing.T, process *plugin.Client) {
	test.Helper()
	select {
	case <-process.Exited():
	case <-time.After(10 * time.Second):
		test.Error("the module's old process still runs 10s after it was killed")
	}
}
