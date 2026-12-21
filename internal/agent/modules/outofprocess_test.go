//go:build faultinjection

package modules

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"elohim/sdk"
	"elohim/sdk/conformance/faultinjection"
	"elohim/sdk/plugin"
)

// AC-5 (out of process): an out-of-process module runs through the host as
// one in process does: the same Describe answer, kept from New; its
// availability from a process started for Detect alone while disabled;
// configured and running once enabled, with calls, samples in its namespace
// and events; and its process killed by Close.
func TestOutOfProcessModuleRunsThroughTheHost(test *testing.T) {
	fixture := newProcessFixture(test, "faultinjection")
	inProcess, _ := faultinjection.NewProbe().Constructor()().Describe(context.Background()) // it never fails
	if descriptions := fixture.host.Descriptions(); len(descriptions) != 1 || !reflect.DeepEqual(descriptions[0], inProcess) {
		test.Fatalf("Descriptions = %+v, want the module's own %+v. The log:\n%s", descriptions, inProcess, fixture.logs)
	}
	detections := fixture.host.Detect(context.Background())
	if len(detections) != 1 || !detections[0].Availability.Available {
		test.Errorf("disabled, Detect = %+v, want it available", detections)
	}

	statuses := fixture.apply(test, enable(`{"eventCount":2}`, 1))
	if len(statuses) != 1 || statuses[0].State != StateRunning {
		test.Fatalf("Apply = %+v, want the module running. The log:\n%s", statuses, fixture.logs)
	}
	output, executeError := fixture.host.Execute(context.Background(), faultinjection.ModuleID, faultinjection.CapabilityEcho, []byte(`{"text":"hi"}`))
	if executeError != nil || string(output) != `{"text":"hi"}` {
		test.Errorf("Execute(echo) = %s, %v", output, executeError)
	}
	samples := fixture.host.Collect(context.Background())
	if len(samples) != 1 || samples[0].GetNamespace() != faultinjection.ModuleID || samples[0].GetName() != "series" {
		test.Errorf("Collect = %v, want one sample in the module's namespace", samples)
	}
	for eventIndex := range 2 {
		select {
		case event := <-fixture.host.Events():
			if event.Module != faultinjection.ModuleID || event.Name != faultinjection.FloodEvent {
				test.Errorf("event %d = %+v", eventIndex, event)
			}
		case <-time.After(10 * time.Second):
			test.Fatalf("event %d didn't come within 10s", eventIndex)
		}
	}
	if detections := fixture.host.Detect(context.Background()); len(detections) != 1 || !detections[0].Availability.Available {
		test.Errorf("running, Detect = %+v, want it available", detections)
	}

	process := fixture.process()
	fixture.host.Close()
	if process.Command().ProcessState == nil {
		test.Error("after Close the module's process hasn't exited")
	}
}

