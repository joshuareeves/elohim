package modules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/agents"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/machines"
)

// newRunningModule returns a registry whose first machine runs docker with its
// latest settings, and whose dialer answers every call with an empty object.
// The audit log has two entries then.
func newRunningModule(test *testing.T) testRegistry {
	test.Helper()
	registry := newTestRegistry(test)
	registry.connect(firstMachineID, fakeModule(test, "docker", noteSchema))
	registry.mustSave(test, firstMachineID, "docker", true, `{"note":"hi"}`)
	registry.changeReport(firstMachineID, func(report *agents.ModuleReport) {
		report.Statuses = []agents.ModuleStatus{{ID: "docker", State: agents.ModuleStateRunning, Revision: 1}}
	})
	registry.dialer.run = func(context.Context, json.RawMessage) (agents.CapabilityResult, error) {
		return agents.CapabilityResult{Result: json.RawMessage(`{}`), Duration: time.Second}, nil
	}
	return registry
}

// auditedSetup is how many audit entries newRunningModule leaves.
const auditedSetup = 2

func (registry testRegistry) run(ctx context.Context, capability string) (agents.CapabilityResult, error) {
	return registry.RunCapability(ctx, firstMachineID, "docker", capability, json.RawMessage(`{"input":"typed"}`), testCaller, true)
}

// AC-10: a call reaches the dialer with its input and returns its answer. A call
// of a capability that isn't read-only is audited with the machine, the module,
// the capability and the outcome, and not the input; a read-only one isn't.
func TestCapabilityCallsAreAudited(test *testing.T) {
	registry := newRunningModule(test)
	registry.dialer.run = func(_ context.Context, input json.RawMessage) (agents.CapabilityResult, error) {
		return agents.CapabilityResult{Result: input, Duration: time.Second}, nil
	}
	for _, capability := range []string{"look", "act"} {
		answer, runError := registry.run(context.Background(), capability)
		if runError != nil || string(answer.Result) != `{"input":"typed"}` || answer.Duration != time.Second {
			test.Errorf("%s answered %+v, %v; want the dialer's answer", capability, answer, runError)
		}
	}
	checkEqual(test, "audited", registry.audited(test, auditedSetup), []string{
		`module.capability.run Host a success {"capability":"act","module":"docker"}`,
	})
}

// m2/accounts-and-sessions AC-10, Decisions: a caller who may not operate machines
// runs only what the module declares as read-only. Anything else is refused before it
// is sent or looked at, also a capability, module or machine that doesn't exist, and
// isn't audited.
func TestOnlyReadOnlyCapabilitiesRunForWhoMayNotOperate(test *testing.T) {
	registry := newRunningModule(test)
	var callCount int
	registry.dialer.run = func(context.Context, json.RawMessage) (agents.CapabilityResult, error) {
		callCount++
		return agents.CapabilityResult{Result: json.RawMessage(`{}`)}, nil
	}
	const unknownID = "cccccccccccccccccccccccccc"
	for _, refused := range []struct{ machineID, moduleID, capability string }{
		{firstMachineID, "docker", "act"}, {firstMachineID, "docker", "undeclared"}, {firstMachineID, "docker", ""},
		{firstMachineID, "docker", "LOOK"}, {firstMachineID, "unknown", "look"}, {secondMachineID, "docker", "look"},
		{unknownID, "docker", "look"},
	} {
		_, runError := registry.RunCapability(context.Background(), refused.machineID, refused.moduleID, refused.capability,
			json.RawMessage(`{}`), testCaller, false)
		if !errors.Is(runError, ErrNotReadOnly) {
			test.Errorf("%+v gives %v, want ErrNotReadOnly", refused, runError)
		}
	}
	if callCount != 0 {
		test.Errorf("%d refused calls were sent", callCount)
	}
	_, runError := registry.RunCapability(context.Background(), firstMachineID, "docker", "look", json.RawMessage(`{}`), testCaller, false)
	if runError != nil || callCount != 1 {
		test.Errorf("the read-only capability gives %v after %d calls, want it to run", runError, callCount)
	}
	checkEqual(test, "audited", registry.audited(test, auditedSetup), []string{})
}

