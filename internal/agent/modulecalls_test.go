//go:build faultinjection

package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/agent/modules"
	"elohim/internal/shared/agentprotocol"
	"elohim/sdk"
	"elohim/sdk/conformance/faultinjection"
)

// Tests for spec m1/module-sdk, task e: the agent's side of the module RPCs.
// The agent runs the fault-injection module, whose probe counts its calls.

// moduleAgent is an enrolled agent serving the fault-injection module, and a
// hub's connection to it.
type moduleAgent struct {
	client  agentprotocol.AgentClient
	probe   *faultinjection.Probe
	hub     testHub
	address string
}

// startModuleAgent serves an enrolled agent with the fault-injection module
// until the test ends, and connects to it as its hub, with the hub's limits.
func startModuleAgent(test *testing.T) moduleAgent {
	test.Helper()
	probe := faultinjection.NewProbe()
	moduleContext, endModuleCalls := context.WithCancel(context.Background())
	host := modules.New(moduleContext, map[string]sdk.Constructor{faultinjection.ModuleID: probe.Constructor()}, time.Now, discardLogger())
	hub := newTestHub(test)
	server, serverError := NewServer(enrolledState(test, hub.pin), test.TempDir(), testMachineDetails(), neverLimited(),
		NewMetricBuffer(time.Now, discardLogger()), idleUpdater(), host, endModuleCalls, time.Now, discardLogger())
	if serverError != nil {
		test.Fatal(serverError)
	}
	// Cleanups run last first: the host closes after the server has stopped.
	test.Cleanup(func() {
		endModuleCalls()
		host.Close()
		probe.Release()
	})
	running := serveUntilTestEnds(test, server)
	client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), nil), agentprotocol.HubDialOptions()...)
	return moduleAgent{client: client, probe: probe, hub: hub, address: running.address}
}

// setModules sends settings as the whole set and returns the answer.
func (agent moduleAgent) setModules(test *testing.T, settings ...*agentprotocol.ModuleSetting) []*agentprotocol.ModuleStatus {
	test.Helper()
	response, setError := agent.client.SetModules(testContext(test), &agentprotocol.SetModulesRequest{Modules: settings})
	if setError != nil {
		test.Fatal(setError)
	}
	return response.GetModules()
}

// describeModules calls DescribeModules and returns the modules it sent.
func describeModules(test *testing.T, client agentprotocol.AgentClient) []*agentprotocol.ModuleDescription {
	test.Helper()
	stream, callError := client.DescribeModules(testContext(test), &agentprotocol.DescribeModulesRequest{})
	if callError != nil {
		test.Fatal(callError)
	}
	var described []*agentprotocol.ModuleDescription
	for {
		module, receiveError := stream.Recv()
		if errors.Is(receiveError, io.EOF) {
			return described
		}
		if receiveError != nil {
			test.Fatal(receiveError)
		}
		described = append(described, module)
	}
}

// testContext returns a context that ends with the test, or after
// testTimeout.
func testContext(test *testing.T) context.Context {
	test.Helper()
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	test.Cleanup(cancel)
	return timeoutContext
}

// faultSetting enables the fault-injection module with config at revision.
func faultSetting(config string, revision uint64) *agentprotocol.ModuleSetting {
	return &agentprotocol.ModuleSetting{Id: faultinjection.ModuleID, Config: []byte(config), Revision: revision}
}

// AC-7: DescribeModules answers with each module's Describe answer, as the
// module gave it, and the availability of a Detect run for that call.
func TestDescribeModulesAnswersDescriptionAndDetection(test *testing.T) {
	agent := startModuleAgent(test)
	want, describeError := agent.probe.Constructor()().Describe(context.Background())
	if describeError != nil {
		test.Fatal(describeError)
	}
	for call := 1; call <= 2; call++ {
		detectsBefore := agent.probe.Counts().Detect
		descriptions := describeModules(test, agent.client)
		if len(descriptions) != 1 {
			test.Fatalf("call %d: %d modules described, want 1", call, len(descriptions))
		}
		described := descriptions[0]
		if described.GetId() != want.ID || described.GetTitle() != want.Title || described.GetVersion() != want.Version ||
			!bytes.Equal(described.GetConfigSchema(), want.ConfigSchema) || len(described.GetCapabilities()) != len(want.Capabilities) ||
			strings.Join(described.GetEventNames(), ",") != strings.Join(want.Events, ",") {
			test.Errorf("call %d: described %v, want %+v", call, described, want)
		}
		for capabilityIndex, capability := range described.GetCapabilities() {
			wanted := want.Capabilities[capabilityIndex]
			if capability.GetName() != wanted.Name || !bytes.Equal(capability.GetInputSchema(), wanted.InputSchema) ||
				!bytes.Equal(capability.GetOutputSchema(), wanted.OutputSchema) || capability.GetReadOnly() != wanted.ReadOnly {
				test.Errorf("call %d: capability %v, want %+v", call, capability, wanted)
			}
		}
		if !described.GetAvailable() || described.GetAvailabilityReason() != "always available" {
			test.Errorf("call %d: availability %t %q, want the module's answer", call, described.GetAvailable(), described.GetAvailabilityReason())
		}
		if detects := agent.probe.Counts().Detect - detectsBefore; detects != 1 {
			test.Errorf("call %d: Detect ran %d times, want once for the call", call, detects)
		}
	}
}