// AC-5 (settled: kill and restart): out of process, a call past its
// deadline, a process that exits (a panic in a plugin is a crash) and an
// event stream that ends each get the module killed, failed with its reason
// and started again, configured and streaming, in a new process.
func TestOutOfProcessFailuresKillAndRestartTheModule(test *testing.T) {
	cases := []struct {
		name   string
		config string
		// provoke makes the failure happen, once the module runs.
		provoke func(test *testing.T, fixture *processFixture)
		reason  Reason
	}{
		{name: "an Execute past its deadline", config: `{}`, reason: ReasonTimedOut,
			provoke: func(test *testing.T, fixture *processFixture) {
				callerContext, cancelCaller := context.WithTimeout(context.Background(), time.Second)
				defer cancelCaller()
				if executeError := fixture.execute(callerContext, faultinjection.CapabilityHang, `{}`); !errors.Is(executeError, ErrTimedOut) {
					test.Errorf("Execute returned %v, want ErrTimedOut", executeError)
				}
			}},
		{name: "a Collect past its deadline", config: `{"collect":"hang"}`, reason: ReasonTimedOut,
			provoke: func(test *testing.T, fixture *processFixture) {
				started := time.Now()
				if samples := fixture.host.Collect(context.Background()); len(samples) != 0 {
					test.Errorf("collected %d samples from a hung call", len(samples))
				}
				// The core's collection goes on: the host's answer comes at the
				// deadline.
				if elapsed := time.Since(started); elapsed > collectTimeout+gracePeriod {
					test.Errorf("Collect took %s, over %s", elapsed, collectTimeout+gracePeriod)
				}
			}},
		{name: "a Detect past its deadline", config: `{"detect":"hang"}`, reason: ReasonTimedOut,
			provoke: func(test *testing.T, fixture *processFixture) {
				detections := fixture.host.Detect(context.Background())
				if len(detections) != 1 || detections[0].Availability != (sdk.Availability{Reason: detectTimedOutReason}) {
					test.Errorf("Detect = %+v, want unavailable: %s", detections, detectTimedOutReason)
				}
			}},
		{name: "a panic in Execute", config: `{}`, reason: ReasonExited,
			provoke: func(test *testing.T, fixture *processFixture) {
				if executeError := fixture.execute(context.Background(), faultinjection.CapabilityPanic, `{}`); executeError == nil {
					test.Error("Execute of a panic succeeded")
				}
			}},
		{name: "a panic in Events", config: `{"events":"panic"}`, reason: ReasonExited, provoke: func(*testing.T, *processFixture) {}},
		{name: "an event stream that ends", config: `{"events":"end"}`, reason: ReasonCrashed, provoke: func(*testing.T, *processFixture) {}},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			fixture := newProcessFixture(test, "faultinjection")
			fixture.waits.hold()
			fixture.apply(test, enable(testCase.config, 1))
			process := fixture.process()
			if process == nil {
				test.Fatalf("the module isn't running: %+v. The log:\n%s", fixture.status(), fixture.logs)
			}
			testCase.provoke(test, fixture)
			fixture.waitForState(test, StateFailed, testCase.reason)
			wantEnded(test, process)
			fixture.waitForRestartWaits(test, 1)
			// While it's down, its commands are refused at once.
			if executeError := fixture.execute(context.Background(), faultinjection.CapabilityEcho, `{}`); !errors.Is(executeError, ErrModuleFailed) {
				test.Errorf("Execute while down returned %v, want ErrModuleFailed", executeError)
			}
			if samples := fixture.host.Collect(context.Background()); len(samples) != 0 {
				test.Errorf("Collect while down returned %d samples", len(samples))
			}

			// Disabling ends the wait; enabled again without the fault, it
			// runs in a new process.
			fixture.apply(test)
			fixture.apply(test, enable(`{}`, 2))
			if status := fixture.status(); status.State != StateRunning {
				test.Fatalf("re-enabled without the fault, the module is %+v", status)
			}
			if restarted := fixture.process(); restarted == nil || restarted == process {
				test.Error("the module didn't get a new process")
			}
		})
	}
}

// AC-5 (settled: restart): a restarted module is configured again with the
// config the host holds, and its event stream reopened, before it counts as
// running; while it's down nothing reaches it.
func TestRestartedModuleIsConfiguredAgainAndStreams(test *testing.T) {
	fixture := newProcessFixture(test, "faultinjection")
	fixture.apply(test, enable(`{"eventCount":1,"seriesCount":3}`, 1))
	first := fixture.process()
	<-fixture.host.Events() // the first instance's event
	if executeError := fixture.execute(context.Background(), faultinjection.CapabilityPanic, `{}`); executeError == nil {
		test.Error("Execute of a panic succeeded")
	}
	fixture.waitFor(test, "running in a new process", func(status Status) bool {
		return status.State == StateRunning && fixture.isInANewProcess(first)
	})
	select {
	case event := <-fixture.host.Events():
		if event.Name != faultinjection.FloodEvent {
			test.Errorf("the restarted module's event is %+v", event)
		}
	case <-time.After(10 * time.Second):
		test.Error("the restarted module sent no event: its stream isn't open, or it isn't configured")
	}
	// Its config's three series: configured with the config held.
	if samples := fixture.host.Collect(context.Background()); len(samples) != 3 {
		test.Errorf("the restarted module collected %d samples, want 3 from its config", len(samples))
	}
	if status := fixture.status(); status.Revision != 1 {
		test.Errorf("the revision is %d after a restart, want 1", status.Revision)
	}
}