// A call of a module that the agent doesn't report is refused with the reason, for
// a caller who may operate machines.
func TestACallOfAnUnreportedModuleIsRefused(test *testing.T) {
	registry := newRunningModule(test)
	_, runError := registry.RunCapability(context.Background(), firstMachineID, "unknown", "look", json.RawMessage(`{}`), testCaller, true)
	if _, isRefused := errors.AsType[*RefusedError](runError); !isRefused {
		test.Errorf("%v, want a *RefusedError", runError)
	}
}

// m2/accounts-and-sessions AC-10: without a caller nothing is sent, since the call
// could be audited only after it.
func TestACallWithoutACallerIsNotSent(test *testing.T) {
	registry := newRunningModule(test)
	registry.dialer.run = func(context.Context, json.RawMessage) (agents.CapabilityResult, error) {
		test.Error("the call was sent")
		return agents.CapabilityResult{}, nil
	}
	_, runError := registry.RunCapability(context.Background(), firstMachineID, "docker", "act", json.RawMessage(`{}`), audit.Caller{}, true)
	if runError == nil {
		test.Error("a call without a caller succeeds")
	}
}

// AC-10, settled: each failure of a call that was sent has its code, for the
// caller and in the audit log, which has nothing else of it.
func TestFailedCapabilityCallsAreAuditedWithTheirCode(test *testing.T) {
	failures := map[string]error{
		"timedOut": agents.ErrCapabilityTimedOut, "moduleFailed": agents.ErrModuleFailed, "resultInvalid": agents.ErrResultInvalid,
		"resultTooLarge": agents.ErrResultTooLarge, "agentRefused": agents.ErrAgentRefused, "connectionLost": agents.ErrConnectionLost,
	}
	for code, dialerError := range failures {
		registry := newRunningModule(test)
		registry.dialer.run = func(context.Context, json.RawMessage) (agents.CapabilityResult, error) {
			return agents.CapabilityResult{}, dialerError
		}
		for _, capability := range []string{"look", "act"} {
			_, runError := registry.run(context.Background(), capability)
			if failed, isFailed := errors.AsType[*CallFailedError](runError); !isFailed || string(failed.Failure) != code {
				test.Errorf("%v gives %v, want a *CallFailedError with %s", dialerError, runError, code)
			}
		}
		checkEqual(test, "audited", registry.audited(test, auditedSetup), []string{
			fmt.Sprintf(`module.capability.run Host a failure {"capability":"act","failure":%q,"module":"docker"}`, code),
		})
	}
}

// AC-10: a call whose caller went away while it ran is audited all the same.
func TestAnAbortedCapabilityCallIsAudited(test *testing.T) {
	registry := newRunningModule(test)
	requestContext, cancelRequest := context.WithCancel(context.Background())
	registry.dialer.run = func(ctx context.Context, _ json.RawMessage) (agents.CapabilityResult, error) {
		cancelRequest()
		return agents.CapabilityResult{}, fmt.Errorf("running a capability: %w", ctx.Err())
	}
	if _, runError := registry.run(requestContext, "act"); !errors.Is(runError, context.Canceled) {
		test.Errorf("the call gives %v, want the context's error", runError)
	}
	checkEqual(test, "audited", registry.audited(test, auditedSetup), []string{
		`module.capability.run Host a failure {"capability":"act","failure":"aborted","module":"docker"}`,
	})
}

