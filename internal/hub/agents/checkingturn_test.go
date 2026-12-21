package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
	"elohim/sdk"
	"elohim/sdk/schema"
)

// Tests for spec m1/settings-screens, "Settled before building task b": the
// hub checks one module at a time, over all machines, and one capability's result
// in a turn of its own. Where checks and agents
// take time it's on synctest's clock, which passes while everything waits.

// timedAgent is a client of the agent of machineName, which sends its next
// module, of moduleCount, delay after the hub asks for it.
type timedAgent struct {
	agentprotocol.AgentClient
	machineName string
	moduleCount int
	delay       time.Duration
}

func (agent *timedAgent) DescribeModules(
	ctx context.Context, _ *agentprotocol.DescribeModulesRequest, _ ...grpc.CallOption,
) (grpc.ServerStreamingClient[agentprotocol.ModuleDescription], error) {
	return &timedDescriptions{callContext: ctx, agent: agent}, nil
}

// timedDescriptions is a timedAgent's DescribeModules stream.
type timedDescriptions struct {
	grpc.ClientStream
	callContext context.Context
	agent       *timedAgent
	sentCount   int
}

func (descriptions *timedDescriptions) Recv() (*agentprotocol.ModuleDescription, error) {
	select {
	case <-time.After(descriptions.agent.delay):
	case <-descriptions.callContext.Done():
		return nil, status.FromContextError(descriptions.callContext.Err()).Err()
	}
	if descriptions.sentCount == descriptions.agent.moduleCount {
		return nil, io.EOF
	}
	descriptions.sentCount++
	return fakeModule(fmt.Sprintf("%s_%d", descriptions.agent.machineName, descriptions.sentCount)), nil
}

// timedChecks are a dialer's checks of modules, each of which takes the time
// that its machine has in durations. It fails the test when two overlap.
type timedChecks struct {
	durations map[string]time.Duration

	mutex     sync.Mutex // guards the fields below
	isRunning bool
	// checkedIDs are the modules checked so far, in order.
	checkedIDs []string
}

// newTimedDialer returns a dialer whose checks of modules are checks, on the
// clock of the synctest bubble it's called in.
func newTimedDialer(test *testing.T, checks *timedChecks) *Dialer {
	test.Helper()
	dialer := newCheckingDialer(test, time.Now)
	checkModule := dialer.checkModule
	dialer.checkModule = func(module *agentprotocol.ModuleDescription) (ReportedModule, bool) {
		checks.mutex.Lock()
		if checks.isRunning {
			test.Errorf("%s is checked during another check", module.GetId())
		}
		checks.isRunning = true
		checks.checkedIDs = append(checks.checkedIDs, module.GetId())
		checks.mutex.Unlock()
		machineName, _, _ := strings.Cut(module.GetId(), "_")
		time.Sleep(checks.durations[machineName])
		checks.mutex.Lock()
		checks.isRunning = false
		checks.mutex.Unlock()
		return checkModule(module)
	}
	return dialer
}

// spentTime returns how much of the budget is spent.
func spentTime(budget *checkingBudget) time.Duration {
	budget.mutex.Lock()
	defer budget.mutex.Unlock()
	var timeSpent time.Duration
	for _, spell := range budget.spells {
		timeSpent += spell.timeSpent
	}
	return timeSpent
}

// Two machines' checks never overlap, and take turns by the module: an answer
// of many modules doesn't go before another machine's. Only its own checks come
// off a machine's budget, and not the wait for the other's.
func TestMachinesTakeTurnsAtTheirChecks(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		checks := &timedChecks{durations: map[string]time.Duration{"first": 3 * time.Second, "second": time.Second}}
		dialer := newTimedDialer(test, checks)
		budgets := map[string]*checkingBudget{"first": {}, "second": {}}
		var calls sync.WaitGroup
		for _, machineName := range []string{"first", "second"} {
			calls.Go(func() {
				agent := &timedAgent{machineName: machineName, moduleCount: 3}
				answer, callError := dialer.receiveModuleDescriptions(test.Context(), agent, budgets[machineName])
				if callError != nil || len(answer.reported) != 3 {
					test.Errorf("the %s machine: %d modules, %v; want 3", machineName, len(answer.reported), callError)
				}
			})
			synctest.Wait()
		}
		calls.Wait()
		if want := []string{"first_1", "second_1", "first_2", "second_2", "first_3", "second_3"}; !slices.Equal(checks.checkedIDs, want) {
			test.Errorf("checked %v, want %v", checks.checkedIDs, want)
		}
		for machineName, budget := range budgets {
			if timeSpent, want := spentTime(budget), 3*checks.durations[machineName]; timeSpent != want {
				test.Errorf("the %s machine's budget is charged %v, want %v", machineName, timeSpent, want)
			}
		}
	})
}