// wantDelays fails the test unless delays are nominal, each shortened by at
// most the jitter, and never below the first.
func wantDelays(test *testing.T, delays, nominal []time.Duration) {
	test.Helper()
	if len(delays) < len(nominal) {
		test.Fatalf("%d waits, want %d: %v", len(delays), len(nominal), delays)
	}
	for delayIndex, want := range nominal {
		shortest := max(initialRestartDelay, time.Duration(float64(want)*(1-restartJitter)))
		if delay := delays[delayIndex]; delay < shortest || delay > want {
			test.Errorf("wait %d is %s, want %s shortened by at most %.0f%%: %v", delayIndex+1, delay, want, restartJitter*100, delays)
		}
	}
}

// AC-5 (settled: backoff): a module that keeps failing is started again
// after 1 s, doubling to 60 s, with jitter, and never given up on.
func TestRestartsBackOffToAMinute(test *testing.T) {
	fixture := newProcessFixture(test, "faultinjection")
	fixture.apply(test, enable(`{"events":"panic"}`, 1))
	nominal := []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute, time.Minute,
	}
	fixture.waitForRestartWaits(test, len(nominal))
	fixture.apply(test)
	wantDelays(test, fixture.waits.recorded(), nominal)
	if status := fixture.status(); status.State != StateDisabled {
		test.Errorf("disabled, the module is %+v", status)
	}
}

// AC-5 (settled: backoff): the wait goes back to 1 s once the module has run
// for 15 s, and when it's reconfigured; disabling stops a wait, and the
// module stays disabled.
func TestRestartWaitStartsOverAfterFifteenSecondsUpAndOnReconfigure(test *testing.T) {
	fixture := newProcessFixture(test, "faultinjection")
	crash := func(test *testing.T) {
		test.Helper()
		before := len(fixture.waits.recorded())
		process := fixture.process()
		if executeError := fixture.execute(context.Background(), faultinjection.CapabilityPanic, `{}`); !errors.Is(executeError, ErrModuleError) {
			test.Errorf("Execute of a panic returned %v, want ErrModuleError", executeError)
		}
		fixture.waitFor(test, "running again", func(status Status) bool {
			return status.State == StateRunning && fixture.isInANewProcess(process) && len(fixture.waits.recorded()) > before
		})
	}
	fixture.apply(test, enable(`{}`, 1))
	crash(test) // 1 s
	crash(test) // 2 s
	fixture.clock.advance(14 * time.Second)
	crash(test) // 4 s: up for 14 s
	fixture.clock.advance(settledRunDuration)
	crash(test) // 1 s: up for 15 s
	crash(test) // 2 s
	fixture.apply(test, enable(`{}`, 2))
	crash(test) // 1 s: reconfigured
	wantDelays(test, fixture.waits.recorded(), []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, time.Second, 2 * time.Second, time.Second,
	})

	fixture.waits.hold()
	if executeError := fixture.execute(context.Background(), faultinjection.CapabilityPanic, `{}`); !errors.Is(executeError, ErrModuleError) {
		test.Errorf("Execute of a panic returned %v, want ErrModuleError", executeError)
	}
	fixture.waitForRestartWaits(test, 7)
	fixture.waitForState(test, StateFailed, ReasonExited)
	fixture.apply(test)
	time.Sleep(100 * time.Millisecond) // a restart, wrongly started, would be under way
	if status := fixture.status(); status.State != StateDisabled || fixture.process() != nil {
		test.Errorf("disabled during the wait, the module is %+v", status)
	}
}

