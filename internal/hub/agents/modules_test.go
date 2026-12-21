package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"elohim/internal/agent/modules"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/live"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/screens"
	"elohim/internal/shared/agentprotocol"
	"elohim/sdk"
)

// Tests for spec m1/module-sdk, task e: the hub's side of the module RPCs,
// against agents that do what a real one never would.

// The schemas of fakeModule's one capability.
const (
	fakeInputSchema  = `{"type":"object","properties":{"text":{"type":"string"}}}`
	fakeOutputSchema = `{"type":"object","required":["text"],"properties":{"text":{"type":"string"}}}`
)

// fakeModule returns a valid description of a module with this ID, its one
// capability echo and its one event happened.
func fakeModule(id string) *agentprotocol.ModuleDescription {
	return &agentprotocol.ModuleDescription{
		Id: id, Title: "Fake module", Version: "1.0.0", ConfigSchema: []byte(`{"type":"object"}`),
		Capabilities: []*agentprotocol.ModuleCapability{{Name: "echo", InputSchema: []byte(fakeInputSchema), OutputSchema: []byte(fakeOutputSchema)}},
		EventNames:   []string{"happened"}, Available: true, AvailabilityReason: "found",
	}
}

// moduleFake is a machine whose agent is a fake one serving the module RPCs.
type moduleFake struct {
	machineID string
	fake      *fakeAgent
	port      int
	// stop ends the fake agent's server, and so the hub's connection to it.
	stop func()
}

// serveModuleFake has a fake agent, which answers heartbeats and whatever
// configure sets, take over an enrolled machine, and waits until the machine
// is up with it.
func (hub *testHub) serveModuleFake(test *testing.T, configure func(fake *fakeAgent)) moduleFake {
	test.Helper()
	enrolled := hub.enrollRealAgent(test)
	// Nothing of the real agent's connection is under way when the fake one
	// takes over: a call that its end cut off would be one more failure, and one
	// that came later one more call, than the test counts.
	hub.eventually(test, "the real agent has described its modules", func() bool {
		report, found := hub.dialer.ModuleReport(enrolled.machineID)
		return found && !report.Stale
	})
	// An attempt that finds the port closed follows the connection's end.
	unreachedBefore := hub.loggedTimes(enrolled.machineID, "the agent wasn't reached")
	fake := hub.takeOver(test, enrolled)
	hub.eventually(test, "the connection to the real agent is over", func() bool {
		return hub.loggedTimes(enrolled.machineID, "the agent wasn't reached") > unreachedBefore
	})
	fake.heartbeat = func(context.Context) error { return nil }
	configure(fake)
	machine := moduleFake{machineID: enrolled.machineID, fake: fake, port: enrolled.port}
	hub.connectModuleFake(test, &machine)
	return machine
}

// connectModuleFake serves the machine's fake agent and waits until the machine
// is up with it. The agent's calls are counted from 0 again.
func (hub *testHub) connectModuleFake(test *testing.T, machine *moduleFake) {
	test.Helper()
	listener, _ := listenOn(test, machine.port)
	machine.stop = serveFakeAgent(test, machine.fake, listener)
	hub.eventually(test, "the machine is up with the fake agent", func() bool {
		return hub.dialer.Connections()[machine.machineID].Status == machines.ConnectionUp &&
			machine.fake.callCount(agentprotocol.Agent_Heartbeat_FullMethodName) > 0
	})
}

// reconnectModuleFake ends the hub's connection to the machine's fake agent and
// waits until the machine is up on another.
func (hub *testHub) reconnectModuleFake(test *testing.T, machine *moduleFake) {
	test.Helper()
	machine.stop()
	hub.eventually(test, "the machine is down", func() bool {
		return hub.dialer.Connections()[machine.machineID].Status != machines.ConnectionUp
	})
	hub.connectModuleFake(test, machine)
}

// describing answers DescribeModules with modules.
func describing(modules ...*agentprotocol.ModuleDescription) func(stream descriptionStream) error {
	return func(stream descriptionStream) error {
		for _, module := range modules {
			if sendError := stream.Send(module); sendError != nil {
				return sendError
			}
		}
		return nil
	}
}

// scriptedAgent is a client of an agent that answers DescribeModules and
// SetModules with what the test gives it, without a connection.
type scriptedAgent struct {
	agentprotocol.AgentClient
	// describe returns the DescribeModules stream's next message.
	describe func() (*agentprotocol.ModuleDescription, error)
	// receiveCount counts the messages the hub read from it.
	receiveCount int
	// setAnswer answers SetModules.
	setAnswer *agentprotocol.SetModulesResponse
}

func (agent *scriptedAgent) DescribeModules(
	context.Context, *agentprotocol.DescribeModulesRequest, ...grpc.CallOption,
) (grpc.ServerStreamingClient[agentprotocol.ModuleDescription], error) {
	return &scriptedDescriptions{agent: agent}, nil
}

func (agent *scriptedAgent) SetModules(
	context.Context, *agentprotocol.SetModulesRequest, ...grpc.CallOption,
) (*agentprotocol.SetModulesResponse, error) {
	return agent.setAnswer, nil
}

// scriptedDescriptions is a scriptedAgent's DescribeModules stream.
type scriptedDescriptions struct {
	grpc.ClientStream
	agent *scriptedAgent
}

func (descriptions *scriptedDescriptions) Recv() (*agentprotocol.ModuleDescription, error) {
	descriptions.agent.receiveCount++
	return descriptions.agent.describe()
}

// newCheckingDialer returns a dialer that can only check modules and run their
// capabilities, as the hub does, on the clock now.
func newCheckingDialer(test *testing.T, now func() time.Time) *Dialer {
	test.Helper()
	validator := screenValidator(test)
	return &Dialer{
		now: now, machineModules: map[string]*machineModules{},
		checkModule: func(module *agentprotocol.ModuleDescription) (ReportedModule, bool) {
			return checkModuleDescription(module, validator)
		},
		checkResult: checkCapabilityResult, moduleCheckTurn: make(chan struct{}, 1), resultCheckTurn: make(chan struct{}, 1),
	}
}

// checkDescriptions returns the hub's check of an answer with modules.
func checkDescriptions(test *testing.T, modules ...*agentprotocol.ModuleDescription) describedModules {
	test.Helper()
	agent := &scriptedAgent{}
	agent.describe = func() (*agentprotocol.ModuleDescription, error) {
		if agent.receiveCount > len(modules) {
			return nil, io.EOF
		}
		return modules[agent.receiveCount-1], nil
	}
	answer, callError := newCheckingDialer(test, time.Now).receiveModuleDescriptions(context.Background(), agent, &checkingBudget{})
	if callError != nil {
		test.Fatal(callError)
	}
	return answer
}

// accepting answers SetModules with every module sent running.
func accepting(request *agentprotocol.SetModulesRequest) (*agentprotocol.SetModulesResponse, error) {
	statuses := make([]*agentprotocol.ModuleStatus, 0, len(request.GetModules()))
	for _, setting := range request.GetModules() {
		statuses = append(statuses, &agentprotocol.ModuleStatus{Id: setting.GetId(), State: agentprotocol.ModuleState_MODULE_STATE_RUNNING, Revision: setting.GetRevision()})
	}
	return &agentprotocol.SetModulesResponse{Modules: statuses}, nil
}