// AC-9, AC-10, settled: what isn't possible now is refused with its code before
// anything is sent, and isn't audited.
func TestCapabilityCallsThatAreRefused(test *testing.T) {
	setStatus := func(state agents.ModuleState, revision uint64) func(*testing.T, testRegistry) {
		return func(_ *testing.T, registry testRegistry) {
			registry.changeReport(firstMachineID, func(report *agents.ModuleReport) {
				report.Statuses = []agents.ModuleStatus{{ID: "docker", State: state, Revision: revision}}
			})
		}
	}
	answer := func(dialerError error) func(*testing.T, testRegistry) {
		return func(_ *testing.T, registry testRegistry) {
			registry.dialer.run = func(context.Context, json.RawMessage) (agents.CapabilityResult, error) {
				return agents.CapabilityResult{}, dialerError
			}
		}
	}
	cases := map[string]struct {
		change       func(test *testing.T, registry testRegistry)
		want         Refusal
		wantRunCount int
	}{
		"the module is disabled": {
			change: func(test *testing.T, registry testRegistry) {
				registry.mustSave(test, firstMachineID, "docker", false, "")
			},
			want: RefusalDisabled,
		},
		"the machine is down": {
			change: func(_ *testing.T, registry testRegistry) {
				registry.dialer.connections[firstMachineID] = machines.Connection{}
				registry.changeReport(firstMachineID, func(report *agents.ModuleReport) { report.Stale = true })
			}, want: RefusalMachineNotUp,
		},
		"the report is from the last connection": {
			change: func(_ *testing.T, registry testRegistry) {
				registry.changeReport(firstMachineID, func(report *agents.ModuleReport) { report.Stale = true })
			}, want: RefusalNotReported,
		},
		"the agent stopped reporting the module": {
			change: func(_ *testing.T, registry testRegistry) { registry.connect(firstMachineID) }, want: RefusalNotReported,
		},
		"the agent has older settings":         {change: setStatus(agents.ModuleStateRunning, 0), want: RefusalNotApplied},
		"the agent is configuring it":          {change: setStatus(agents.ModuleStateConfiguring, 1), want: RefusalNotApplied},
		"the stored config isn't sent":         {change: misfit, want: RefusalNotApplied},
		"it's gone since":                      {change: answer(agents.ErrMachineNotUp), want: RefusalMachineNotUp, wantRunCount: 1},
		"the module isn't reported since":      {change: answer(agents.ErrModuleNotReported), want: RefusalNotReported, wantRunCount: 1},
		"the capability isn't one it has":      {change: answer(agents.ErrUnknownCapability), want: RefusalUnknownCapability, wantRunCount: 1},
		"a failed module, which isn't refused": {change: setStatus(agents.ModuleStateFailed, 1), wantRunCount: 1},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			registry := newRunningModule(test)
			testCase.change(test, registry)
			auditedBefore := len(registry.audited(test, 0))
			_, runError := registry.run(context.Background(), "act")
			if registry.dialer.runCount != testCase.wantRunCount {
				test.Errorf("the dialer was called %d times, want %d", registry.dialer.runCount, testCase.wantRunCount)
			}
			if testCase.want == "" {
				if runError != nil {
					test.Errorf("the call gives %v, want the agent's own answer for a failed module", runError)
				}
				return
			}
			if refused, isRefused := errors.AsType[*RefusedError](runError); !isRefused || refused.Refusal != testCase.want {
				test.Errorf("the call gives %v, want %s", runError, testCase.want)
			}
			checkEqual(test, "audited", registry.audited(test, auditedBefore), nil)
		})
	}

	for _, dialerError := range []error{agents.ErrInputInvalid, agents.ErrTooManyCapabilityCalls} {
		registry := newRunningModule(test)
		answer(dialerError)(test, registry)
		if _, runError := registry.run(context.Background(), "act"); !errors.Is(runError, dialerError) {
			test.Errorf("the call gives %v, want %v", runError, dialerError)
		}
		checkEqual(test, "audited", registry.audited(test, auditedSetup), nil)
	}
}