// AC-5 (settled: kill and restart): a start that fails is a failed start,
// waited for and tried again: a program that fails the handshake, and a
// Configure the module refuses or doesn't return from in time. A version
// mismatch, and a config that doesn't match the schema, fail it for good: no
// wait, no start again.
func TestFailedStartsAreRetriedButAVersionMismatchIsNot(test *testing.T) {
	cases := []struct {
		name, kind, config string
		reason             Reason
		isRetried          bool
	}{
		{name: "no handshake", kind: "notaplugin", config: `{}`, reason: ReasonHandshakeFailed, isRetried: true},
		{name: "Configure refused", kind: "faultinjection", config: `{"configure":"error"}`, reason: ReasonConfigRefused, isRetried: true},
		{name: "Configure past its deadline", kind: "faultinjection", config: `{"configure":"hang"}`, reason: ReasonTimedOut, isRetried: true},
		{name: "a config its schema refuses", kind: "faultinjection", config: `{"configure":"nonsense"}`, reason: ReasonConfigRefused},
		{name: "another protocol version", kind: "version2", config: `{}`, reason: ReasonVersionMismatch},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			fixture := newProcessFixture(test, "faultinjection")
			fixture.waits.hold()
			fixture.serveAs(testCase.kind)
			statuses := fixture.apply(test, enable(testCase.config, 1))
			if len(statuses) != 1 || statuses[0].State != StateFailed || statuses[0].Reason != testCase.reason {
				test.Fatalf("Apply = %+v, want failed (%s). The log:\n%s", statuses, testCase.reason, fixture.logs)
			}
			if waits := fixture.waits.recorded(); (len(waits) == 1) != testCase.isRetried {
				test.Errorf("waits for a restart: %v; want one: %v", waits, testCase.isRetried)
			}
			// The failed process was killed, so the next one may start.
			fixture.serveAs("faultinjection")
			if statuses := fixture.apply(test, enable(`{}`, 2)); statuses[0].State != StateRunning {
				test.Errorf("reconfigured without the fault, the module is %+v", statuses[0])
			}
		})
	}
}

// AC-5 (review: one process at a time): a new process starts only once the
// old one has ended, though that one ignores the request to stop: for a
// restart, whose wait runs meanwhile, for a reconfigure, and for a Detect
// while disabled. Disabling doesn't wait.
func TestANewProcessNeverStartsWhileTheOldOneLives(test *testing.T) {
	fixture := newProcessFixture(test, "faultinjection")
	fixture.serveAs("lingering")
	hasEnded := func(process *plugin.Client) bool {
		select {
		case <-process.Exited():
			return true
		default:
			return false
		}
	}
	fixture.apply(test, enable(`{}`, 1))
	first := fixture.process()
	if first == nil {
		test.Fatalf("the module isn't running: %+v. The log:\n%s", fixture.status(), fixture.logs)
	}

	callerContext, cancelCaller := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelCaller()
	if executeError := fixture.execute(callerContext, faultinjection.CapabilityHang, `{}`); !errors.Is(executeError, ErrTimedOut) {
		test.Errorf("Execute returned %v, want ErrTimedOut", executeError)
	}
	if hasEnded(first) {
		test.Fatal("the module's process ended when asked: this shows nothing")
	}
	fixture.waitFor(test, "running in a new process", func(Status) bool { return fixture.isInANewProcess(first) })
	if !hasEnded(first) {
		test.Error("restarted while its old process lives")
	}

	second := fixture.process()
	fixture.apply(test, enable(`{}`, 2))
	if !fixture.isInANewProcess(second) || !hasEnded(second) {
		test.Errorf("reconfigured, the module runs in a new process: %v, with its old one ended: %v", fixture.isInANewProcess(second), hasEnded(second))
	}

	third := fixture.process()
	fixture.apply(test)
	if hasEnded(third) {
		test.Error("disabling waited for the process to end")
	}
	// Detect's own process stops when asked, sooner than the old one, so the
	// old one has ended after it only if Detect waited.
	fixture.serveAs("faultinjection")
	if detections := fixture.host.Detect(context.Background()); len(detections) != 1 || !detections[0].Availability.Available {
		test.Errorf("Detect = %+v, want it available", detections)
	}
	if !hasEnded(third) {
		test.Error("Detect started a process while the old one lives")
	}
}

