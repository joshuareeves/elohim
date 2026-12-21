package agents

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/settings-screens, "Settled before building task b": each
// machine has a budget of 20 seconds in any 5 minutes for checking its
// descriptions of modules. Checks take what the test says on a clock that
// nothing else moves.

const waitingMessage = "checking the agent's modules took all the time that a machine gets; asking for them again once there is some"

// costlyHub is a running hub on whose clock each check of a module takes
// cost.
type costlyHub struct {
	*testHub
	cost atomic.Int64
}

func startCostlyHub(test *testing.T, cost time.Duration) *costlyHub {
	test.Helper()
	hub := &costlyHub{testHub: newTestHub(test)}
	hub.cost.Store(int64(cost))
	hub.dialer.checkModule = takingTime(hub.dialer.checkModule, hub.clock, func() time.Duration { return time.Duration(hub.cost.Load()) })
	hub.start(test)
	return hub
}

// takingTime returns check, taking cost on clock.
func takingTime(
	check func(module *agentprotocol.ModuleDescription) (ReportedModule, bool), clock *testClock, cost func() time.Duration,
) func(module *agentprotocol.ModuleDescription) (ReportedModule, bool) {
	return func(module *agentprotocol.ModuleDescription) (ReportedModule, bool) {
		clock.advance(cost())
		return check(module)
	}
}

// describeCalls answers DescribeModules with the module fake, and then fails
// the calls that isFailing picks by number, from 0. It keeps the time of each
// on the hub's clock.
type describeCalls struct {
	hub       *testHub
	isFailing func(callNumber int) bool

	mutex sync.Mutex // guards times
	times []time.Time
}

func (calls *describeCalls) serve(stream descriptionStream) error {
	calls.mutex.Lock()
	callNumber := len(calls.times)
	calls.times = append(calls.times, calls.hub.clock.now())
	calls.mutex.Unlock()
	if sendError := stream.Send(fakeModule("fake")); sendError != nil {
		return sendError
	}
	if calls.isFailing(callNumber) {
		return status.Error(codes.Unavailable, reportSecret)
	}
	return nil
}

func (calls *describeCalls) all() []time.Time {
	calls.mutex.Lock()
	defer calls.mutex.Unlock()
	return slices.Clone(calls.times)
}

// Whatever becomes of its answers, and however an agent gets asked again, the
// hub checks them for 20 seconds, and the last one that starts within them to
// its end. Then the next DescribeModules waits, also on a new connection, until
// 5 minutes have passed since the checks, and the hub says so once.
func TestAMachinesChecksKeepWithinTheBudget(test *testing.T) {
	alwaysFails, neverFails := func(int) bool { return true }, func(int) bool { return false }
	reconnect := func(test *testing.T, hub *testHub, machine *moduleFake) { hub.reconnectModuleFake(test, machine) }
	for name, testCase := range map[string]struct {
		isFailing func(callNumber int) bool
		askAgain  func(test *testing.T, hub *testHub, machine *moduleFake)
	}{
		"failing, at each heartbeat":                  {alwaysFails, func(test *testing.T, hub *testHub, _ *moduleFake) { hub.heartbeats.tick(test) }},
		"failing, on a new connection each time":      {alwaysFails, reconnect},
		"succeeding, on a new connection each time":   {neverFails, reconnect},
		"succeeding, at each tick of the timer":       {neverFails, func(test *testing.T, hub *testHub, _ *moduleFake) { hub.describeTicks.tick(test) }},
		"both in turn, on a new connection each time": {func(callNumber int) bool { return callNumber%2 == 0 }, reconnect},
	} {
		test.Run(name, func(test *testing.T) {
			const cost, callsWithinBudget = 3 * time.Second, 7
			hub := startCostlyHub(test, cost)
			startedAt := hub.clock.now()
			calls := &describeCalls{hub: hub.testHub, isFailing: testCase.isFailing}
			machine := hub.serveModuleFake(test, func(fake *fakeAgent) {
				fake.describeModules = calls.serve
				fake.setModules = accepting
			})
			for callNumber := range callsWithinBudget {
				if callNumber > 0 {
					testCase.askAgain(test, hub.testHub, &machine)
				}
				checkedAt := startedAt.Add(time.Duration(callNumber+1) * cost)
				hub.eventually(test, fmt.Sprintf("answer %d was checked", callNumber+1), func() bool { return !hub.clock.now().Before(checkedAt) })
				hub.awaitEndOfDescribe(test, calls, machine.machineID)
			}
			for range 3 {
				testCase.askAgain(test, hub.testHub, &machine)
			}
			hub.eventually(test, "the machine waits", func() bool { return hub.loggedFor(machine.machineID, waitingMessage) })
			if checkingTime := hub.clock.now().Sub(startedAt); checkingTime != callsWithinBudget*cost {
				test.Errorf("the hub checked for %v, want %v", checkingTime, callsWithinBudget*cost)
			}

			// The first check ended cost after the start, and counts for the 5
			// minutes after the 30 seconds that it's taken together with.
			budgetBackAt := startedAt.Add(cost + 30*time.Second + 5*time.Minute)
			hub.clock.advance(budgetBackAt.Sub(hub.clock.now()) - time.Millisecond)
			for range 3 {
				testCase.askAgain(test, hub.testHub, &machine)
			}
			hub.clock.advance(time.Millisecond)
			hub.heartbeats.tick(test)
			hub.eventually(test, "the agent is asked again", func() bool { return len(calls.all()) > callsWithinBudget })
			// A failing call may have been repeated since, at a heartbeat that was
			// on its way.
			if callTimes := calls.all(); !callTimes[callsWithinBudget].Equal(budgetBackAt) {
				test.Errorf("the calls were at %v, want %d and the next at %v", callTimes, callsWithinBudget, budgetBackAt)
			}
			if waitLineCount := hub.loggedTimes(machine.machineID, waitingMessage); waitLineCount != 1 {
				test.Errorf("the hub logged %d times that the machine waits, want once", waitLineCount)
			}
			if state := hub.state(test, machine.machineID); state != machines.StateUp {
				test.Errorf("the machine is %s, want up", state)
			}
		})
	}
}

