//go:build faultinjection

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/extensions/agent/diagnostics"
	"elohim/internal/agent"
	"elohim/internal/agent/collector"
	"elohim/internal/agent/modules"
	"elohim/sdk"
	"elohim/sdk/conformance/faultinjection"
)

// Tests for spec m1/module-sdk, task f: the running hub's module API with a real
// agent. AC numbers refer to it.

// moduleHub is a running hub with one machine, whose agent has the modules that a
// test chooses.
type moduleHub struct {
	runningHub
	machineID string
	// dataDirectory is the hub's, which a restart keeps.
	dataDirectory string
	// metrics and moduleHost are the agent's.
	metrics    *agent.MetricBuffer
	moduleHost *modules.Host
}

// startModuleHub starts a hub and an agent with the modules that constructors
// make, and registers its machine.
func startModuleHub(test *testing.T, constructors map[string]sdk.Constructor) moduleHub {
	test.Helper()
	discardLogger := slog.New(slog.DiscardHandler)
	hub := moduleHub{
		dataDirectory: ownerOnlyDirectory(test), metrics: agent.NewMetricBuffer(time.Now, discardLogger),
		moduleHost: newModuleHost(test, constructors),
	}
	hub.runningHub = startHub(test, hub.dataDirectory, "127.0.0.1:0")
	listener, port := listenLoopback(test)
	issued := registerMachine(test, hub.address, port)
	hub.machineID = issued.MachineID
	startAgentWith(test, listener, issued, hub.metrics, agent.NewUpdater(agent.PackagingNative, nil, nil, discardLogger), hub.moduleHost)
	return hub
}

// send sends a request for a resource of the machine and returns its answer.
func (hub moduleHub) send(test *testing.T, method, resource, body string) (int, string) {
	test.Helper()
	request, requestError := http.NewRequestWithContext(context.Background(), method,
		fmt.Sprintf("http://%s/api/v1/machines/%s/%s", hub.address, hub.machineID, resource), strings.NewReader(body))
	if requestError != nil {
		test.Fatal(requestError)
	}
	request.Header.Set("Content-Type", "application/json")
	response, sendError := http.DefaultClient.Do(request)
	if sendError != nil {
		test.Fatal(sendError)
	}
	answer, readError := io.ReadAll(response.Body)
	if closeError := response.Body.Close(); readError != nil || closeError != nil {
		test.Fatal(errors.Join(readError, closeError))
	}
	return response.StatusCode, string(answer)
}

// states returns "id state" of each of the machine's modules.
func (hub moduleHub) states(test *testing.T) []string {
	test.Helper()
	_, body := hub.send(test, http.MethodGet, "modules", "")
	var list struct {
		Modules []struct {
			ID    string `json:"id"`
			State string `json:"state"`
			Stale bool   `json:"stale"`
		} `json:"modules"`
	}
	if decodeError := json.Unmarshal([]byte(body), &list); decodeError != nil {
		test.Fatalf("modules %s: %v", body, decodeError)
	}
	states := make([]string, 0, len(list.Modules))
	for _, module := range list.Modules {
		if module.Stale {
			module.State = "stale"
		}
		states = append(states, fmt.Sprintf("%s %s", module.ID, module.State))
	}
	return states
}

// waitForStates waits until the machine's modules are in these states.
func (hub moduleHub) waitForStates(test *testing.T, want ...string) {
	test.Helper()
	var states []string
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if states = hub.states(test); slices.Equal(states, want) {
			return
		}
	}
	test.Fatalf("the modules are %q, want %q; hub logs:\n%s", states, want, hub.logs.String())
}

// waitUntil waits until isMet returns true.
func waitUntil(test *testing.T, condition string, isMet func() bool) {
	test.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if isMet() {
			return
		}
	}
	test.Fatalf("not met: %s", condition)
}

// moduleActions stops the hub and returns the actions on modules that it
// audited, in order.
func (hub moduleHub) moduleActions(test *testing.T) []string {
	test.Helper()
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	var moduleActions []string
	for _, action := range auditActions(test, hub.dataDirectory) {
		if strings.HasPrefix(action, "module.") {
			moduleActions = append(moduleActions, action)
		}
	}
	return moduleActions
}