// AC-5 (settled: kill vs reject): output over its size limit or not matching
// its schema, and events over the rate limit, are refused while the module
// runs on in the same process; the host answers as it does in process.
func TestOutOfProcessRejectionsLeaveTheModuleRunning(test *testing.T) {
	fixture := newProcessFixture(test, "faultinjection")
	fixture.apply(test, enable(`{"eventCount":50}`, 1))
	process := fixture.process()
	cases := []struct {
		capability, input string
		want              []error
	}{
		{capability: faultinjection.CapabilityOversizedOutput, input: `{}`, want: []error{ErrOutputTooLarge, sdk.ErrTooLarge}},
		{capability: faultinjection.CapabilityMalformedOutput, input: `{"form":"notJson"}`, want: []error{ErrOutputInvalid}},
		{capability: faultinjection.CapabilityMalformedOutput, input: `{"form":"wrongType"}`, want: []error{ErrOutputInvalid}},
		{capability: "undeclared", input: `{}`, want: []error{sdk.ErrUnknownCapability}},
		{capability: faultinjection.CapabilityError, input: `{}`, want: []error{ErrModuleError}},
		{
			capability: faultinjection.CapabilityEcho, input: fmt.Sprintf(`{"text":%q}`, strings.Repeat("x", sdk.MaximumInputSize)),
			want: []error{ErrInputInvalid, sdk.ErrTooLarge},
		},
	}
	for _, testCase := range cases {
		executeError := fixture.execute(context.Background(), testCase.capability, testCase.input)
		for _, want := range testCase.want {
			if !errors.Is(executeError, want) {
				test.Errorf("%s %s: Execute returned %v, want %v", testCase.capability, testCase.input, executeError, want)
			}
		}
	}
	// The clock doesn't move, so the burst of 10 is all that's accepted.
	status := fixture.waitFor(test, "dropping 40 events", func(status Status) bool { return status.DroppedEvents == 40 })
	if status.State != StateRunning || fixture.process() != process {
		test.Errorf("after rejections the module is %+v, in process %p, want running in %p", status, fixture.process(), process)
	}
	if accepted := len(fixture.host.Events()); accepted != eventBurst {
		test.Errorf("%d events accepted, want %d", accepted, eventBurst)
	}
}

// AC-5 (out of process): a module whose process can't be started, or that
// speaks another protocol version, isn't offered, with its reason; nor is
// its Describe tried again.
func TestOutOfProcessModuleThatCantStartIsNotOffered(test *testing.T) {
	for kind, reason := range map[string]Reason{"notaplugin": ReasonHandshakeFailed, "version2": ReasonVersionMismatch} {
		test.Run(kind, func(test *testing.T) {
			fixture := newProcessFixture(test, kind)
			if descriptions := fixture.host.Descriptions(); len(descriptions) != 0 {
				test.Errorf("offered %+v", descriptions)
			}
			if status := fixture.status(); status.State != StateFailed || status.Reason != reason {
				test.Errorf("the module is %+v, want failed (%s)", status, reason)
			}
			if statuses := fixture.apply(test, enable(`{}`, 1)); statuses[0].State != StateFailed || len(fixture.waits.recorded()) != 0 {
				test.Errorf("enabled, the module is %+v, with restarts %v", statuses, fixture.waits.recorded())
			}
		})
	}
}