// Settled before tasks e and f: an agent from before modules answers
// DescribeModules with Unimplemented. It has no modules, isn't down for it,
// and is asked once per connection: nothing else of modules is called.
func TestHubAsksAnAgentFromBeforeModulesOnce(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.serveModuleFake(test, func(*fakeAgent) {})
	hub.eventually(test, "the hub has a report of no modules", func() bool {
		report, found := hub.dialer.ModuleReport(machine.machineID)
		return found && !report.Stale && len(report.Modules) == 0
	})
	for range 3 {
		hub.heartbeats.tick(test)
	}
	if calls := machine.fake.callCount(agentprotocol.Agent_DescribeModules_FullMethodName); calls != 1 {
		test.Errorf("DescribeModules called %d times, want once", calls)
	}
	for _, method := range []string{agentprotocol.Agent_SetModules_FullMethodName, agentprotocol.Agent_StreamModuleEvents_FullMethodName} {
		if calls := machine.fake.callCount(method); calls != 0 {
			test.Errorf("%s called %d times, want never", method, calls)
		}
	}
	if state := hub.state(test, machine.machineID); state != machines.StateUp {
		test.Errorf("the machine is %s, want up", state)
	}
	if _, runError := hub.dialer.RunCapability(context.Background(), machine.machineID, "fake", "echo", json.RawMessage(`{}`)); !errors.Is(runError, ErrModuleNotReported) {
		test.Errorf("a capability call: %v, want ErrModuleNotReported", runError)
	}
}

// Settled before tasks e and f: the order is DescribeModules, SetModules,
// then the event stream; a DescribeModules or SetModules that failed is made
// again at the next heartbeat, and only until one succeeds. Nothing is kept of
// a DescribeModules answer that ends with an error, and the event stream opens
// only once a set was accepted, so an event that waits in the agent is kept.
func TestFailedModuleCallsAreMadeAgainAtTheNextHeartbeat(test *testing.T) {
	hub := startTestHub(test)
	hub.moduleSettings.set(ModuleSetting{ID: "fake", Config: json.RawMessage(`{}`), Revision: 3})
	var describeFailures, setFailures atomic.Int32
	describeFailures.Store(1)
	setFailures.Store(1)
	var sent atomic.Pointer[agentprotocol.SetModulesRequest]
	var streamsBeforeTheSetWasAccepted atomic.Int64
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) {
		fake.describeModules = func(stream descriptionStream) error {
			if sendError := describing(fakeModule("fake"))(stream); sendError != nil {
				return sendError
			}
			if describeFailures.Add(-1) >= 0 {
				return status.Error(codes.Unavailable, reportSecret)
			}
			return nil
		}
		fake.setModules = func(request *agentprotocol.SetModulesRequest) (*agentprotocol.SetModulesResponse, error) {
			sent.Store(request)
			if setFailures.Add(-1) >= 0 {
				return nil, status.Error(codes.Unavailable, reportSecret)
			}
			streamsBeforeTheSetWasAccepted.Store(int64(fake.callCount(agentprotocol.Agent_StreamModuleEvents_FullMethodName)))
			return accepting(request)
		}
		fake.streamModuleEvents = func(stream grpc.ServerStreamingServer[agentprotocol.ModuleEvent]) error {
			if sendError := stream.Send(&agentprotocol.ModuleEvent{Module: "fake", Name: "happened"}); sendError != nil {
				return sendError
			}
			<-stream.Context().Done()
			return nil
		}
	})
	calls := func(method string) int { return machine.fake.callCount(method) }
	hub.eventually(test, "the first DescribeModules was made", func() bool { return calls(agentprotocol.Agent_DescribeModules_FullMethodName) == 1 })
	if setCalls := calls(agentprotocol.Agent_SetModules_FullMethodName); setCalls != 0 {
		test.Errorf("SetModules called %d times before DescribeModules was answered", setCalls)
	}
	hub.eventually(test, "the first DescribeModules failed", func() bool {
		return strings.Contains(hub.logs.String(), "asking the agent for its modules failed")
	})
	if report, _ := hub.dialer.ModuleReport(machine.machineID); !report.Stale || len(report.Modules) != 0 {
		test.Errorf("report %+v after an answer that ended with an error, want nothing of it kept", report)
	}

	hub.heartbeats.tick(test)
	hub.eventually(test, "DescribeModules was made again, then SetModules", func() bool {
		return calls(agentprotocol.Agent_DescribeModules_FullMethodName) == 2 && calls(agentprotocol.Agent_SetModules_FullMethodName) == 1
	})
	hub.heartbeats.tick(test)
	hub.eventually(test, "SetModules was made again", func() bool { return calls(agentprotocol.Agent_SetModules_FullMethodName) == 2 })
	hub.eventually(test, "the event stream is open", func() bool { return calls(agentprotocol.Agent_StreamModuleEvents_FullMethodName) == 1 })
	if streams := streamsBeforeTheSetWasAccepted.Load(); streams != 0 {
		test.Errorf("%d event streams opened before a set was accepted", streams)
	}
	hub.eventually(test, "the event that waited in the agent is kept", func() bool {
		events, droppedCount := hub.dialer.ModuleEvents(machine.machineID)
		return len(events) == 1 && droppedCount == 0
	})
	request := sent.Load()
	if len(request.GetModules()) != 1 || request.GetModules()[0].GetId() != "fake" || request.GetModules()[0].GetRevision() != 3 ||
		string(request.GetModules()[0].GetConfig()) != `{}` {
		test.Errorf("sent %v, want the source's set", request.GetModules())
	}

	hub.heartbeats.tick(test)
	hub.heartbeats.tick(test)
	if describeCalls, setCalls := calls(agentprotocol.Agent_DescribeModules_FullMethodName), calls(agentprotocol.Agent_SetModules_FullMethodName); describeCalls != 2 || setCalls != 2 {
		test.Errorf("after both succeeded: DescribeModules %d and SetModules %d calls, want 2 each", describeCalls, setCalls)
	}
	if strings.Contains(hub.logs.String(), reportSecret) {
		test.Error("the agent's status text is in the hub's log")
	}

	// A signal sends the whole set again, as the source has it then.
	hub.moduleSettings.set()
	hub.dialer.SendModules(machine.machineID)
	hub.eventually(test, "the new set was sent", func() bool {
		return calls(agentprotocol.Agent_SetModules_FullMethodName) == 3 && len(sent.Load().GetModules()) == 0
	})
}

// Settled in review of task e: a DescribeModules that fails after one was
// answered on the connection, whatever its code, doesn't hold back a changed
// set, and leaves the report as it was.
func TestAFailingRepeatOfDescribeModulesDoesNotHoldBackTheSet(test *testing.T) {
	for _, code := range []codes.Code{codes.Unavailable, codes.Unimplemented} {
		test.Run(code.String(), func(test *testing.T) {
			hub := startTestHub(test)
			hub.moduleSettings.set(ModuleSetting{ID: "fake", Config: json.RawMessage(`{}`), Revision: 1})
			var describeCount atomic.Int32
			var lastSetSize atomic.Int64
			machine := hub.serveModuleFake(test, func(fake *fakeAgent) {
				fake.describeModules = func(stream descriptionStream) error {
					if describeCount.Add(1) > 1 {
						return status.Error(code, reportSecret)
					}
					return describing(fakeModule("fake"))(stream)
				}
				fake.setModules = func(request *agentprotocol.SetModulesRequest) (*agentprotocol.SetModulesResponse, error) {
					lastSetSize.Store(int64(len(request.GetModules())))
					return accepting(request)
				}
			})
			setCalls := func() int { return machine.fake.callCount(agentprotocol.Agent_SetModules_FullMethodName) }
			hub.eventually(test, "the first set was sent", func() bool { return setCalls() == 1 })
			hub.describeTicks.tick(test)
			hub.eventually(test, "DescribeModules failed", func() bool { return describeCount.Load() == 2 })

			hub.moduleSettings.set()
			hub.dialer.SendModules(machine.machineID)
			hub.eventually(test, "the disabled module's set was sent", func() bool { return setCalls() == 2 && lastSetSize.Load() == 0 })
			if report, _ := hub.dialer.ModuleReport(machine.machineID); report.Stale || len(report.Modules) != 1 {
				test.Errorf("report %+v, want the first answer's", report)
			}
			hub.heartbeats.tick(test)
			hub.eventually(test, "DescribeModules was made again at the heartbeat", func() bool { return describeCount.Load() >= 3 })
		})
	}
}