// An ordinary machine gets its modules in one call while 15 hostile ones use up
// their budgets, although it waits longer for its turns than the agent has to
// answer.
func TestAnOrdinaryMachineGetsItsModulesBesideHostileOnes(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		const hostileCount, moduleCount, worstCheckDuration = 15, 5, 1400 * time.Millisecond
		checks := &timedChecks{durations: map[string]time.Duration{"hostile": worstCheckDuration, "ordinary": time.Millisecond}}
		dialer := newTimedDialer(test, checks)
		var hostileCalls sync.WaitGroup
		for range hostileCount {
			hostileCalls.Go(func() {
				agent, budget := &timedAgent{machineName: "hostile", moduleCount: 16}, &checkingBudget{}
				for {
					if _, callError := dialer.receiveModuleDescriptions(test.Context(), agent, budget); callError != nil {
						if !errors.Is(callError, errCheckingBudgetSpent) {
							test.Errorf("a hostile machine: %v, want its budget used up", callError)
						}
						return
					}
				}
			})
		}
		synctest.Wait()
		startedAt := time.Now()
		answer, callError := dialer.receiveModuleDescriptions(test.Context(), &timedAgent{machineName: "ordinary", moduleCount: moduleCount}, &checkingBudget{})
		waitDuration := time.Since(startedAt)
		if callError != nil || len(answer.reported) != moduleCount {
			test.Errorf("%d modules after %v, %v; want %d", len(answer.reported), waitDuration, callError, moduleCount)
		}
		if longestWait := moduleCount * (hostileCount*worstCheckDuration + time.Millisecond); waitDuration <= describeModulesTimeout || waitDuration > longestWait {
			test.Errorf("the machine waited %v, want over %v and at most %v", waitDuration, describeModulesTimeout, longestWait)
		}
		hostileCalls.Wait()
	})
}

// The agent has 20 seconds in all for its answer, however many modules it
// spreads them over, and the hub says that it took too long. The checks don't
// count.
func TestAnAgentHasALimitedTimeToAnswer(test *testing.T) {
	for name, testCase := range map[string]struct {
		moduleCount     int
		delay           time.Duration
		wantCode        codes.Code
		wantElapsedTime time.Duration
	}{
		"never sends one":   {1, time.Hour, codes.DeadlineExceeded, describeModulesTimeout},
		"takes it in all":   {3, 6 * time.Second, codes.DeadlineExceeded, describeModulesTimeout + 3*4*time.Second},
		"has time to spare": {2, 6 * time.Second, codes.OK, 3*6*time.Second + 2*4*time.Second},
	} {
		test.Run(name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				dialer := newTimedDialer(test, &timedChecks{durations: map[string]time.Duration{"slow": 4 * time.Second}})
				startedAt := time.Now()
				agent := &timedAgent{machineName: "slow", moduleCount: testCase.moduleCount, delay: testCase.delay}
				_, callError := dialer.receiveModuleDescriptions(test.Context(), agent, &checkingBudget{})
				if elapsedTime := time.Since(startedAt); status.Code(callError) != testCase.wantCode || elapsedTime != testCase.wantElapsedTime {
					test.Errorf("%v after %v, want %v after %v", callError, elapsedTime, testCase.wantCode, testCase.wantElapsedTime)
				}
			})
		})
	}
}

// The wait for a turn ends with its context, which is the connection's and ends
// with the hub's.
func TestWaitingForATurnEndsWithItsContext(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		checks := &timedChecks{}
		dialer := newTimedDialer(test, checks)
		// Another machine's check that doesn't end.
		dialer.moduleCheckTurn <- struct{}{}
		connectionContext, endConnection := context.WithCancel(test.Context())
		var call sync.WaitGroup
		call.Go(func() {
			_, callError := dialer.receiveModuleDescriptions(connectionContext, &timedAgent{machineName: "waiting", moduleCount: 1}, &checkingBudget{})
			if !errors.Is(callError, context.Canceled) {
				test.Errorf("the call ended with %v, want %v", callError, context.Canceled)
			}
		})
		synctest.Wait()
		endConnection()
		call.Wait()
		if len(checks.checkedIDs) != 0 {
			test.Errorf("checked %v during another check, want nothing", checks.checkedIDs)
		}
	})
}

