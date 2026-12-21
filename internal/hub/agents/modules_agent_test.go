//go:build faultinjection

package agents

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/live"
	"elohim/internal/hub/machines"
	"elohim/sdk"
	"elohim/sdk/conformance/faultinjection"
	"elohim/sdk/schema"
)

// Tests for spec m1/module-sdk, task e: the module RPCs between the hub and
// the real agent, which runs the fault-injection module.

// moduleMachine is a registered machine whose real agent runs the
// fault-injection module and is up.
type moduleMachine struct {
	machineID string
	probe     *faultinjection.Probe
	agent     *realAgent
}

// enrollModuleAgent registers a machine, starts a real agent with the
// fault-injection module, enrolled with its token, and waits until the hub
// has its module report.
func (hub *testHub) enrollModuleAgent(test *testing.T) moduleMachine {
	test.Helper()
	listener, port := listenLoopback(test)
	issued := hub.register(test, loopbackAddress, port)
	stateDirectory := test.TempDir()
	enrollAgent(test, stateDirectory, hub.identity.Pin, issued.Token)
	probe := faultinjection.NewProbe()
	test.Cleanup(probe.Release)
	running := serveAgentWithModules(test, stateDirectory, listener, testMachineDetails, time.Now,
		map[string]sdk.Constructor{faultinjection.ModuleID: probe.Constructor()})
	hub.eventually(test, "the hub has the agent's module report", func() bool {
		report, found := hub.dialer.ModuleReport(issued.MachineID)
		return found && !report.Stale
	})
	return moduleMachine{machineID: issued.MachineID, probe: probe, agent: running}
}

// statusOf returns the status the hub has of the fault-injection module on
// the machine; found is false when it has none.
func (hub *testHub) statusOf(machineID string) (moduleStatus ModuleStatus, found bool) {
	report, _ := hub.dialer.ModuleReport(machineID)
	for _, reported := range report.Statuses {
		if reported.ID == faultinjection.ModuleID {
			return reported, true
		}
	}
	return ModuleStatus{}, false
}

// AC-7: after connecting, the hub asks the agent for its modules and keeps
// what each is and whether it can run; it asks again, with a new Detect, on
// every tick of its 5-minute timer. The report is marked stale once the
// connection ends.
func TestHubKeepsTheAgentsModuleReport(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.enrollModuleAgent(test)

	report, _ := hub.dialer.ModuleReport(machine.machineID)
	if len(report.Modules) != 1 || len(report.Refused) != 0 {
		test.Fatalf("report %+v, want the one module", report)
	}
	module := report.Modules[0]
	if module.ID != faultinjection.ModuleID || !module.Available || module.AvailabilityReason != "always available" ||
		len(module.Capabilities) == 0 || !json.Valid(module.ConfigSchema) || module.Contract == nil {
		test.Errorf("reported module %+v, want the fault-injection module, available", module)
	}
	if intervals := hub.describeTicks.startedIntervals(); len(intervals) != 1 || intervals[0] != describeModulesInterval {
		test.Errorf("describe intervals %v, want one of %v", intervals, describeModulesInterval)
	}

	detectsBefore := machine.probe.Counts().Detect
	hub.clock.advance(describeModulesInterval)
	hub.describeTicks.tick(test)
	hub.eventually(test, "the agent ran Detect again", func() bool { return machine.probe.Counts().Detect > detectsBefore })
	hub.eventually(test, "the report is from the second answer", func() bool {
		secondReport, _ := hub.dialer.ModuleReport(machine.machineID)
		return secondReport.DescribedAt.Equal(hub.clock.now())
	})

	machine.agent.stop()
	hub.eventually(test, "the report is stale", func() bool {
		staleReport, found := hub.dialer.ModuleReport(machine.machineID)
		return found && staleReport.Stale && len(staleReport.Modules) == 1
	})
	if _, runError := hub.dialer.RunCapability(context.Background(), machine.machineID, faultinjection.ModuleID,
		faultinjection.CapabilityEcho, json.RawMessage(`{}`)); !errors.Is(runError, ErrMachineNotUp) {
		test.Errorf("a capability call after the connection ended: %v, want ErrMachineNotUp", runError)
	}
}