// awaitEndOfDescribe waits until the hub has taken in how the last call ended:
// it logs each failure, and keeps each answer.
func (hub *costlyHub) awaitEndOfDescribe(test *testing.T, calls *describeCalls, machineID string) {
	test.Helper()
	callCount, failureCount := len(calls.all()), 0
	for callNumber := range callCount {
		if calls.isFailing(callNumber) {
			failureCount++
		}
	}
	hub.eventually(test, "the hub has taken in the end of the call", func() bool {
		if calls.isFailing(callCount - 1) {
			return hub.loggedTimes(machineID, "asking the agent for its modules failed; asking again at the next heartbeat") >= failureCount
		}
		report, _ := hub.dialer.ModuleReport(machineID)
		return !report.Stale && report.DescribedAt.Equal(hub.clock.now())
	})
}

// An ordinary machine on a bad network never waits: its checks take
// milliseconds, and the time its agent takes to answer isn't counted. A call
// that failed is made again at the next heartbeat every time.
func TestAnOrdinaryMachineWithFailingCallsNeverWaits(test *testing.T) {
	hub := startCostlyHub(test, 5*time.Millisecond)
	calls := &describeCalls{hub: hub.testHub, isFailing: func(int) bool { return true }}
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) {
		fake.describeModules = func(stream descriptionStream) error {
			hub.clock.advance(15 * time.Second)
			return calls.serve(stream)
		}
	})
	for callCount := 1; callCount <= 100; callCount++ {
		hub.eventually(test, fmt.Sprintf("call %d was made and failed", callCount), func() bool {
			return hub.loggedTimes(machine.machineID, "asking the agent for its modules failed; asking again at the next heartbeat") == callCount
		})
		hub.heartbeats.tick(test)
	}
	if hub.loggedFor(machine.machineID, waitingMessage) {
		test.Error("the machine waited")
	}
}

// One machine that has used up its budget doesn't keep another waiting.
func TestEachMachineHasItsOwnBudget(test *testing.T) {
	hub := startCostlyHub(test, checkingBudgetTime)
	serveOneModule := func(fake *fakeAgent) { fake.describeModules = describing(fakeModule("fake")) }
	hostileMachine := hub.serveModuleFake(test, serveOneModule)
	hasFreshModule := func(machineID string) bool {
		report, _ := hub.dialer.ModuleReport(machineID)
		return !report.Stale && len(report.Modules) == 1
	}
	hub.eventually(test, "the first machine's modules are known", func() bool { return hasFreshModule(hostileMachine.machineID) })
	hub.reconnectModuleFake(test, &hostileMachine)
	hub.eventually(test, "the first machine waits", func() bool { return hub.loggedFor(hostileMachine.machineID, waitingMessage) })
	hub.cost.Store(0)
	otherMachine := hub.serveModuleFake(test, serveOneModule)
	hub.eventually(test, "the other machine's modules are known", func() bool { return hasFreshModule(otherMachine.machineID) })
	if report, _ := hub.dialer.ModuleReport(hostileMachine.machineID); !report.Stale {
		test.Error("the first machine was asked again")
	}
}