// A machine that waits for its turn connects again when its connection ends,
// and doesn't keep the hub from stopping.
func TestAWaitingMachineConnectsAgain(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) { fake.describeModules = describing(fakeModule("fake")) })
	isKnown := func() bool {
		report, _ := hub.dialer.ModuleReport(machine.machineID)
		return !report.Stale && len(report.Modules) == 1
	}
	hub.eventually(test, "the machine's modules are known", isKnown)

	// Another machine's check that doesn't end.
	hub.dialer.moduleCheckTurn <- struct{}{}
	isAskedAgain := func() bool { return machine.fake.callCount(agentprotocol.Agent_DescribeModules_FullMethodName) == 1 }
	for range 2 {
		hub.reconnectModuleFake(test, &machine)
		hub.eventually(test, "the agent is asked for its modules on the new connection", isAskedAgain)
	}
	if report, _ := hub.dialer.ModuleReport(machine.machineID); !report.Stale {
		test.Error("the machine's modules were checked during another check")
	}
	<-hub.dialer.moduleCheckTurn
	hub.eventually(test, "the machine's modules are known again", isKnown)

	hub.dialer.moduleCheckTurn <- struct{}{}
	hub.reconnectModuleFake(test, &machine)
	hub.eventually(test, "the agent is asked for its modules on the last connection", isAskedAgain)
	if state := hub.state(test, machine.machineID); state != machines.StateUp {
		test.Errorf("the machine is %s while it waits, want up", state)
	}
	// Fails the test if the dialer doesn't stop.
	hub.stopDialer()
}

// A check that panics gives its turn back.
func TestACheckThatPanicsGivesItsTurnBack(test *testing.T) {
	dialer := newCheckingDialer(test, time.Now)
	checkModule := dialer.checkModule
	dialer.checkModule = func(*agentprotocol.ModuleDescription) (ReportedModule, bool) { panic("a check failed") }
	func() {
		defer func() {
			if recover() == nil {
				test.Error("the check didn't panic")
			}
		}()
		// It returns nothing: the check panics.
		_, _ = dialer.receiveModuleDescriptions(context.Background(), agentOf(1, func(int) {}), &checkingBudget{})
	}()
	if len(dialer.moduleCheckTurn) != 0 {
		test.Fatal("the check still has its turn")
	}
	dialer.checkModule = checkModule
	if answer, callError := dialer.receiveModuleDescriptions(context.Background(), agentOf(1, func(int) {}), &checkingBudget{}); callError != nil || len(answer.reported) != 1 {
		test.Errorf("the next check: %d modules, %v; want 1", len(answer.reported), callError)
	}
}

// A module with more capabilities or events than one may have is refused without
// a turn: waiting for one, it would keep the 16 MB that a message full of empty
// ones takes.
func TestAModuleWithTooManyPartsDoesNotWait(test *testing.T) {
	moduleWithManyCapabilities, moduleWithManyEvents := fakeModule("hostile"), fakeModule("hostile")
	moduleWithManyCapabilities.Capabilities = slices.Repeat([]*agentprotocol.ModuleCapability{{}}, sdk.MaximumCapabilities+1)
	moduleWithManyEvents.EventNames = make([]string, sdk.MaximumEvents+1)
	for partName, hostileModule := range map[string]*agentprotocol.ModuleDescription{
		"capabilities": moduleWithManyCapabilities, "events": moduleWithManyEvents,
	} {
		synctest.Test(test, func(test *testing.T) {
			dialer := newCheckingDialer(test, time.Now)
			// Another machine's check that doesn't end.
			dialer.moduleCheckTurn <- struct{}{}
			waitContext, stopWaiting := context.WithTimeout(test.Context(), time.Minute)
			defer stopWaiting()
			agent := &scriptedAgent{}
			agent.describe = func() (*agentprotocol.ModuleDescription, error) {
				if agent.receiveCount > 1 {
					return nil, io.EOF
				}
				return hostileModule, nil
			}
			answer, callError := dialer.receiveModuleDescriptions(waitContext, agent, &checkingBudget{})
			if callError != nil || len(answer.refused) != 1 || answer.refused[0].ID != "hostile" {
				test.Errorf("too many %s: refused %v, %v; want the module refused during another check", partName, answer.refused, callError)
			}
		})
	}
}

// capableAgent is a client of an agent whose capabilities all return at once.
type capableAgent struct {
	agentprotocol.AgentClient
}