// AC-8 to AC-11, from the API to the module and back: a module is enabled, run,
// heard from and disabled, and one that misbehaves is answered for. The set is
// stored: after a restart of the hub the agent has it, without being configured
// again.
func TestRunManagesModules(test *testing.T) {
	probe := faultinjection.NewProbe()
	hub := startModuleHub(test, map[string]sdk.Constructor{faultinjection.ModuleID: probe.Constructor()})
	hub.waitForStates(test, "fault_injection disabled")
	if status, body := hub.send(test, http.MethodPut, "modules/fault_injection", `{"enabled":true,"config":{"eventCount":2,"eventSummaryBytes":3}}`); status != http.StatusOK ||
		!strings.Contains(body, `"state":"pending"`) {
		test.Errorf("enabling is %d %s, want 200 and pending", status, body)
	}
	hub.waitForStates(test, "fault_injection running")

	if status, body := hub.send(test, http.MethodPost, "modules/fault_injection/capabilities/echo", `{"text":"hi"}`); status != http.StatusOK || !strings.Contains(body, `"result":{"text":"hi"}`) {
		test.Errorf("echo is %d %s, want 200 with the text", status, body)
	}
	if status, body := hub.send(test, http.MethodPost, "modules/fault_injection/capabilities/echo", `{"text":5}`); status != http.StatusBadRequest {
		test.Errorf("echo of a number is %d %s, want 400", status, body)
	}
	if status, body := hub.send(test, http.MethodPost, "modules/fault_injection/capabilities/malformed_output", `{"form":"wrongType"}`); status != http.StatusBadGateway ||
		!strings.Contains(body, `"code":"resultInvalid"`) {
		test.Errorf("a malformed result is %d %s, want 502 resultInvalid", status, body)
	}
	waitUntil(test, "the module's two events are listed", func() bool {
		_, body := hub.send(test, http.MethodGet, "events?module=fault_injection&event=flood", "")
		return strings.Count(body, `"summary":"xxx"`) == 2
	})

	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	configuresBefore := probe.Counts().Configure
	hub.runningHub = startHub(test, hub.dataDirectory, "127.0.0.1:0")
	hub.waitForStates(test, "fault_injection running")
	if configures := probe.Counts().Configure; configures != configuresBefore {
		test.Errorf("the module was configured %d times more after the hub's restart, want its settings unchanged", configures-configuresBefore)
	}

	if status, body := hub.send(test, http.MethodPut, "modules/fault_injection", `{"enabled":false}`); status != http.StatusOK {
		test.Errorf("disabling is %d %s, want 200", status, body)
	}
	waitUntil(test, "the agent stopped the module", func() bool { return probe.Counts().ActiveStreams == 0 })
	executesBefore := probe.Counts().Execute
	if status, body := hub.send(test, http.MethodPost, "modules/fault_injection/capabilities/echo", `{}`); status != http.StatusConflict ||
		!strings.Contains(body, `"code":"moduleDisabled"`) || probe.Counts().Execute != executesBefore {
		test.Errorf("running a disabled module is %d %s, want 409 moduleDisabled and no call", status, body)
	}
	// Not echo, which is read-only.
	want := []string{"module.configured", "module.enabled", "module.capability.run", "module.disabled"}
	if audited := hub.moduleActions(test); !slices.Equal(audited, want) {
		test.Errorf("audited %q, want %q", audited, want)
	}
}

// AC-8 to AC-14, with the module that ships in every agent: diagnostics is
// offered only in developer mode. There it's enabled with a note and run, its
// test event and its heartbeat reach the API, and the end of developer mode
// stops it on the agent.
func TestRunRunsDiagnosticsInDeveloperMode(test *testing.T) {
	hub := startModuleHub(test, map[string]sdk.Constructor{
		// Without what the self-test needs, which isn't run here.
		diagnostics.ModuleID: diagnostics.New(diagnostics.Options{}),
		// An ordinary module, which shows that the hub has the agent's report
		// while diagnostics isn't listed.
		faultinjection.ModuleID: faultinjection.NewProbe().Constructor(),
	})
	hub.waitForStates(test, "fault_injection disabled")
	const enableBody, echoBody = `{"enabled":true,"config":{"note":"from the hub"}}`, `{"text":"hi"}`
	checkRefused := func() {
		test.Helper()
		for _, request := range []struct{ method, resource, body string }{
			{http.MethodPut, "modules/diagnostics", enableBody},
			{http.MethodPost, "modules/diagnostics/capabilities/echo", echoBody},
		} {
			if status, body := hub.send(test, request.method, request.resource, request.body); status != http.StatusConflict || !strings.Contains(body, `"code":"developerModeOff"`) {
				test.Errorf("%s %s is %d %s, want 409 developerModeOff", request.method, request.resource, status, body)
			}
		}
	}
	checkRefused()

	if status, body := patchSettings(test, hub.address, `{"developerMode":true}`); status != http.StatusOK {
		test.Fatalf("turning developer mode on is %d %s", status, body)
	}
	hub.waitForStates(test, "diagnostics disabled", "fault_injection disabled")
	if status, body := hub.send(test, http.MethodPut, "modules/diagnostics", enableBody); status != http.StatusOK {
		test.Fatalf("enabling diagnostics is %d %s, want 200", status, body)
	}
	hub.waitForStates(test, "diagnostics running", "fault_injection disabled")
	hub.checkDiagnosticsSection(test, true)

	if status, body := hub.send(test, http.MethodPost, "modules/diagnostics/capabilities/echo", echoBody); status != http.StatusOK ||
		!strings.Contains(body, `"result":{"note":"from the hub","text":"hi"}`) {
		test.Errorf("echo is %d %s, want 200 with the text and the note", status, body)
	}
	if status, body := hub.send(test, http.MethodPost, "modules/diagnostics/capabilities/emit_test_event", `{"message":"sent by the test"}`); status != http.StatusOK {
		test.Errorf("emit_test_event is %d %s, want 200", status, body)
	}
	waitUntil(test, "the test event is listed", func() bool {
		_, body := hub.send(test, http.MethodGet, "events?module=diagnostics&event=test", "")
		return strings.Contains(body, `"summary":"sent by the test"`)
	})
	// The agent's collector collects at once, and then only after 15 seconds.
	// Its core readers find nothing in the empty folder.
	stopCollecting := collector.Start(context.Background(), test.TempDir(), time.Now, hub.moduleHost, hub.metrics.Add, slog.New(slog.DiscardHandler))
	defer stopCollecting()
	waitUntil(test, "the heartbeat is in the metrics", func() bool {
		_, body := get(test, fmt.Sprintf("http://%s/api/v1/metrics/latest?name=diagnostics.%s", hub.address, diagnostics.HeartbeatSeries))
		return strings.Contains(body, hub.machineID) && strings.Contains(body, `"value":1}`)
	})

	if status, body := patchSettings(test, hub.address, `{"developerMode":false}`); status != http.StatusOK {
		test.Fatalf("turning developer mode off is %d %s", status, body)
	}
	hub.waitForStates(test, "fault_injection disabled")
	hub.checkDiagnosticsSection(test, false)
	checkRefused()
	waitUntil(test, "the agent stopped diagnostics", func() bool {
		return !slices.ContainsFunc(hub.moduleHost.States(), func(status modules.Status) bool { return status.State != modules.StateDisabled })
	})

	// Not echo, which is read-only.
	want := []string{"module.configured", "module.enabled", "module.capability.run", "module.disabled"}
	if audited := hub.moduleActions(test); !slices.Equal(audited, want) {
		test.Errorf("audited %q, want %q", audited, want)
	}
}