// AC-8: the hub sends the set of enabled modules after the first answer, and
// again, whole, when SendModules signals the machine; a module's status
// reaches the hub with the answer and with every heartbeat.
func TestHubSendsTheEnabledSetOnConnectingAndOnChange(test *testing.T) {
	hub := startTestHub(test)
	hub.moduleSettings.set(ModuleSetting{ID: faultinjection.ModuleID, Config: json.RawMessage(`{}`), Revision: 1})
	machine := hub.enrollModuleAgent(test)
	hub.eventually(test, "the module runs at revision 1", func() bool {
		moduleStatus, found := hub.statusOf(machine.machineID)
		return found && moduleStatus.State == ModuleStateRunning && moduleStatus.Revision == 1
	})

	// Its event stream ends at once, which fails it after it was configured.
	hub.moduleSettings.set(ModuleSetting{ID: faultinjection.ModuleID, Config: json.RawMessage(`{"events":"end"}`), Revision: 2})
	hub.dialer.SendModules(machine.machineID)
	hub.eventually(test, "the agent has the new revision", func() bool {
		moduleStatus, found := hub.statusOf(machine.machineID)
		return found && moduleStatus.Revision == 2
	})
	hub.eventually(test, "a heartbeat shows the module failed", func() bool {
		hub.heartbeats.tick(test)
		moduleStatus, _ := hub.statusOf(machine.machineID)
		return moduleStatus.State == ModuleStateFailed && moduleStatus.Failure == ModuleFailureCrashed
	})
	publishedBefore := machineStateEvents(hub.livePublisher, machine.machineID)
	hub.moduleSettings.set()
	hub.dialer.SendModules(machine.machineID)
	hub.eventually(test, "the module is disabled", func() bool {
		hub.heartbeats.tick(test)
		moduleStatus, _ := hub.statusOf(machine.machineID)
		return moduleStatus.State == ModuleStateDisabled
	})
	// One for the change of its settings, and one for that of its status.
	hub.eventually(test, "both changes are published on the machine's topic", func() bool {
		return machineStateEvents(hub.livePublisher, machine.machineID) == publishedBefore+2
	})
}

// AC-10: a capability call reaches the module through the agent, with its
// input checked on the hub first and its result after; every failure is
// one of RunCapability's errors.
func TestHubRunsACapabilityOnTheAgent(test *testing.T) {
	hub := startTestHub(test)
	hub.moduleSettings.set(ModuleSetting{ID: faultinjection.ModuleID, Config: json.RawMessage(`{}`), Revision: 1})
	machine := hub.enrollModuleAgent(test)
	hub.eventually(test, "the module runs", func() bool {
		moduleStatus, _ := hub.statusOf(machine.machineID)
		return moduleStatus.State == ModuleStateRunning
	})
	run := func(capability, input string) (CapabilityResult, error) {
		return hub.dialer.RunCapability(context.Background(), machine.machineID, faultinjection.ModuleID, capability, json.RawMessage(input))
	}

	result, runError := run(faultinjection.CapabilityEcho, `{ "text" : "hi" }`)
	if runError != nil || string(result.Result) != `{"text":"hi"}` {
		test.Errorf("echo: %s, %v; want the input back, re-encoded", result.Result, runError)
	}

	executesBefore := machine.probe.Counts().Execute
	// Each with its faults (m1/settings-screens, settled).
	checkInvalid := func(what, input string, want schema.Fault) {
		test.Helper()
		_, runError := run(faultinjection.CapabilityEcho, input)
		rejected, isRejected := errors.AsType[*schema.PayloadError](runError)
		if !errors.Is(runError, ErrInputInvalid) || !isRejected || !slices.Equal(rejected.Faults, []schema.Fault{want}) {
			test.Errorf("%s: %v, want ErrInputInvalid with the fault %q", what, runError, want)
		}
	}
	checkInvalid("invalid input", `{"text":5}`, schema.Fault{Pointer: "/text", Text: "Must be a string."})
	// Valid but for its size, so that only the size limit can refuse it.
	oversized := `{"text":"hi"}` + strings.Repeat(" ", sdk.MaximumInputSize)
	checkInvalid("input over 32 KiB", oversized, schema.Fault{Text: "Must be at most 32768 bytes of JSON."})
	if _, runError := run("nothing", `{}`); !errors.Is(runError, ErrUnknownCapability) {
		test.Errorf("an unknown capability: %v, want ErrUnknownCapability", runError)
	}
	if executes := machine.probe.Counts().Execute; executes != executesBefore {
		test.Errorf("calls refused on the hub reached the module %d times", executes-executesBefore)
	}
	if _, runError := hub.dialer.RunCapability(context.Background(), machine.machineID, "other", "echo", json.RawMessage(`{}`)); !errors.Is(runError, ErrModuleNotReported) {
		test.Errorf("a module the agent doesn't report: %v, want ErrModuleNotReported", runError)
	}
	failures := map[string]struct {
		capability, input string
		want              error
	}{
		"a module's error":    {faultinjection.CapabilityError, `{}`, ErrModuleFailed},
		"an oversized result": {faultinjection.CapabilityOversizedOutput, `{}`, ErrResultTooLarge},
		"an invalid result":   {faultinjection.CapabilityMalformedOutput, `{"form":"wrongType"}`, ErrResultInvalid},
	}
	for name, failureCase := range failures {
		if _, runError := run(failureCase.capability, failureCase.input); !errors.Is(runError, failureCase.want) {
			test.Errorf("%s: %v, want %v", name, runError, failureCase.want)
		}
	}
}