func (capableAgent) ExecuteCapability(
	context.Context, *agentprotocol.ExecuteCapabilityRequest, ...grpc.CallOption,
) (*agentprotocol.ExecuteCapabilityResponse, error) {
	return &agentprotocol.ExecuteCapabilityResponse{Output: []byte(`{"text":"done"}`)}, nil
}

// connectCapable has the dialer know the machine, up, with the module fake.
func connectCapable(test *testing.T, dialer *Dialer, machineID string) {
	test.Helper()
	known := dialer.machineModulesOf(machineID)
	known.connect(capableAgent{})
	known.keepDescription(dialer.now(), checkDescriptions(test, fakeModule("fake")).reported, nil)
}

func runEcho(ctx context.Context, dialer *Dialer, machineID string) (CapabilityResult, error) {
	return dialer.RunCapability(ctx, machineID, "fake", "echo", json.RawMessage(`{"text":"hi"}`))
}

// Two machines' results are never checked at the same time. A call whose agent
// answered in time doesn't time out while it waits for its check, however long,
// and the wait isn't in its duration.
func TestResultsAreCheckedOneAtATime(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		const checkDuration = 15 * time.Second
		dialer := newCheckingDialer(test, time.Now)
		var runningCount atomic.Int64
		dialer.checkResult = func(output []byte, capability schema.Capability) (json.RawMessage, error) {
			if runningCount.Add(1) != 1 {
				test.Error("two results are checked at the same time")
			}
			time.Sleep(checkDuration)
			runningCount.Add(-1)
			return checkCapabilityResult(output, capability)
		}
		startedAt := time.Now()
		var calls sync.WaitGroup
		for _, machineID := range []string{"first", "second"} {
			connectCapable(test, dialer, machineID)
			for range 2 {
				calls.Go(func() {
					result, runError := runEcho(test.Context(), dialer, machineID)
					if runError != nil || string(result.Result) != `{"text":"done"}` || result.Duration != 0 {
						test.Errorf("the %s machine: %s in %v, %v; want its result in no time", machineID, result.Result, result.Duration, runError)
					}
				})
			}
		}
		calls.Wait()
		if elapsedTime := time.Since(startedAt); elapsedTime != 4*checkDuration || elapsedTime <= capabilityTimeout {
			test.Errorf("the checks took %v, want %v, over the %v that an agent has", elapsedTime, 4*checkDuration, capabilityTimeout)
		}
	})
}

// A user's call doesn't wait behind the checks of modules' descriptions.
func TestAResultDoesNotWaitForDescriptions(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		dialer := newCheckingDialer(test, time.Now)
		connectCapable(test, dialer, "machine")
		dialer.moduleCheckTurn <- struct{}{}
		waitContext, stopWaiting := context.WithTimeout(test.Context(), time.Minute)
		defer stopWaiting()
		if _, runError := runEcho(waitContext, dialer, "machine"); runError != nil {
			test.Errorf("a call during the check of a description: %v, want its result", runError)
		}
	})
}

// A call that waits for its result's check ends with the caller's context, with
// that context's error and none that blames the agent or the module.
func TestWaitingForAResultsCheckEndsWithTheCaller(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		dialer := newCheckingDialer(test, time.Now)
		connectCapable(test, dialer, "machine")
		// Another result's check that doesn't end.
		dialer.resultCheckTurn <- struct{}{}
		callerContext, endCaller := context.WithCancel(test.Context())
		var call sync.WaitGroup
		call.Go(func() {
			if _, runError := runEcho(callerContext, dialer, "machine"); !errors.Is(runError, context.Canceled) || errors.Is(runError, ErrCapabilityTimedOut) {
				test.Errorf("the call ended with %v, want %v", runError, context.Canceled)
			}
		})
		synctest.Wait()
		endCaller()
		call.Wait()
		if callsInFlight := dialer.machineModulesOf("machine").callsInFlight; callsInFlight != 0 {
			test.Errorf("%d calls still count as waiting, want none", callsInFlight)
		}
	})
}

// A result's check that panics gives its turn back.
func TestAResultsCheckThatPanicsGivesItsTurnBack(test *testing.T) {
	dialer := newCheckingDialer(test, time.Now)
	connectCapable(test, dialer, "machine")
	dialer.checkResult = func([]byte, schema.Capability) (json.RawMessage, error) { panic("a check failed") }
	func() {
		defer func() {
			if recover() == nil {
				test.Error("the check didn't panic")
			}
		}()
		// It returns nothing: the check panics.
		_, _ = runEcho(context.Background(), dialer, "machine")
	}()
	if len(dialer.resultCheckTurn) != 0 {
		test.Error("the check still has its turn")
	}
}