// Settled before tasks e and f: SendModules is latest-wins. Signals that come
// while the hub is sending a set are one more send, of the newest set.
func TestSeveralSendModulesSignalsAreOneSend(test *testing.T) {
	hub := startTestHub(test)
	release := make(chan struct{})
	var setCount atomic.Int32
	var lastRevision atomic.Uint64
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) {
		fake.describeModules = describing(fakeModule("fake"))
		fake.setModules = func(request *agentprotocol.SetModulesRequest) (*agentprotocol.SetModulesResponse, error) {
			if setCount.Add(1) == 1 {
				<-release
			}
			for _, setting := range request.GetModules() {
				lastRevision.Store(setting.GetRevision())
			}
			return accepting(request)
		}
	})
	hub.eventually(test, "the first set is being sent", func() bool { return setCount.Load() == 1 })
	const signalCount = 5
	for revision := range uint64(signalCount) {
		hub.moduleSettings.set(ModuleSetting{ID: "fake", Config: json.RawMessage(`{}`), Revision: revision + 1})
		hub.dialer.SendModules(machine.machineID)
	}
	close(release)
	hub.eventually(test, "the newest set was sent", func() bool { return lastRevision.Load() == signalCount })
	// Each has the connection look for a signal again.
	for range signalCount {
		hub.heartbeats.tick(test)
	}
	if sends := setCount.Load(); sends != 2 {
		test.Errorf("SetModules called %d times, want one for all the signals after the first set", sends)
	}
}

// AC-11 and settled in review of task e (events): the modules whose events are
// kept change the moment a set is sent. While its answer is pending, an event
// from a module just enabled is kept, and one from a module just left out is
// dropped.
func TestEventsAreKeptByTheSetSentBeforeItsAnswer(test *testing.T) {
	hub := startTestHub(test)
	hub.moduleSettings.set(ModuleSetting{ID: "disabled_later", Config: json.RawMessage(`{}`), Revision: 1})
	secondSetArrived, answerSecondSet := make(chan struct{}), make(chan struct{})
	defer close(answerSecondSet)
	eventsToSend := make(chan *agentprotocol.ModuleEvent)
	var setCount atomic.Int32
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) {
		fake.describeModules = describing(fakeModule("disabled_later"), fakeModule("enabled_later"))
		fake.setModules = func(request *agentprotocol.SetModulesRequest) (*agentprotocol.SetModulesResponse, error) {
			if setCount.Add(1) == 2 {
				close(secondSetArrived)
				<-answerSecondSet
			}
			return accepting(request)
		}
		fake.streamModuleEvents = func(stream grpc.ServerStreamingServer[agentprotocol.ModuleEvent]) error {
			for {
				select {
				case event := <-eventsToSend:
					if sendError := stream.Send(event); sendError != nil {
						return sendError
					}
				case <-stream.Context().Done():
					return nil
				}
			}
		}
	})
	sendEvent := func(moduleID string) {
		test.Helper()
		select {
		case eventsToSend <- &agentprotocol.ModuleEvent{Module: moduleID, Name: "happened"}:
		case <-time.After(testTimeout):
			test.Fatal("no event stream took the event")
		}
	}
	sendEvent("disabled_later")
	hub.eventually(test, "the enabled module's event is kept", func() bool {
		events, _ := hub.dialer.ModuleEvents(machine.machineID)
		return len(events) == 1
	})

	hub.moduleSettings.set(ModuleSetting{ID: "enabled_later", Config: json.RawMessage(`{}`), Revision: 1})
	hub.dialer.SendModules(machine.machineID)
	select {
	case <-secondSetArrived:
	case <-time.After(testTimeout):
		test.Fatal("the second set wasn't sent")
	}
	sendEvent("disabled_later")
	sendEvent("enabled_later")
	hub.eventually(test, "the hub took both events", func() bool {
		events, droppedCount := hub.dialer.ModuleEvents(machine.machineID)
		return uint64(len(events))+droppedCount == 3
	})
	events, droppedCount := hub.dialer.ModuleEvents(machine.machineID)
	if droppedCount != 1 || len(events) != 2 || events[1].Module != "enabled_later" {
		test.Errorf("kept %+v and dropped %d, want the left-out module's event dropped and the enabled one's kept", events, droppedCount)
	}
}

// machineStateEvents returns how many events were published on the machine's
// machineState topic.
func machineStateEvents(publisher *recordingPublisher, machineID string) int {
	eventCount := 0
	for _, event := range publisher.recorded() {
		if event.topic == (live.Topic{Kind: live.MachineState, MachineID: machineID}) && event.data == any(live.ChangeData{}) {
			eventCount++
		}
	}
	return eventCount
}

// Settled before tasks e and f (states): a changed state, failure or revision
// of a module, from a heartbeat or a SetModules answer, is published on the
// machine's machineState topic. An answer that changes none of them, or only
// the count of dropped events, isn't.
func TestAChangedModuleStatusIsPublished(test *testing.T) {
	const (
		running = agentprotocol.ModuleState_MODULE_STATE_RUNNING
		failed  = agentprotocol.ModuleState_MODULE_STATE_FAILED
	)
	publisher := &recordingPublisher{}
	settings := &testModuleSettings{}
	settings.set(ModuleSetting{ID: "fake", Config: json.RawMessage(`{}`), Revision: 3})
	dialer := &Dialer{now: time.Now, livePublisher: publisher, moduleSettings: settings, machineModules: map[string]*machineModules{}}
	logger := slog.New(slog.DiscardHandler)
	steps := []struct {
		name string
		// isSetAnswer says the status is SetModules' answer, not a
		// heartbeat's.
		isSetAnswer bool
		reported    []*agentprotocol.ModuleStatus
		isChange    bool
	}{
		{"a heartbeat without modules", false, nil, false},
		{"the first status", false, []*agentprotocol.ModuleStatus{{Id: "fake", State: running, Revision: 1}}, true},
		{"the same", false, []*agentprotocol.ModuleStatus{{Id: "fake", State: running, Revision: 1}}, false},
		{"more events dropped", false, []*agentprotocol.ModuleStatus{{Id: "fake", State: running, Revision: 1, DroppedEventCount: 9}}, false},
		{"another revision", false, []*agentprotocol.ModuleStatus{{Id: "fake", State: running, Revision: 2, DroppedEventCount: 9}}, true},
		{"another state", false, []*agentprotocol.ModuleStatus{
			{Id: "fake", State: failed, Failure: agentprotocol.ModuleFailure_MODULE_FAILURE_CRASHED, Revision: 2},
		}, true},
		{"another failure", false, []*agentprotocol.ModuleStatus{
			{Id: "fake", State: failed, Failure: agentprotocol.ModuleFailure_MODULE_FAILURE_PANICKED, Revision: 2},
		}, true},
		{"a set's answer", true, []*agentprotocol.ModuleStatus{{Id: "fake", State: running, Revision: 3}}, true},
		{"the same set's answer", true, []*agentprotocol.ModuleStatus{{Id: "fake", State: running, Revision: 3}}, false},
		{"a set's answer with more events dropped", true, []*agentprotocol.ModuleStatus{{Id: "fake", State: running, Revision: 3, DroppedEventCount: 1}}, false},
		{"another module instead", false, []*agentprotocol.ModuleStatus{{Id: "other", State: running, Revision: 3}}, true},
		{"no module any more", false, nil, true},
	}
	for _, step := range steps {
		eventsBefore := machineStateEvents(publisher, "machine")
		if step.isSetAnswer {
			agent := &scriptedAgent{setAnswer: &agentprotocol.SetModulesResponse{Modules: step.reported}}
			if !dialer.setModules(context.Background(), agent, "machine", dialer.machineModulesOf("machine"), logger) {
				test.Errorf("%s: SetModules failed", step.name)
			}
		} else {
			dialer.recordModuleStatuses("machine", step.reported, logger)
		}
		published := machineStateEvents(publisher, "machine") - eventsBefore
		if step.isChange && published != 1 {
			test.Errorf("%s: %d events published, want one", step.name, published)
		}
		if !step.isChange && published != 0 {
			test.Errorf("%s: %d events published, want none", step.name, published)
		}
	}
	if total := len(publisher.recorded()); total != machineStateEvents(publisher, "machine") {
		test.Errorf("%d events published in all, want only those on the machine's topic", total)
	}
}