// AC-8: SetModules applies the whole set and answers with each module's
// status; the heartbeat carries every module's status; a set without the
// module disables it.
func TestSetModulesAppliesTheWholeSet(test *testing.T) {
	agent := startModuleAgent(test)
	statuses := agent.setModules(test, faultSetting(`{}`, 7))
	if len(statuses) != 1 || statuses[0].GetId() != faultinjection.ModuleID ||
		statuses[0].GetState() != agentprotocol.ModuleState_MODULE_STATE_RUNNING || statuses[0].GetRevision() != 7 {
		test.Fatalf("statuses after enabling = %v, want the module running at revision 7", statuses)
	}
	heartbeat, heartbeatError := agent.client.Heartbeat(testContext(test), &agentprotocol.HeartbeatRequest{})
	if heartbeatError != nil {
		test.Fatal(heartbeatError)
	}
	if heartbeatStatuses := heartbeat.GetModuleStatuses(); len(heartbeatStatuses) != 1 || heartbeatStatuses[0].GetState() != agentprotocol.ModuleState_MODULE_STATE_RUNNING {
		test.Errorf("heartbeat statuses = %v, want the module running", heartbeatStatuses)
	}

	if statuses := agent.setModules(test, faultSetting(`{"configure":"error"}`, 8)); len(statuses) != 1 ||
		statuses[0].GetState() != agentprotocol.ModuleState_MODULE_STATE_FAILED ||
		statuses[0].GetFailure() != agentprotocol.ModuleFailure_MODULE_FAILURE_CONFIG_REFUSED {
		test.Errorf("statuses after a refused config = %v, want it failed with configRefused", statuses)
	}

	if statuses := agent.setModules(test); len(statuses) != 0 {
		test.Errorf("statuses of an empty set = %v, want none", statuses)
	}
	heartbeat, heartbeatError = agent.client.Heartbeat(testContext(test), &agentprotocol.HeartbeatRequest{})
	if heartbeatError != nil {
		test.Fatal(heartbeatError)
	}
	if heartbeatStatuses := heartbeat.GetModuleStatuses(); len(heartbeatStatuses) != 1 || heartbeatStatuses[0].GetState() != agentprotocol.ModuleState_MODULE_STATE_DISABLED {
		test.Errorf("heartbeat statuses after an empty set = %v, want the module disabled", heartbeatStatuses)
	}
}

// Settled before tasks e and f (sizes): a set of more than 16 modules is
// refused whole, and nothing of it is applied.
func TestSetModulesRefusesMoreThanSixteen(test *testing.T) {
	agent := startModuleAgent(test)
	settings := make([]*agentprotocol.ModuleSetting, 0, agentprotocol.MaximumModulesPerSet+1)
	for range agentprotocol.MaximumModulesPerSet + 1 {
		settings = append(settings, faultSetting(`{}`, 1))
	}
	_, setError := agent.client.SetModules(testContext(test), &agentprotocol.SetModulesRequest{Modules: settings})
	if status.Code(setError) != codes.InvalidArgument {
		test.Fatalf("a set of 17: %v, want InvalidArgument", setError)
	}
	if configures := agent.probe.Counts().Configure; configures != 0 {
		test.Errorf("Configure ran %d times for a refused set", configures)
	}
}

// Settled before tasks e and f (sizes): the agent takes a message from the
// hub of up to 1 MiB, and refuses a larger one before its handler runs.
func TestAgentTakesAMessageOfUpToOneMebibyte(test *testing.T) {
	agent := startModuleAgent(test)
	// One config that fills the message, under the protocol's framing.
	fitting := faultSetting(strings.Repeat(" ", agentprotocol.MaximumHubMessageBytes-64)+"{}", 1)
	statuses := agent.setModules(test, fitting)
	if len(statuses) != 1 || statuses[0].GetFailure() != agentprotocol.ModuleFailure_MODULE_FAILURE_CONFIG_REFUSED {
		test.Errorf("statuses for a 1 MiB set = %v, want the oversized config refused by the host", statuses)
	}
	oversized := faultSetting(strings.Repeat(" ", agentprotocol.MaximumHubMessageBytes)+"{}", 2)
	// Past the hub's own send limit, which the agent's must not rely on.
	unlimited := dialAgent(test, agent.address, hubTLSConfig(test, agent.hub.presented(), nil))
	_, setError := unlimited.SetModules(testContext(test), &agentprotocol.SetModulesRequest{Modules: []*agentprotocol.ModuleSetting{oversized}})
	if status.Code(setError) != codes.ResourceExhausted {
		test.Errorf("a set over 1 MiB: %v, want ResourceExhausted", setError)
	}
	if configures := agent.probe.Counts().Configure; configures != 0 {
		test.Errorf("Configure ran %d times, want none", configures)
	}
}