// agentOf returns a client of an agent that answers DescribeModules with
// moduleCount modules, and calls beforeModule before the hub gets each, the
// first being 0.
func agentOf(moduleCount int, beforeModule func(moduleNumber int)) *scriptedAgent {
	agent := &scriptedAgent{}
	agent.describe = func() (*agentprotocol.ModuleDescription, error) {
		moduleNumber := agent.receiveCount - 1
		if moduleNumber == moduleCount {
			return nil, io.EOF
		}
		beforeModule(moduleNumber)
		return fakeModule(fmt.Sprintf("module_%d", moduleNumber)), nil
	}
	return agent
}

// The hub stops an answer that overruns the budget before its next module, and
// keeps nothing of it. One that overruns it with its last module is whole.
// The time between the modules, the agent's or the network's, isn't counted.
func TestAnAnswerThatOverrunsTheBudgetIsStopped(test *testing.T) {
	const cost, checksWithinBudget = 3 * time.Second, 7
	for moduleCount, wantError := range map[int]error{checksWithinBudget: nil, checksWithinBudget + 1: errCheckingBudgetSpent, 16: errCheckingBudgetSpent} {
		clock := &testClock{current: time.Unix(1_800_000_000, 0)}
		dialer := newCheckingDialer(test, clock.now)
		dialer.checkModule = takingTime(dialer.checkModule, clock, func() time.Duration { return cost })
		agent := agentOf(moduleCount, func(int) { clock.advance(time.Second) })
		budget := &checkingBudget{}
		answer, callError := dialer.receiveModuleDescriptions(context.Background(), agent, budget)
		if !errors.Is(callError, wantError) {
			test.Errorf("%d modules: %v, want %v", moduleCount, callError, wantError)
		}
		if wantError == nil && len(answer.reported) != moduleCount || wantError != nil && len(answer.reported) != 0 {
			test.Errorf("%d modules: kept %d", moduleCount, len(answer.reported))
		}
		if wantError != nil && agent.receiveCount != checksWithinBudget+1 {
			test.Errorf("%d modules: the hub read %d, want %d", moduleCount, agent.receiveCount, checksWithinBudget+1)
		}
		if budget.hasTimeLeft(clock.now()) {
			test.Errorf("%d modules: there is time left after 21 seconds of checks", moduleCount)
		}
	}
}

// On a connection, an answer that was stopped leaves the last one's report as
// it was, but stale, and is made again when there is time.
func TestAStoppedAnswerIsAskedForAgain(test *testing.T) {
	hub := startCostlyHub(test, 0)
	startedAt := hub.clock.now()
	var moduleCount atomic.Int64
	moduleCount.Store(1)
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) {
		fake.describeModules = func(stream descriptionStream) error {
			for moduleNumber := range int(moduleCount.Load()) {
				if sendError := stream.Send(fakeModule(fmt.Sprintf("module_%d", moduleNumber))); sendError != nil {
					return sendError
				}
			}
			return nil
		}
	})
	reportedCount := func() (count int, isStale bool) {
		report, _ := hub.dialer.ModuleReport(machine.machineID)
		return len(report.Modules), report.Stale
	}
	hub.eventually(test, "the first answer is kept", func() bool {
		count, isStale := reportedCount()
		return count == 1 && !isStale
	})
	hub.cost.Store(int64(3 * time.Second))
	moduleCount.Store(16)
	hub.reconnectModuleFake(test, &machine)
	hub.eventually(test, "the machine waits", func() bool { return hub.loggedFor(machine.machineID, waitingMessage) })
	if checkingTime := hub.clock.now().Sub(startedAt); checkingTime != 21*time.Second {
		test.Errorf("the hub checked for %v, want 21s", checkingTime)
	}
	if count, isStale := reportedCount(); count != 1 || !isStale {
		test.Errorf("%d modules reported, stale: %v; want the first answer's one, stale", count, isStale)
	}
	if strings.Contains(hub.logs.String(), "asking the agent for its modules failed") {
		test.Error("the hub logged that the agent failed")
	}
	hub.cost.Store(0)
	hub.clock.advance(checkingSpellLength + checkingBudgetWindow)
	hub.heartbeats.tick(test)
	hub.eventually(test, "the whole answer is kept", func() bool {
		count, isStale := reportedCount()
		return count == 16 && !isStale
	})
}