// Settled before tasks e and f: when the hub can't read the set to send, it
// sends nothing and reads it again at the next heartbeat.
func TestHubReadsTheSetAgainWhenReadingItFailed(test *testing.T) {
	hub := startTestHub(test)
	readsBefore := 0
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) {
		fake.describeModules = describing(fakeModule("fake"))
		fake.setModules = accepting
		// The real agent the fake took over from read it already.
		hub.moduleSettings.failWith(errors.New("the store is unavailable"))
		readsBefore = hub.moduleSettings.reads()
	})
	hub.eventually(test, "the hub read the set", func() bool { return hub.moduleSettings.reads() == readsBefore+1 })
	if calls := machine.fake.callCount(agentprotocol.Agent_SetModules_FullMethodName); calls != 0 {
		test.Errorf("SetModules called %d times without a set", calls)
	}
	hub.moduleSettings.failWith(nil)
	hub.heartbeats.tick(test)
	hub.eventually(test, "the set was read again and sent", func() bool {
		return hub.moduleSettings.reads() == readsBefore+2 && machine.fake.callCount(agentprotocol.Agent_SetModules_FullMethodName) == 1
	})
}

// Settled before tasks e and f (a hostile DescribeModules answer): each
// module is checked on its own and one that fails is refused, by ID, while
// the others are kept; no text of the answer reaches the log.
func TestHubRefusesAHostileModuleAndKeepsTheOthers(test *testing.T) {
	hub := startTestHub(test)
	hostile := fakeModule("hostile")
	hostile.Title = reportSecret + "\u202e"
	badReason := fakeModule("unshowable")
	badReason.AvailabilityReason = reportSecret + "\x1b[31m"
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) {
		fake.describeModules = describing(fakeModule("fake"), hostile, badReason, fakeModule("Not-An-ID-"+reportSecret))
	})
	hub.eventually(test, "the hub has the fake agent's report", func() bool {
		report, found := hub.dialer.ModuleReport(machine.machineID)
		return found && !report.Stale
	})
	report, _ := hub.dialer.ModuleReport(machine.machineID)
	if len(report.Modules) != 2 || report.Modules[0].ID != "fake" || report.Modules[1].ID != "unshowable" {
		test.Fatalf("kept %+v, want fake and unshowable", report.Modules)
	}
	if reason := report.Modules[1].AvailabilityReason; reason != unavailableReasonHidden {
		test.Errorf("an unshowable reason is kept as %q, want the hub's own", reason)
	}
	if len(report.Refused) != 1 || report.Refused[0] != (RefusedModule{ID: "hostile", Reason: ModuleRefusalDescriptionInvalid}) {
		test.Errorf("refused %+v, want hostile", report.Refused)
	}
	if strings.Contains(hub.logs.String(), reportSecret) {
		test.Error("the agent's text is in the hub's log")
	}
}

// Settled before tasks e and f (a hostile DescribeModules answer): repeated
// IDs, core or more than 16 modules refuse the whole answer; kept schemas are
// re-encoded from one parse. Panels are too: package screens tests that.
func TestCheckModuleDescriptions(test *testing.T) {
	tooMany := make([]*agentprotocol.ModuleDescription, 0, agentprotocol.MaximumReportedModules+1)
	for index := range agentprotocol.MaximumReportedModules + 1 {
		tooMany = append(tooMany, fakeModule(fmt.Sprintf("module_%d", index)))
	}
	wholeRefusals := map[string][]*agentprotocol.ModuleDescription{
		rejectionTooManyModules: tooMany,
		rejectionCoreModule:     {fakeModule("fake"), fakeModule(sdk.CoreModuleID)},
		rejectionRepeatedModule: {fakeModule("fake"), fakeModule("other"), fakeModule("fake")},
	}
	for want, described := range wholeRefusals {
		answer := checkDescriptions(test, described...)
		if answer.rejection != want || len(answer.reported) != 0 || len(answer.refused) != 0 {
			test.Errorf("%s: kept %d, refused %d, rejection %q", want, len(answer.reported), len(answer.refused), answer.rejection)
		}
	}
	if answer := checkDescriptions(test, tooMany[:agentprotocol.MaximumReportedModules]...); len(answer.reported) != agentprotocol.MaximumReportedModules {
		test.Errorf("16 modules: kept %d, want all", len(answer.reported))
	}

	spaced := fakeModule("spaced")
	spaced.ConfigSchema = []byte(" {\n \"type\" : \"object\", \"description\": \"<&>\" } ")
	answer := checkDescriptions(test, spaced)
	reported := answer.reported
	if answer.rejection != "" || len(answer.refused) != 0 || len(reported) != 1 {
		test.Fatalf("kept %d, refused %v, rejection %q; want it kept", len(reported), answer.refused, answer.rejection)
	}
	if schema := string(reported[0].ConfigSchema); schema != `{"description":"<&>","type":"object"}` {
		test.Errorf("config schema kept as %s", schema)
	}
	if input := string(reported[0].Capabilities[0].InputSchema); input != `{"properties":{"text":{"type":"string"}},"type":"object"}` {
		test.Errorf("input schema kept as %s", input)
	}

	withReference := fakeModule("referencing")
	withReference.ConfigSchema = []byte(`{"type":"object","$ref":"https://example.com/schema"}`)
	if answer := checkDescriptions(test, withReference); len(answer.refused) != 1 {
		test.Errorf("a schema with a reference: refused %v, want it refused", answer.refused)
	}
}

// boundPanels is a declaration within fakeModule's scope: its own capability,
// if that is read-only, and its own event.
const boundPanels = `{"section":{"title":"Fake","group":"host","panels":[{
	"id":"echo","type":"stat","layout":{"span":4},
	"binding":{"kind":"capability","module":"fake","capability":"echo","machine":{"route":"machineId"}},
	"live":{"topic":"moduleEvents","machine":{"route":"machineId"},"module":"fake","event":"happened"}
}]}}`