// misfit has the agent report docker with a schema that its config doesn't
// match.
func misfit(test *testing.T, registry testRegistry) {
	test.Helper()
	registry.changeReport(firstMachineID, func(report *agents.ModuleReport) {
		report.Modules = []agents.ReportedModule{fakeModule(test, "docker", `{"type":"object","additionalProperties":false}`)}
	})
}

// Settled: a call that ran and couldn't be audited fails with an error, which
// the API answers 500 and logs; if the caller has gone, nobody would, so it's
// logged here.
func TestACapabilityCallThatIsNotAuditedFails(test *testing.T) {
	registry := newRunningModule(test)
	registry.breakAuditLog(test)
	answer, runError := registry.run(context.Background(), "act")
	if runError == nil || answer.Result != nil || strings.Contains(registry.logs.String(), "wasn't audited") {
		test.Errorf("the call gives %+v, %v and logs %q; want only an error", answer, runError, registry.logs)
	}
	goneContext, cancelRequest := context.WithCancel(context.Background())
	registry.dialer.run = func(context.Context, json.RawMessage) (agents.CapabilityResult, error) {
		cancelRequest()
		return agents.CapabilityResult{}, context.Canceled
	}
	// The module's name isn't in it: it came with the request (m2/hub-image AC-4).
	wantLine := fmt.Sprintf(`"level":"ERROR","msg":"a capability call wasn't audited","machine":%q,"error":`, firstMachineID)
	if _, runError := registry.run(goneContext, "act"); runError == nil || !strings.Contains(registry.logs.String(), wantLine) {
		test.Errorf("without its caller the call gives %v and logs %q, want %s in the log", runError, registry.logs, wantLine)
	}
	if _, runError := registry.run(context.Background(), "look"); !errors.Is(runError, context.Canceled) {
		test.Errorf("a read-only call gives %v, want the dialer's answer", runError)
	}
}

// AC-8, AC-9, AC-10: a machine that isn't registered has no modules.
func TestAnUnknownMachineIsNotFound(test *testing.T) {
	registry := newRunningModule(test)
	const unknownID = "cccccccccccccccccccccccccc"
	_, listError := registry.List(context.Background(), unknownID)
	_, saveError := registry.save(unknownID, "docker", false, "")
	_, runError := registry.RunCapability(context.Background(), unknownID, "docker", "act", json.RawMessage(`{}`), testCaller, true)
	for _, failure := range []error{listError, saveError, runError} {
		if !errors.Is(failure, machines.ErrNotFound) {
			test.Errorf("%v, want machines.ErrNotFound", failure)
		}
	}
}

// AC-11, settled: the latest events, newest first, filtered by module, by event
// or by both.
func TestEventsAreFiltered(test *testing.T) {
	registry := newTestRegistry(test)
	if events := registry.Events(firstMachineID, "", ""); events == nil || len(events) != 0 {
		test.Errorf("events %v, want an empty list", events)
	}
	registry.dialer.events = []agents.ModuleEvent{
		{ID: 1, Module: "docker", Event: "started"}, {ID: 2, Module: "docker", Event: "stopped"},
		{ID: 5, Module: "core", Event: "started"}, {ID: 9, Module: "docker", Event: "started"},
	}
	for _, testCase := range []struct {
		module, event string
		want          []uint64
	}{
		{want: []uint64{9, 5, 2, 1}},
		{module: "docker", want: []uint64{9, 2, 1}},
		{event: "started", want: []uint64{9, 5, 1}},
		{module: "docker", event: "started", want: []uint64{9, 1}},
		{module: "other", want: []uint64{}},
	} {
		events := registry.Events(firstMachineID, testCase.module, testCase.event)
		ids := make([]uint64, 0, len(events))
		for _, event := range events {
			ids = append(ids, event.ID)
		}
		if !slices.Equal(ids, testCase.want) {
			test.Errorf("module %q, event %q: events %v, want %v", testCase.module, testCase.event, ids, testCase.want)
		}
	}
}