// checkDiagnosticsSection checks whether the machine's host screen has the
// section that diagnostics declares (m1/settings-screens, AC-2 and AC-10).
func (hub moduleHub) checkDiagnosticsSection(test *testing.T, want bool) {
	test.Helper()
	status, body := get(test, fmt.Sprintf("http://%s/api/v1/screens/host?machine=%s", hub.address, hub.machineID))
	if hasSection := strings.Contains(body, `"id":"diagnostics--section"`) && strings.Contains(body, `"id":"diagnostics--echo"`); status != http.StatusOK || hasSection != want {
		test.Errorf("the host screen is %d and has the diagnostics section: %v, want 200 and %v:\n%s", status, hasSection, want, body)
	}
}

// declaringModule is a module with panels of its own choosing.
type declaringModule struct {
	sdk.Module
	panels string
}

func (module declaringModule) Describe(ctx context.Context) (sdk.Description, error) {
	description, describeError := module.Module.Describe(ctx)
	description.Panels = json.RawMessage(module.panels)
	return description, describeError
}

// Spec m1/settings-screens, AC-2, AC-7 and AC-8, from a real agent to the API: a
// module whose panels are invalid runs, and says what is wrong with them; what
// is wrong with a config or an input is said at its field; and the module has
// the number of machines that it's enabled on.
func TestRunSaysWhatIsWrongWithAModule(test *testing.T) {
	hub := startModuleHub(test, map[string]sdk.Constructor{faultinjection.ModuleID: func() sdk.Module {
		return declaringModule{Module: faultinjection.NewProbe().Constructor()(), panels: `{"bogus":1}`}
	}})
	hub.waitForStates(test, "fault_injection disabled")
	checkAnswer := func(method, resource, body string, wantStatus int, want string) {
		test.Helper()
		if status, answer := hub.send(test, method, resource, body); status != wantStatus || !strings.Contains(answer, want) {
			test.Errorf("%s %s is %d %s, want %d with %s", method, resource, status, answer, wantStatus, want)
		}
	}
	checkAnswer(http.MethodPut, "modules/fault_injection", `{"enabled":true,"config":{"seriesCount":-1,"bogus":1}}`, http.StatusBadRequest,
		`"errors":[{"detail":"Unknown field.","pointer":"/config/bogus"},{"detail":"Must be at least 0.","pointer":"/config/seriesCount"}]`)
	checkAnswer(http.MethodPut, "modules/fault_injection", `{"enabled":true}`, http.StatusOK, `"stateReason":"declarationInvalid"`)
	hub.waitForStates(test, "fault_injection running")
	checkAnswer(http.MethodGet, "modules", "", http.StatusOK, `additional properties 'bogus' not allowed`)
	checkAnswer(http.MethodPost, "modules/fault_injection/capabilities/echo", `{"text":5}`, http.StatusBadRequest,
		`"errors":[{"detail":"Must be a string.","pointer":"/text"}]`)
	if status, body := get(test, fmt.Sprintf("http://%s/api/v1/modules/fault_injection", hub.address)); status != http.StatusOK || strings.TrimSpace(body) != `{"enabledMachineCount":1}` {
		test.Errorf("the module is %d %s, want it enabled on 1 machine", status, body)
	}
	if strings.Contains(hub.logs.String(), "bogus") {
		test.Errorf("the hub logged what is wrong: %s", hub.logs.String())
	}
}