// Spec m1/settings-screens, AC-2, settled: the hub checks each module's panels
// against the screen format and what the module declares. It keeps what is
// wrong with them, at most 4 KiB of it, beside the module, which isn't refused.
// A module without panels has no problem; one whose panels aren't one JSON value
// is refused.
func TestModulePanelsAreCheckedByTheScreenValidator(test *testing.T) {
	describe := func(panels string, isReadOnly bool) *agentprotocol.ModuleDescription {
		module := fakeModule("fake")
		module.Panels = []byte(panels)
		module.Capabilities[0].ReadOnly = isReadOnly
		return module
	}
	for name, testCase := range map[string]struct {
		module *agentprotocol.ModuleDescription
		// wantProblem is in the problem; "" is none.
		wantProblem string
	}{
		"no panels":                    {describe("", true), ""},
		"panels within its scope":      {describe(boundPanels, true), ""},
		"panels that change something": {describe(boundPanels, false), "isn't read-only"},
		"no declaration":               {describe(`{"bogus":1}`, true), "'bogus'"},
		"null":                         {describe(`null`, true), "want object"},
		"more to say than fits":        {describe(`{"`+strings.Repeat("x", 60000)+`":1}`, true), "(cut)"},
	} {
		answer := checkDescriptions(test, testCase.module)
		if len(answer.reported) != 1 || len(answer.refused) != 0 {
			test.Errorf("%s: kept %d and refused %v, want it kept", name, len(answer.reported), answer.refused)
			continue
		}
		problem := answer.reported[0].DeclarationProblem
		if !strings.Contains(problem, testCase.wantProblem) || (problem == "") != (testCase.wantProblem == "") || len(problem) > 4096 {
			test.Errorf("%s: the problem is %.300q, want one with %q within 4 KiB", name, problem, testCase.wantProblem)
		}
		isServed := strings.Contains(string(screens.HostScreen([]screens.ModulePanels{answer.reported[0].Panels})), `"fake--echo"`)
		if wantServed := string(testCase.module.GetPanels()) == boundPanels && problem == ""; isServed != wantServed {
			test.Errorf("%s: its panels are served: %v, want %v", name, isServed, wantServed)
		}
	}
	for _, panels := range []string{`{"bogus"`, `{"bogus":1,"bogus":2}`, `"` + strings.Repeat("x", sdk.MaximumPanelsSize) + `"`} {
		if answer := checkDescriptions(test, describe(panels, true)); len(answer.reported) != 0 || len(answer.refused) != 1 {
			test.Errorf("panels %.30s: kept %d modules, want it refused", panels, len(answer.reported))
		}
	}
}

// Spec m1/settings-screens, AC-2, settled: a module with an invalid declaration
// is in the report of a connected agent, and nothing of what is wrong with it is
// logged or audited.
func TestAnInvalidDeclarationIsReportedAndNotLogged(test *testing.T) {
	hub := startTestHub(test)
	module := fakeModule("fake")
	module.Panels = fmt.Appendf(nil, `{%q:1}`, reportSecret)
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) { fake.describeModules = describing(module) })
	hub.eventually(test, "the hub has the fake agent's report", func() bool {
		report, found := hub.dialer.ModuleReport(machine.machineID)
		return found && !report.Stale
	})
	report, _ := hub.dialer.ModuleReport(machine.machineID)
	if len(report.Modules) != 1 || !strings.Contains(report.Modules[0].DeclarationProblem, reportSecret) {
		test.Fatalf("the report is %+v, want the module with its declaration's problem", report)
	}
	if strings.Contains(hub.logs.String(), reportSecret) {
		test.Error("the declaration's problem is in the hub's log")
	}
	records, readError := hub.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		test.Fatal(readError)
	}
	if strings.Contains(fmt.Sprint(records), reportSecret) {
		test.Error("the declaration's problem is in the audit log")
	}
}

// Settled in review of task e: an agent that never stops sending modules is
// cut off. The hub reads 17 messages, refuses the answer whole, and ends the
// call; the machine stays up.
func TestHubStopsReadingAnEndlessModuleAnswer(test *testing.T) {
	agent := &scriptedAgent{}
	agent.describe = func() (*agentprotocol.ModuleDescription, error) {
		// So that a hub that reads on fails the test, and not the machine.
		if agent.receiveCount > 1000 {
			return nil, errors.New("the hub read 1,000 messages")
		}
		return fakeModule(fmt.Sprintf("module_%d", agent.receiveCount)), nil
	}
	answer, callError := newCheckingDialer(test, time.Now).receiveModuleDescriptions(context.Background(), agent, &checkingBudget{})
	if callError != nil || answer.rejection != rejectionTooManyModules || len(answer.reported) != 0 {
		test.Fatalf("answer refused for %q with %d modules kept, %v; want it refused whole", answer.rejection, len(answer.reported), callError)
	}
	if agent.receiveCount != agentprotocol.MaximumReportedModules+1 {
		test.Errorf("the hub read %d messages, want 17", agent.receiveCount)
	}

	hub := startTestHub(test)
	hasEnded := make(chan struct{})
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) {
		fake.describeModules = func(stream descriptionStream) error {
			defer close(hasEnded)
			for moduleNumber := 0; ; moduleNumber++ {
				if sendError := stream.Send(fakeModule(fmt.Sprintf("module_%d", moduleNumber))); sendError != nil {
					return sendError
				}
			}
		}
	})
	hub.eventually(test, "the hub has the refused answer", func() bool {
		report, found := hub.dialer.ModuleReport(machine.machineID)
		return found && !report.Stale && len(report.Modules) == 0 && strings.Contains(hub.logs.String(), rejectionTooManyModules)
	})
	select {
	case <-hasEnded:
	case <-time.After(describeModulesTimeout / 2):
		test.Error("the hub didn't end the call before its deadline")
	}
	if state := hub.state(test, machine.machineID); state != machines.StateUp {
		test.Errorf("the machine is %s, want up", state)
	}
}

// allocatedBytes returns how many bytes run allocates.
func allocatedBytes(run func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	run()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// Settled in review of task e: a message full of empty capabilities, the most
// that decoding makes of one within the size limit, takes a bounded amount of
// memory, and the hub counts them before it allocates anything for them. The
// module is refused, by ID, and the others kept.
func TestAMessageFullOfEmptyCapabilitiesTakesBoundedMemory(test *testing.T) {
	const megabyte = 1 << 20
	full := &agentprotocol.ModuleDescription{Id: "hostile"}
	// An empty capability takes a tag and a length of one byte each.
	remainingBytes := agentprotocol.MaximumModuleDescriptionBytes - proto.Size(full)
	for range remainingBytes / 2 {
		full.Capabilities = append(full.Capabilities, &agentprotocol.ModuleCapability{})
	}
	encoded, encodeError := proto.Marshal(full)
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	decoded := &agentprotocol.ModuleDescription{}
	decodeBytes := allocatedBytes(func() {
		if decodeError := proto.Unmarshal(encoded, decoded); decodeError != nil {
			test.Fatal(decodeError)
		}
	})
	if decodeBytes > 32*megabyte {
		test.Errorf("decoding the message allocated %d bytes, want at most 32 MiB", decodeBytes)
	}
	screenValidator(test) // so that compiling it isn't counted
	var answer describedModules
	checkBytes := allocatedBytes(func() { answer = checkDescriptions(test, decoded) })
	if len(answer.refused) != 1 || checkBytes > megabyte {
		test.Errorf("checking it: refused %v, %d bytes allocated; want it refused within 1 MiB", answer.refused, checkBytes)
	}

	hub := startTestHub(test)
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) { fake.describeModules = describing(full, fakeModule("fake")) })
	hub.eventually(test, "the hub has the fake agent's report", func() bool {
		report, found := hub.dialer.ModuleReport(machine.machineID)
		return found && !report.Stale
	})
	report, _ := hub.dialer.ModuleReport(machine.machineID)
	if len(report.Modules) != 1 || report.Modules[0].ID != "fake" || len(report.Refused) != 1 || report.Refused[0].ID != "hostile" {
		test.Errorf("kept %v and refused %v, want fake kept and hostile refused", report.Modules, report.Refused)
	}

	tooManyEvents := fakeModule("hostile")
	tooManyEvents.EventNames = make([]string, sdk.MaximumEvents+1)
	if answer := checkDescriptions(test, tooManyEvents); len(answer.refused) != 1 {
		test.Error("a module with 65 event names was taken")
	}
}