// AC-10: ExecuteCapability runs a capability of a running module through
// the host, which checks input and result, and answers every failure with
// its fixed code and no text.
func TestExecuteCapabilityRunsAndAnswersFailuresWithCodes(test *testing.T) {
	agent := startModuleAgent(test)
	execute := func(module, capability, input string) *agentprotocol.ExecuteCapabilityResponse {
		test.Helper()
		response, callError := agent.client.ExecuteCapability(testContext(test),
			&agentprotocol.ExecuteCapabilityRequest{Module: module, Capability: capability, Input: []byte(input)})
		if callError != nil {
			test.Fatal(callError)
		}
		return response
	}
	if failure := execute(faultinjection.ModuleID, faultinjection.CapabilityEcho, `{"text":"hi"}`).GetFailure(); failure !=
		agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_MODULE_DISABLED {
		test.Errorf("a disabled module: %v, want MODULE_DISABLED", failure)
	}
	if executes := agent.probe.Counts().Execute; executes != 0 {
		test.Errorf("a disabled module's Execute ran %d times", executes)
	}
	agent.setModules(test, faultSetting(`{}`, 1))

	echoed := execute(faultinjection.ModuleID, faultinjection.CapabilityEcho, `{"text":"hi"}`)
	if echoed.GetFailure() != agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_UNSPECIFIED || string(echoed.GetOutput()) != `{"text":"hi"}` {
		test.Errorf("echo = %v, want the input back", echoed)
	}
	failures := map[string]struct {
		module, capability, input string
		want                      agentprotocol.CapabilityFailure
	}{
		"an unknown module":     {"other", faultinjection.CapabilityEcho, `{}`, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_UNKNOWN_MODULE},
		"an unknown capability": {faultinjection.ModuleID, "nothing", `{}`, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_UNKNOWN_CAPABILITY},
		"invalid input":         {faultinjection.ModuleID, faultinjection.CapabilityEcho, `{"text":5}`, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_INPUT_INVALID},
		"a module's error":      {faultinjection.ModuleID, faultinjection.CapabilityError, `{}`, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_MODULE_ERROR},
		"an oversized result": {
			faultinjection.ModuleID, faultinjection.CapabilityOversizedOutput, `{}`, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_OUTPUT_TOO_LARGE,
		},
		"an invalid result": {
			faultinjection.ModuleID, faultinjection.CapabilityMalformedOutput, `{"form":"wrongType"}`,
			agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_OUTPUT_INVALID,
		},
	}
	for name, failureCase := range failures {
		response := execute(failureCase.module, failureCase.capability, failureCase.input)
		if response.GetFailure() != failureCase.want || len(response.GetOutput()) != 0 {
			test.Errorf("%s: %v, want %v and no output", name, response, failureCase.want)
		}
	}

	// The hub's deadline reaches the module: a hung call is answered as timed
	// out once its grace has passed, and the module fails.
	hangContext, cancelHang := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelHang()
	_, hangError := agent.client.ExecuteCapability(hangContext,
		&agentprotocol.ExecuteCapabilityRequest{Module: faultinjection.ModuleID, Capability: faultinjection.CapabilityHang, Input: []byte(`{}`)})
	if status.Code(hangError) != codes.DeadlineExceeded {
		test.Errorf("a hung call: %v, want the hub's deadline to end it", hangError)
	}
	waitUntil(test, "the hung module has failed", func() bool {
		return execute(faultinjection.ModuleID, faultinjection.CapabilityEcho, `{}`).GetFailure() ==
			agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_MODULE_FAILED
	})
}