// AC-11: the events a module emits reach the hub over the agent connection,
// are kept for the machine, and are published on its moduleEvents topic.
func TestModuleEventsReachTheHub(test *testing.T) {
	hub := startTestHub(test)
	hub.moduleSettings.set(ModuleSetting{ID: faultinjection.ModuleID, Config: json.RawMessage(`{"eventCount":3,"eventSummaryBytes":4}`), Revision: 1})
	machine := hub.enrollModuleAgent(test)
	hub.eventually(test, "the module's events were kept", func() bool {
		events, _ := hub.dialer.ModuleEvents(machine.machineID)
		return len(events) == 3
	})
	events, droppedCount := hub.dialer.ModuleEvents(machine.machineID)
	for index, event := range events {
		if event.Module != faultinjection.ModuleID || event.Event != faultinjection.FloodEvent || event.Summary != "xxxx" ||
			!event.Time.Equal(hub.clock.now()) || (index > 0 && event.ID <= events[index-1].ID) {
			test.Errorf("event %d = %+v, want the module's, at the hub's time, in order", index, event)
		}
	}
	if droppedCount != 0 {
		test.Errorf("%d events dropped, want none", droppedCount)
	}
	published := 0
	for _, recorded := range hub.livePublisher.recorded() {
		data, isEvent := recorded.data.(live.ModuleEventData)
		if recorded.topic != (live.Topic{Kind: live.ModuleEvents, MachineID: machine.machineID}) || !isEvent {
			continue
		}
		if data.Module != faultinjection.ModuleID || data.Event != faultinjection.FloodEvent || data.Time != hub.clock.now().UnixMilli() {
			test.Errorf("published %+v, want the module's event", data)
		}
		published++
	}
	if published != 3 {
		test.Errorf("%d events published, want 3", published)
	}
	if state := hub.state(test, machine.machineID); state != machines.StateUp {
		test.Errorf("the machine is %s, want up", state)
	}

	machine.agent.stop()
	hub.eventually(test, "the report is stale", func() bool {
		staleReport, _ := hub.dialer.ModuleReport(machine.machineID)
		return staleReport.Stale
	})
	if eventsAfter, _ := hub.dialer.ModuleEvents(machine.machineID); !slices.Equal(eventsAfter, events) {
		test.Errorf("events after the connection ended %+v, want those kept before", eventsAfter)
	}
}