// Settled before tasks e and f: module statuses are checked like the rest of
// an agent's answers.
func TestCheckModuleStatuses(test *testing.T) {
	running := func(id string) *agentprotocol.ModuleStatus {
		return &agentprotocol.ModuleStatus{Id: id, State: agentprotocol.ModuleState_MODULE_STATE_RUNNING, Revision: 2}
	}
	tooMany := make([]*agentprotocol.ModuleStatus, 0, agentprotocol.MaximumReportedModules+1)
	for index := range agentprotocol.MaximumReportedModules + 1 {
		tooMany = append(tooMany, running(fmt.Sprintf("module_%d", index)))
	}
	if _, isValid := checkModuleStatuses(tooMany); isValid {
		test.Error("17 statuses were taken")
	}
	if _, isValid := checkModuleStatuses([]*agentprotocol.ModuleStatus{running("fake"), running("fake")}); isValid {
		test.Error("an ID twice was taken")
	}
	statuses, isValid := checkModuleStatuses([]*agentprotocol.ModuleStatus{
		running("fake"),
		running(sdk.CoreModuleID),
		running("Bad ID"),
		{Id: "unknown_state", State: agentprotocol.ModuleState(99)},
		{Id: "unspecified_state"},
		{Id: "failed", State: agentprotocol.ModuleState_MODULE_STATE_FAILED, Failure: agentprotocol.ModuleFailure_MODULE_FAILURE_TIMED_OUT},
		{Id: "failed_other", State: agentprotocol.ModuleState_MODULE_STATE_FAILED, Failure: agentprotocol.ModuleFailure(99)},
		{Id: "running_failure", State: agentprotocol.ModuleState_MODULE_STATE_RUNNING, Failure: agentprotocol.ModuleFailure_MODULE_FAILURE_PANICKED},
	})
	want := []ModuleStatus{
		{ID: "fake", State: ModuleStateRunning, Revision: 2},
		{ID: "failed", State: ModuleStateFailed, Failure: ModuleFailureTimedOut},
		{ID: "failed_other", State: ModuleStateFailed, Failure: ModuleFailureOther},
		{ID: "running_failure", State: ModuleStateRunning},
	}
	if !isValid || fmt.Sprint(statuses) != fmt.Sprint(want) {
		test.Errorf("statuses %+v, want %+v", statuses, want)
	}
}

// eventDialer returns a dialer with what takeModuleEvent needs, on clock, and
// the machine "machine", whose agent reports the module fake, which is in the
// set the hub sent.
func eventDialer(test *testing.T, clock *testClock) (*Dialer, *machineModules, *recordingPublisher) {
	test.Helper()
	publisher := &recordingPublisher{}
	dialer := &Dialer{now: clock.now, livePublisher: publisher, machineModules: map[string]*machineModules{}}
	known := dialer.machineModulesOf("machine")
	known.keepDescription(clock.now(), checkDescriptions(test, fakeModule("fake")).reported, nil)
	known.markSent(map[string]struct{}{"fake": {}})
	return dialer, known, publisher
}

// AC-11 and settled before tasks e and f (events): an event is dropped and
// counted, never truncated, from a module not in the last set sent, with
// a name it doesn't declare, or with a summary over 256 bytes or holding a
// control character. The agent's own series-limit event is kept.
func TestHubDropsAnEventThatFailsItsChecks(test *testing.T) {
	clock := &testClock{current: time.Now()}
	dialer, known, publisher := eventDialer(test, clock)
	logger := slog.New(slog.DiscardHandler)
	dropped := map[string]*agentprotocol.ModuleEvent{
		"a module not in the set":  {Module: "other", Name: "happened"},
		"an undeclared name":       {Module: "fake", Name: "undeclared"},
		"a long summary":           {Module: "fake", Name: "happened", Summary: strings.Repeat("x", sdk.MaximumEventSummarySize+1)},
		"a control character":      {Module: "fake", Name: "happened", Summary: "line\nbreak"},
		"a core event of a module": {Module: sdk.CoreModuleID, Name: "happened"},
	}
	for _, event := range dropped {
		dialer.takeModuleEvent("machine", known, event, logger)
	}
	kept := []*agentprotocol.ModuleEvent{
		{Module: "fake", Name: "happened", Summary: strings.Repeat("x", sdk.MaximumEventSummarySize)},
		{Module: sdk.CoreModuleID, Name: modules.SeriesLimitEvent, Summary: "The module fake has more series than fit."},
	}
	for _, event := range kept {
		dialer.takeModuleEvent("machine", known, event, logger)
	}
	events, droppedCount := dialer.ModuleEvents("machine")
	if droppedCount != uint64(len(dropped)) {
		test.Errorf("%d dropped, want %d", droppedCount, len(dropped))
	}
	if len(events) != len(kept) {
		test.Fatalf("kept %+v, want %d events", events, len(kept))
	}
	for index, event := range events {
		if event.Module != kept[index].GetModule() || event.Event != kept[index].GetName() || event.Summary != kept[index].GetSummary() {
			test.Errorf("kept %+v, want %v", event, kept[index])
		}
	}
	if recorded := publisher.recorded(); len(recorded) != len(kept) || recorded[0].topic != (live.Topic{Kind: live.ModuleEvents, MachineID: "machine"}) {
		test.Errorf("published %+v, want the kept events on the machine's topic", recorded)
	}
}

// Settled before tasks e and f (events): the hub keeps at most 20 events a
// second per machine, and the latest 100, numbered in order across machines.
func TestHubKeepsTheLatestHundredEventsAtTwentyASecond(test *testing.T) {
	clock := &testClock{current: time.Now()}
	dialer, known, _ := eventDialer(test, clock)
	logger := slog.New(slog.DiscardHandler)
	takeEvents := func(count int) {
		for index := range count {
			dialer.takeModuleEvent("machine", known, &agentprotocol.ModuleEvent{Module: "fake", Name: "happened", Summary: fmt.Sprint(index)}, logger)
		}
	}
	takeEvents(moduleEventBurst + 5)
	if events, droppedCount := dialer.ModuleEvents("machine"); len(events) != moduleEventBurst || droppedCount != 5 {
		test.Errorf("at once: %d kept and %d dropped, want %d and 5", len(events), droppedCount, moduleEventBurst)
	}
	for range 10 {
		clock.advance(time.Second)
		takeEvents(moduleEventsPerSecond)
	}
	events, droppedCount := dialer.ModuleEvents("machine")
	if len(events) != moduleEventRingSize || droppedCount != 5 {
		test.Fatalf("after 10 seconds: %d kept and %d dropped, want %d and 5", len(events), droppedCount, moduleEventRingSize)
	}
	for index, event := range events {
		if wantID := uint64(moduleEventBurst + 20*10 - moduleEventRingSize + index + 1); event.ID != wantID {
			test.Fatalf("event %d has ID %d, want %d: the latest, oldest first", index, event.ID, wantID)
		}
	}
	if last := events[len(events)-1]; !last.Time.Equal(clock.now()) {
		test.Errorf("the last event's time is %v, want the hub's %v", last.Time, clock.now())
	}
}

// Task c and e: the hub keeps the agent's series-limit event, which no module
// declares, by the name the agent raises it with.
func TestTheCoreModuleEventIsTheAgents(test *testing.T) {
	if coreModuleEvent != modules.SeriesLimitEvent {
		test.Errorf("the core event is %q, want the agent's %q", coreModuleEvent, modules.SeriesLimitEvent)
	}
}