// AC-11: StreamModuleEvents forwards the events a module emits, stamped with
// the module; a second stream ends the first with Aborted.
func TestStreamModuleEventsForwardsTheModulesEvents(test *testing.T) {
	agent := startModuleAgent(test)
	firstStream, openError := agent.client.StreamModuleEvents(testContext(test), &agentprotocol.StreamModuleEventsRequest{})
	if openError != nil {
		test.Fatal(openError)
	}
	agent.setModules(test, faultSetting(`{"eventCount":2,"eventSummaryBytes":5}`, 1))
	for index := range 2 {
		event, receiveError := firstStream.Recv()
		if receiveError != nil {
			test.Fatal(receiveError)
		}
		if event.GetModule() != faultinjection.ModuleID || event.GetName() != faultinjection.FloodEvent || event.GetSummary() != "xxxxx" {
			test.Errorf("event %d = %v, want the module's", index, event)
		}
	}

	secondStream, openError := agent.client.StreamModuleEvents(testContext(test), &agentprotocol.StreamModuleEventsRequest{})
	if openError != nil {
		test.Fatal(openError)
	}
	if _, receiveError := firstStream.Recv(); status.Code(receiveError) != codes.Aborted {
		test.Errorf("the first stream after a second opened: %v, want Aborted", receiveError)
	}
	agent.setModules(test, faultSetting(`{"eventCount":1}`, 2))
	if event, receiveError := secondStream.Recv(); receiveError != nil || event.GetName() != faultinjection.FloodEvent {
		test.Errorf("the second stream: %v, %v, want the module's event", event, receiveError)
	}
}

// Settled in review of task e: when accepting connections fails by itself, the
// server ends the calls in its modules, so that it stops within the grace
// rather than a module's deadline, and Serve returns only once their handlers
// have, so the caller can close the module host.
func TestServeThatFailsEndsTheCallsInItsModules(test *testing.T) {
	probe := faultinjection.NewProbe()
	test.Cleanup(probe.Release)
	moduleContext, endModuleCalls := context.WithCancel(context.Background())
	defer endModuleCalls()
	host := modules.New(moduleContext, map[string]sdk.Constructor{faultinjection.ModuleID: probe.Constructor()}, time.Now, discardLogger())
	defer host.Close()
	hub := newTestHub(test)
	var runningHandlers atomic.Int32
	countHandlers := func(ctx context.Context, request any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		runningHandlers.Add(1)
		defer runningHandlers.Add(-1)
		return handler(ctx, request)
	}
	server, serverError := newServer(enrolledState(test, hub.pin), test.TempDir(), testMachineDetails(), neverLimited(),
		NewMetricBuffer(time.Now, discardLogger()), idleUpdater(), host, endModuleCalls, time.Now, discardLogger(), handshakeTimeout,
		grpc.ChainUnaryInterceptor(countHandlers))
	if serverError != nil {
		test.Fatal(serverError)
	}
	listener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if listenError != nil {
		test.Fatal(listenError)
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(context.Background(), listener) }()
	client := dialAgent(test, listener.Addr().String(), hubTLSConfig(test, hub.presented(), nil), agentprotocol.HubDialOptions()...)
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		// How it's answered doesn't matter: the agent is stopping.
		_, _ = client.SetModules(testContext(test), &agentprotocol.SetModulesRequest{
			Modules: []*agentprotocol.ModuleSetting{faultSetting(`{"configure":"hang"}`, 1)},
		})
	}()
	waitUntil(test, "Configure hangs", func() bool { return probe.Counts().Configure == 1 })

	failedAt := time.Now()
	if closeError := listener.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	if serveError := <-served; serveError == nil {
		test.Error("Serve returned nil after its listener failed")
	}
	if elapsed := time.Since(failedAt); elapsed >= shutdownGrace {
		test.Errorf("Serve took %v to stop, want less than the grace of %v", elapsed, shutdownGrace)
	}
	if running := runningHandlers.Load(); running != 0 {
		test.Errorf("%d handlers still run after Serve returned", running)
	}
	<-answered
}

// Task e: Run gives the server the agent's built-in modules, which the hub
// reaches over its connection.
func TestRunServesTheBuiltInModules(test *testing.T) {
	hub := newTestHub(test)
	stateDirectory := test.TempDir()
	if saveError := SaveState(stateDirectory, enrolledState(test, hub.pin)); saveError != nil {
		test.Fatal(saveError)
	}
	probe := faultinjection.NewProbe()
	test.Cleanup(probe.Release)
	config := RunConfig{StateDirectory: stateDirectory, ListenAddress: "127.0.0.1:0", HostRoot: test.TempDir()}
	address := startRunWithModules(test, config, &synchronizedBuffer{}, map[string]sdk.Constructor{faultinjection.ModuleID: probe.Constructor()})
	client := dialAgent(test, address, hubTLSConfig(test, hub.presented(), nil), agentprotocol.HubDialOptions()...)
	if described := describeModules(test, client); len(described) != 1 || described[0].GetId() != faultinjection.ModuleID {
		test.Errorf("described %v, want the built-in module", described)
	}
}