// Two answers of one machine that are checked at the same time, as when it
// reconnects during a check, share the budget.
func TestChecksAtTheSameTimeShareTheBudget(test *testing.T) {
	clock := &testClock{current: time.Unix(1_800_000_000, 0)}
	dialer := newCheckingDialer(test, clock.now)
	dialer.checkModule = takingTime(dialer.checkModule, clock, func() time.Duration { return 3 * time.Second })
	budget := &checkingBudget{}
	firstAgent := agentOf(16, func(moduleNumber int) {
		if moduleNumber == 3 {
			secondAgent := agentOf(4, func(int) {})
			if _, secondError := dialer.receiveModuleDescriptions(context.Background(), secondAgent, budget); secondError != nil {
				test.Errorf("the second answer: %v, want it whole", secondError)
			}
		}
	})
	if _, firstError := dialer.receiveModuleDescriptions(context.Background(), firstAgent, budget); !errors.Is(firstError, errCheckingBudgetSpent) || firstAgent.receiveCount != 4 {
		test.Errorf("the first answer: %v after %d modules, want it stopped at its fourth", firstError, firstAgent.receiveCount)
	}

	concurrentBudget := &checkingBudget{}
	var checks sync.WaitGroup
	for range 20 {
		checks.Go(func() {
			if concurrentBudget.hasTimeLeft(clock.now()) {
				concurrentBudget.spend(clock.now(), time.Second)
			}
		})
	}
	checks.Wait()
	if concurrentBudget.hasTimeLeft(clock.now()) {
		test.Error("there is time left after 20 checks of a second")
	}
}

// No 5 minutes hold more than the budget: a check counts until at least 5
// minutes after it ended. What the budget remembers is bounded, however many
// checks there are.
func TestTheBudgetComesBackAsTimePasses(test *testing.T) {
	startedAt := time.Unix(1_800_000_000, 0)
	budget := &checkingBudget{}
	checkTimeLeft := func(sinceStart time.Duration, want bool) {
		test.Helper()
		if hasTimeLeft := budget.hasTimeLeft(startedAt.Add(sinceStart)); hasTimeLeft != want {
			test.Errorf("%v after the start: time left %v, want %v", sinceStart, hasTimeLeft, want)
		}
	}
	budget.spend(startedAt.Add(0), time.Second)
	budget.spend(startedAt.Add(30*time.Second-1), 9*time.Second)
	budget.spend(startedAt.Add(100*time.Second), 10*time.Second-1)
	checkTimeLeft(100*time.Second, true)
	budget.spend(startedAt.Add(100*time.Second), 1)
	checkTimeLeft(100*time.Second, false)
	checkTimeLeft(330*time.Second-1, false)
	checkTimeLeft(330*time.Second, true)
	budget.spend(startedAt.Add(340*time.Second), 10*time.Second)
	checkTimeLeft(340*time.Second, false)
	checkTimeLeft(430*time.Second, true)

	for second := range 3600 {
		now := startedAt.Add(time.Hour + time.Duration(second)*time.Second)
		if budget.hasTimeLeft(now) {
			budget.spend(now, time.Millisecond)
		}
		if len(budget.spells) > 12 {
			test.Fatalf("the budget remembers %d spells", len(budget.spells))
		}
	}
}

// The budget isn't locked while the hub logs that the machine waits: writing a
// line can take long, and another check would wait for it.
func TestTheBudgetIsUnlockedWhileTheWaitIsLogged(test *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	budget := &checkingBudget{}
	budget.spend(now, checkingBudgetTime)
	logCount := 0
	logger := slog.New(hookedHandler{Handler: slog.NewTextHandler(io.Discard, nil), onRecord: func() {
		logCount++
		if !budget.mutex.TryLock() {
			test.Error("the budget is locked while its line is logged")
			return
		}
		budget.mutex.Unlock()
	}})
	if budget.admit(now, logger) || logCount != 1 {
		test.Errorf("%d lines logged for a machine without time left, want 1", logCount)
	}
}

// A removed machine leaves nothing of its modules in memory, its budget
// included. A machine that is only down keeps it.
func TestARemovedMachinesModulesAreForgotten(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.serveModuleFake(test, func(fake *fakeAgent) { fake.describeModules = describing(fakeModule("fake")) })
	hub.eventually(test, "the machine's modules are known", func() bool {
		_, found := hub.dialer.ModuleReport(machine.machineID)
		return found
	})
	machine.stop()
	hub.eventually(test, "the machine is down", func() bool {
		return hub.dialer.Connections()[machine.machineID].Status != machines.ConnectionUp
	})
	if hub.dialer.findMachineModules(machine.machineID) == nil {
		test.Error("the modules of a machine that is down are forgotten")
	}
	hub.execute(test, "DELETE FROM agent_certificates WHERE machine_id = ?", machine.machineID)
	hub.execute(test, "DELETE FROM machines WHERE id = ?", machine.machineID)
	hub.dialer.Wake(machine.machineID)
	hub.eventually(test, "the machine's modules are forgotten", func() bool { return hub.dialer.findMachineModules(machine.machineID) == nil })
}