// AC-10 and settled before tasks e and f (capability calls): every way a
// call can fail on the agent's side is one of RunCapability's errors, with
// no text of the agent's; the call carries the hub's 30-second deadline.
func TestRunCapabilityMapsWhatTheAgentAnswers(test *testing.T) {
	hub := startTestHub(test)
	var answer atomic.Pointer[func(ctx context.Context) (*agentprotocol.ExecuteCapabilityResponse, error)]
	var deadlineLeft atomic.Int64
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) {
		fake.describeModules = describing(fakeModule("fake"))
		fake.setModules = accepting
		fake.executeCapability = func(ctx context.Context, _ *agentprotocol.ExecuteCapabilityRequest) (*agentprotocol.ExecuteCapabilityResponse, error) {
			deadline, _ := ctx.Deadline()
			deadlineLeft.Store(int64(time.Until(deadline)))
			return (*answer.Load())(ctx)
		}
	})
	hub.eventually(test, "the report is fresh", func() bool {
		report, found := hub.dialer.ModuleReport(machine.machineID)
		return found && !report.Stale
	})
	answerWith := func(response *agentprotocol.ExecuteCapabilityResponse, answerError error) {
		respond := func(context.Context) (*agentprotocol.ExecuteCapabilityResponse, error) { return response, answerError }
		answer.Store(&respond)
	}
	failure := func(code agentprotocol.CapabilityFailure) *agentprotocol.ExecuteCapabilityResponse {
		return &agentprotocol.ExecuteCapabilityResponse{Failure: code}
	}
	cases := map[string]struct {
		response    *agentprotocol.ExecuteCapabilityResponse
		answerError error
		want        error
	}{
		"timed out":            {failure(agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_TIMED_OUT), nil, ErrCapabilityTimedOut},
		"module failed":        {failure(agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_MODULE_FAILED), nil, ErrModuleFailed},
		"module error":         {failure(agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_MODULE_ERROR), nil, ErrModuleFailed},
		"output too large":     {failure(agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_OUTPUT_TOO_LARGE), nil, ErrResultTooLarge},
		"output invalid":       {failure(agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_OUTPUT_INVALID), nil, ErrResultInvalid},
		"module disabled":      {failure(agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_MODULE_DISABLED), nil, ErrAgentRefused},
		"input invalid":        {failure(agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_INPUT_INVALID), nil, ErrAgentRefused},
		"an unknown code":      {failure(agentprotocol.CapabilityFailure(99)), nil, ErrAgentRefused},
		"refused by status":    {nil, status.Error(codes.PermissionDenied, reportSecret), ErrAgentRefused},
		"agent's deadline":     {nil, status.Error(codes.DeadlineExceeded, reportSecret), ErrCapabilityTimedOut},
		"agent unavailable":    {nil, status.Error(codes.Unavailable, reportSecret), ErrConnectionLost},
		"result not matching":  {&agentprotocol.ExecuteCapabilityResponse{Output: []byte(`{"text":5}`)}, nil, ErrResultInvalid},
		"result not JSON":      {&agentprotocol.ExecuteCapabilityResponse{Output: []byte(`{"text":`)}, nil, ErrResultInvalid},
		"result over 256 KiB":  {&agentprotocol.ExecuteCapabilityResponse{Output: []byte(strings.Repeat(" ", sdk.MaximumOutputSize+1))}, nil, ErrResultTooLarge},
		"result past the wire": {&agentprotocol.ExecuteCapabilityResponse{Output: make([]byte, agentprotocol.MaximumCapabilityResponseBytes)}, nil, ErrResultTooLarge},
	}
	for name, failureCase := range cases {
		answerWith(failureCase.response, failureCase.answerError)
		result, runError := hub.dialer.RunCapability(context.Background(), machine.machineID, "fake", "echo", json.RawMessage(`{"text":"hi"}`))
		if !errors.Is(runError, failureCase.want) || result.Result != nil {
			test.Errorf("%s: %s, %v; want %v", name, result.Result, runError, failureCase.want)
		}
		if runError != nil && strings.Contains(runError.Error(), reportSecret) {
			test.Errorf("%s: the agent's text is in the error", name)
		}
	}
	if left := time.Duration(deadlineLeft.Load()); left <= capabilityTimeout-5*time.Second || left > capabilityTimeout {
		test.Errorf("the agent got a deadline %v away, want the hub's %v", left, capabilityTimeout)
	}

	answerWith(&agentprotocol.ExecuteCapabilityResponse{Output: []byte(` { "text" : "<hi>" } `)}, nil)
	result, runError := hub.dialer.RunCapability(context.Background(), machine.machineID, "fake", "echo", json.RawMessage(`{"text":"hi"}`))
	if runError != nil || string(result.Result) != `{"text":"<hi>"}` {
		test.Errorf("a valid result: %s, %v; want it re-encoded", result.Result, runError)
	}
}

// Settled before tasks e and f (capability calls): at most 4 calls wait for
// one machine; a fifth is refused at once, and room frees as calls end.
func TestRunCapabilityAllowsFourCallsInFlight(test *testing.T) {
	hub := startTestHub(test)
	release := make(chan struct{})
	var waiting atomic.Int32
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) {
		fake.describeModules = describing(fakeModule("fake"))
		fake.setModules = accepting
		fake.executeCapability = func(context.Context, *agentprotocol.ExecuteCapabilityRequest) (*agentprotocol.ExecuteCapabilityResponse, error) {
			waiting.Add(1)
			<-release
			return &agentprotocol.ExecuteCapabilityResponse{Output: []byte(`{"text":"done"}`)}, nil
		}
	})
	hub.eventually(test, "the report is fresh", func() bool {
		report, found := hub.dialer.ModuleReport(machine.machineID)
		return found && !report.Stale
	})
	run := func() error {
		_, runError := hub.dialer.RunCapability(context.Background(), machine.machineID, "fake", "echo", json.RawMessage(`{}`))
		return runError
	}
	var calls sync.WaitGroup
	callErrors := make(chan error, maximumCapabilityCallsInFlight)
	for range maximumCapabilityCallsInFlight {
		calls.Go(func() { callErrors <- run() })
	}
	hub.eventually(test, "four calls wait on the agent", func() bool { return waiting.Load() == maximumCapabilityCallsInFlight })
	if runError := run(); !errors.Is(runError, ErrTooManyCapabilityCalls) {
		test.Errorf("a fifth call: %v, want ErrTooManyCapabilityCalls", runError)
	}
	close(release)
	calls.Wait()
	close(callErrors)
	for callError := range callErrors {
		if callError != nil {
			test.Errorf("a waiting call: %v", callError)
		}
	}
	if runError := run(); runError != nil {
		test.Errorf("a call after the others ended: %v", runError)
	}
}

// Spec m1/settings-screens, AC-2, settled: an open page hears on the machine's
// topic when the agent describes its modules otherwise than in its last answer,
// also when it no longer has any, and only then.
func TestAChangedDescriptionIsPublished(test *testing.T) {
	changed := func(change func(module *agentprotocol.ModuleDescription)) []*agentprotocol.ModuleDescription {
		module := fakeModule("fake")
		module.Panels = []byte(boundPanels)
		module.Capabilities[0].ReadOnly = true
		change(module)
		return []*agentprotocol.ModuleDescription{module}
	}
	asItWas := func(*agentprotocol.ModuleDescription) {}
	known := newMachineModules()
	for _, step := range []struct {
		name         string
		descriptions []*agentprotocol.ModuleDescription
		wantChanged  bool
	}{
		{"no modules at first", nil, false},
		{"a first module", changed(asItWas), true},
		{"the same", changed(asItWas), false},
		{"none, and none refused", nil, true},
		{"the module again", changed(asItWas), true},
		{"another title of its section", changed(func(module *agentprotocol.ModuleDescription) {
			module.Panels = []byte(strings.Replace(boundPanels, `"title":"Fake"`, `"title":"Other"`, 1))
		}), true},
		{"invalid panels", changed(func(module *agentprotocol.ModuleDescription) { module.Panels = []byte(`{}`) }), true},
		{"no panels", changed(func(module *agentprotocol.ModuleDescription) { module.Panels = nil }), true},
		{"no longer available", changed(func(module *agentprotocol.ModuleDescription) { module.Panels, module.Available = nil, false }), true},
		{"a refused description", []*agentprotocol.ModuleDescription{{Id: "fake"}}, true},
		{"none any more", nil, true},
	} {
		answer := checkDescriptions(test, step.descriptions...)
		if hasChanged := known.keepDescription(time.Now(), answer.reported, answer.refused); hasChanged != step.wantChanged {
			test.Errorf("%s: changed %v, want %v", step.name, hasChanged, step.wantChanged)
		}
	}
}

// Spec m1/settings-screens, AC-2, settled: from a connected agent, the first
// description of its modules and a new one are published, and the same one again
// isn't.
func TestHubPublishesANewDescription(test *testing.T) {
	hub := startTestHub(test)
	var title atomic.Value
	title.Store("First")
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) {
		fake.describeModules = func(stream descriptionStream) error {
			module := fakeModule("fake")
			module.Title, _ = title.Load().(string)
			return describing(module)(stream)
		}
	})
	describeAgain := func() {
		test.Helper()
		hub.clock.advance(describeModulesInterval)
		hub.describeTicks.tick(test)
		hub.eventually(test, "the hub has the next answer", func() bool {
			report, _ := hub.dialer.ModuleReport(machine.machineID)
			return report.DescribedAt.Equal(hub.clock.now())
		})
	}
	hub.eventually(test, "the first answer is published", func() bool { return machineStateEvents(hub.livePublisher, machine.machineID) > 0 })
	before := machineStateEvents(hub.livePublisher, machine.machineID)
	describeAgain()
	describeAgain()
	if published := machineStateEvents(hub.livePublisher, machine.machineID); published != before {
		test.Errorf("the same description was published %d times", published-before)
	}
	title.Store("Second")
	describeAgain()
	hub.eventually(test, "the new description is published", func() bool {
		return machineStateEvents(hub.livePublisher, machine.machineID) == before+1
	})
}

// Spec m1/settings-screens, AC-2, settled: an agent from before modules that
// takes the place of one that had some has none, which is published as well.
func TestAnAgentThatNoLongerKnowsModulesIsPublished(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		publisher := &recordingPublisher{}
		dialer := newCheckingDialer(test, time.Now)
		dialer.livePublisher, dialer.startDescribeTicks = publisher, startTicker
		dialer.machineModulesOf("machine").keepDescription(time.Now(), checkDescriptions(test, fakeModule("fake")).reported, nil)
		agent := &scriptedAgent{describe: func() (*agentprotocol.ModuleDescription, error) {
			return nil, status.Error(codes.Unimplemented, "")
		}}
		connectionContext, endConnection := context.WithCancel(test.Context())
		go dialer.keepModules(connectionContext, agent, machineFacts{id: "machine"}, nil, slog.New(slog.DiscardHandler))
		synctest.Wait()
		if report, _ := dialer.ModuleReport("machine"); len(report.Modules) != 0 || machineStateEvents(publisher, "machine") != 1 {
			test.Errorf("reports %d modules after %d events, want none after 1", len(report.Modules), machineStateEvents(publisher, "machine"))
		}
		endConnection()
		synctest.Wait()
	})
}

// Spec m1/settings-screens, AC-2, settled: a stored change of a machine's modules
// is published on its topic, also for one that the hub isn't connected to.
func TestAChangeOfTheSetIsPublished(test *testing.T) {
	publisher := &recordingPublisher{}
	dialer := &Dialer{now: time.Now, livePublisher: publisher, machineModules: map[string]*machineModules{}}
	dialer.SendModules("down")
	if published := machineStateEvents(publisher, "down"); published != 1 {
		test.Errorf("published %d events, want 1", published)
	}
}

// Security (resource limits): a machine ID from outside, for a machine the
// hub never connected to, is answered as nothing known and adds nothing.
func TestModuleReadersOfAnUnknownMachineAddNothing(test *testing.T) {
	dialer := &Dialer{now: time.Now, livePublisher: &recordingPublisher{}, machineModules: map[string]*machineModules{}}
	if _, found := dialer.ModuleReport("unknown"); found {
		test.Error("a report of an unknown machine was found")
	}
	if events, droppedCount := dialer.ModuleEvents("unknown"); len(events) != 0 || droppedCount != 0 {
		test.Errorf("an unknown machine has %d events and %d dropped", len(events), droppedCount)
	}
	if _, runError := dialer.RunCapability(context.Background(), "unknown", "fake", "echo", json.RawMessage(`{}`)); !errors.Is(runError, ErrMachineNotUp) {
		test.Errorf("a capability call on an unknown machine: %v, want ErrMachineNotUp", runError)
	}
	dialer.SendModules("unknown")
	if count := len(dialer.machineModules); count != 0 {
		test.Errorf("the dialer keeps %d machines' modules, want none", count)
	}
}

// lockCheckingHandler is a log handler that counts its records, and those
// written while the machine's module mutex was held.
type lockCheckingHandler struct {
	slog.Handler
	known       *machineModules
	recordCount int
	lockedCount int
}

func (*lockCheckingHandler) Enabled(context.Context, slog.Level) bool { return true }

func (handler *lockCheckingHandler) Handle(context.Context, slog.Record) error {
	handler.recordCount++
	if !handler.known.mutex.TryLock() {
		handler.lockedCount++
		return nil
	}
	handler.known.mutex.Unlock()
	return nil
}

// Settled in review of task e: a SetModules answer the hub refuses whole
// records no status and counts as a failure, so the set is sent again; it's
// logged without the machine's module mutex held (quality.md §8).
func TestARefusedSetModulesAnswerIsAFailure(test *testing.T) {
	settings := &testModuleSettings{}
	settings.set(ModuleSetting{ID: "fake", Config: json.RawMessage(`{}`), Revision: 1})
	dialer := &Dialer{now: time.Now, livePublisher: &recordingPublisher{}, moduleSettings: settings, machineModules: map[string]*machineModules{}}
	known := dialer.machineModulesOf("machine")
	handler := &lockCheckingHandler{Handler: slog.DiscardHandler, known: known}
	running := &agentprotocol.ModuleStatus{Id: "fake", State: agentprotocol.ModuleState_MODULE_STATE_RUNNING, Revision: 1}
	agent := &scriptedAgent{setAnswer: &agentprotocol.SetModulesResponse{Modules: []*agentprotocol.ModuleStatus{running, running}}}
	if dialer.setModules(context.Background(), agent, "machine", known, slog.New(handler)) {
		test.Error("an answer with an ID twice was taken")
	}
	if len(known.statuses) != 0 {
		test.Errorf("statuses %v of a refused answer, want none", known.statuses)
	}
	if handler.recordCount != 1 || handler.lockedCount != 0 {
		test.Errorf("%d records, %d of them with the mutex held; want one without it", handler.recordCount, handler.lockedCount)
	}
}
