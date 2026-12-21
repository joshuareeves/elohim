package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/hub/live"
	"elohim/internal/hub/screens"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/repeatedevent"
	"elohim/sdk"
	"elohim/sdk/schema"
	"elohim/sdk/strictjson"
)

const (
	// describeModulesInterval is how often the hub asks a connected agent
	// again what its modules are and whether they can run, after the first
	// time, which follows the first answered heartbeat.
	describeModulesInterval = 5 * time.Minute
	// describeModulesTimeout is how long the hub waits for the agent in all
	// for an answer to DescribeModules: its Detect calls take up to 11
	// seconds. The hub's checks of the answer don't count, nor do the waits for
	// their turns (runInTurn): enough hostile machines could make any answer late.
	describeModulesTimeout = 20 * time.Second
	// setModulesTimeout is how long the agent has to answer SetModules. It
	// configures the modules within 11 seconds, and may first wait as long
	// for a set from an earlier connection to be applied.
	setModulesTimeout = 30 * time.Second
)

// unavailableReasonHidden is the reason the hub shows for a module whose
// agent sent one that can't be shown: too long, or holding a character
// agentprotocol.IsForbiddenTextCharacter refuses.
const unavailableReasonHidden = "The agent's reason couldn't be shown."

// ModuleSetting is one module in the set of enabled modules the hub sends a
// machine's agent.
type ModuleSetting struct {
	// ID is the module's.
	ID string
	// Config is the module's config, which the source has checked against
	// the module's config schema. It may hold credentials: never log it.
	Config json.RawMessage
	// Revision changes with every change of the module's settings that the
	// user saves, even one that changes nothing. The agent reconfigures a
	// module only when it does, so sending the same set again changes
	// nothing.
	Revision uint64
}

// ModuleSettingsSource is where the dialer reads the set of enabled modules
// to send a machine's agent: the whole set, at most
// agentprotocol.MaximumModulesPerSet modules. The dialer reads it after each
// connection's first DescribeModules answer, after SendModules, and again
// after a SetModules that failed, at the next heartbeat. report is what the
// agent reports then, which is fresh: the set may hold only modules in it, each
// with a config that matches the module's schema there. It must be safe for
// concurrent use.
type ModuleSettingsSource interface {
	ModuleSettings(ctx context.Context, machineID string, report ModuleReport) ([]ModuleSetting, error)
}

// ModuleState is where a module is on its agent, as the agent last reported
// it.
type ModuleState string

// The states.
const (
	ModuleStateDisabled    ModuleState = "disabled"
	ModuleStateConfiguring ModuleState = "configuring"
	ModuleStateRunning     ModuleState = "running"
	ModuleStateFailed      ModuleState = "failed"
)

// ModuleFailure is the fixed code of why a module failed on its agent.
type ModuleFailure string

// The failures: the agent's own codes, and ModuleFailureOther for one the
// hub doesn't know.
const (
	ModuleFailurePanicked        ModuleFailure = "panicked"
	ModuleFailureTimedOut        ModuleFailure = "timedOut"
	ModuleFailureCrashed         ModuleFailure = "crashed"
	ModuleFailureConfigRefused   ModuleFailure = "configRefused"
	ModuleFailureDescribeInvalid ModuleFailure = "describeInvalid"
	ModuleFailureExited          ModuleFailure = "exited"
	ModuleFailureHandshakeFailed ModuleFailure = "handshakeFailed"
	ModuleFailureVersionMismatch ModuleFailure = "versionMismatch"
	ModuleFailureOther           ModuleFailure = "other"
)

// The hub's names for the protocol's module states and failures. A status
// whose state isn't here is dropped; a failure that isn't here is
// ModuleFailureOther.
var (
	moduleStateNames = map[agentprotocol.ModuleState]ModuleState{
		agentprotocol.ModuleState_MODULE_STATE_DISABLED:    ModuleStateDisabled,
		agentprotocol.ModuleState_MODULE_STATE_CONFIGURING: ModuleStateConfiguring,
		agentprotocol.ModuleState_MODULE_STATE_RUNNING:     ModuleStateRunning,
		agentprotocol.ModuleState_MODULE_STATE_FAILED:      ModuleStateFailed,
	}
	moduleFailureNames = map[agentprotocol.ModuleFailure]ModuleFailure{
		agentprotocol.ModuleFailure_MODULE_FAILURE_PANICKED:         ModuleFailurePanicked,
		agentprotocol.ModuleFailure_MODULE_FAILURE_TIMED_OUT:        ModuleFailureTimedOut,
		agentprotocol.ModuleFailure_MODULE_FAILURE_CRASHED:          ModuleFailureCrashed,
		agentprotocol.ModuleFailure_MODULE_FAILURE_CONFIG_REFUSED:   ModuleFailureConfigRefused,
		agentprotocol.ModuleFailure_MODULE_FAILURE_DESCRIBE_INVALID: ModuleFailureDescribeInvalid,
		agentprotocol.ModuleFailure_MODULE_FAILURE_EXITED:           ModuleFailureExited,
		agentprotocol.ModuleFailure_MODULE_FAILURE_HANDSHAKE_FAILED: ModuleFailureHandshakeFailed,
		agentprotocol.ModuleFailure_MODULE_FAILURE_VERSION_MISMATCH: ModuleFailureVersionMismatch,
	}
)

// ModuleRefusal is the fixed code of why the hub refused a module of an
// agent's DescribeModules answer.
type ModuleRefusal string

// ModuleRefusalDescriptionInvalid is a module whose description failed
// sdk/schema CheckDescription.
const ModuleRefusalDescriptionInvalid ModuleRefusal = "describeInvalid"

// ModuleReport is what the hub knows of the modules on a machine's agent,
// from its last answer to DescribeModules and the statuses it reported
// since. It's kept in memory only.
type ModuleReport struct {
	// Stale says the connection the report came from has ended, or a new
	// one hasn't been answered yet: it's what the agent said last, not what
	// it says now.
	Stale bool
	// DescribedAt is when, by the hub's clock, the agent last answered
	// DescribeModules.
	DescribedAt time.Time
	// Modules are the modules that passed the hub's check, by ID. Empty for
	// an agent from before modules, and for an answer refused whole.
	Modules []ReportedModule
	// Refused are the modules whose description failed the hub's check, by
	// ID.
	Refused []RefusedModule
	// Statuses are the modules' statuses, by ID, from the agent's last
	// heartbeat or SetModules answer, whichever came last. A module the
	// agent hasn't reported a status of isn't in it.
	Statuses []ModuleStatus
}

// ReportedModule is one module of a ModuleReport, checked. Its text is the
// agent's: bounded and free of characters that could hide or reorder it, but
// never to be logged or audited.
type ReportedModule struct {
	ID      string
	Title   string
	Version string
	// ConfigSchema and the capabilities' schemas are re-encoded from one
	// parse of what the agent sent, so they hold nothing a parse would drop or
	// read another way.
	ConfigSchema json.RawMessage
	Capabilities []ReportedCapability
	Events       []string
	// Panels are those that the module declares, as the hub serves them. It has
	// none if it declares none or DeclarationProblem isn't "".
	Panels screens.ModulePanels
	// DeclarationProblem is why the hub's screen validator refuses the panels
	// that the module declares, in at most 4 KiB, or "" if it accepts them or
	// there are none. The module runs all the same. It quotes the module, so
	// it's to be shown as text only.
	DeclarationProblem string
	// Available is what the module's Detect found, with Reason saying why it
	// can't run or what it found.
	Available          bool
	AvailabilityReason string
	// Contract holds the module's compiled schemas, to check config and
	// payloads against. It's safe for concurrent use; don't change it.
	Contract *schema.Contract
}

// ReportedCapability is one capability of a ReportedModule.
type ReportedCapability struct {
	Name         string
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
	ReadOnly     bool
}

// RefusedModule is a module of an agent's answer that the hub refused.
type RefusedModule struct {
	ID     string
	Reason ModuleRefusal
}

// ModuleStatus is a module's status on its agent.
type ModuleStatus struct {
	ID    string
	State ModuleState
	// Failure is set only in ModuleStateFailed.
	Failure ModuleFailure
	// Revision is that of the settings the agent last applied to the
	// module; 0 before any.
	Revision uint64
	// DroppedEventCount is how many of the module's events the agent
	// dropped since it started.
	DroppedEventCount uint64
}

// machineModules is what the dialer knows of one machine's modules, from one
// connection to the next. Make one with newMachineModules.
type machineModules struct {
	// setSignal tells the machine's connection to send the set of enabled
	// modules again. It holds one signal at most, so sending never blocks,
	// and whichever set is the newest when it's taken is sent.
	setSignal chan struct{}
	// checking bounds the time spent on the machine's descriptions. It has a
	// lock of its own.
	checking checkingBudget

	mutex sync.Mutex // guards the fields below
	// isDescribed says the agent answered DescribeModules since the hub
	// started; the fields up to statuses are its last answer.
	isDescribed bool
	describedAt time.Time
	// reported and refused are by ID.
	reported map[string]ReportedModule
	refused  []RefusedModule
	statuses map[string]ModuleStatus
	// isStale says the connection that answered has ended, or the current
	// one hasn't answered yet.
	isStale bool
	// client is the agent's while a connection is up, and nil otherwise.
	client agentprotocol.AgentClient
	// sent are the IDs of the modules in the last set the hub sent on the
	// current connection, from the moment it's sent. Only their events are
	// kept.
	sent map[string]struct{}
	// callsInFlight counts the capability calls that wait for the agent.
	callsInFlight int
	// events are the latest kept events, oldest first, at most
	// moduleEventRingSize.
	events []ModuleEvent
	// droppedEventCount counts the events the hub dropped since it started.
	droppedEventCount uint64
	// eventTokens and lastEventRefill are the machine's token bucket for
	// events.
	eventTokens     float64
	lastEventRefill time.Time
	// droppedEventLog decides what is logged of the dropped events.
	droppedEventLog repeatedevent.Event
}

func newMachineModules() *machineModules {
	return &machineModules{
		setSignal: make(chan struct{}, 1),
		reported:  map[string]ReportedModule{}, statuses: map[string]ModuleStatus{}, sent: map[string]struct{}{},
		events: make([]ModuleEvent, 0, moduleEventRingSize),
		droppedEventLog: repeatedevent.Event{
			StartMessage:    "dropping a machine's module events: from a module that isn't enabled, undeclared, invalid or over the rate limit",
			ContinueMessage: "still dropping a machine's module events",
			EndMessage:      "no longer dropping a machine's module events",
		},
	}
}

// findMachineModules returns what the dialer knows of the machine's modules,
// or nil when it has never connected to the machine's agent since the hub
// started. Readers use it, so that a machine ID from outside adds nothing.
func (dialer *Dialer) findMachineModules(machineID string) *machineModules {
	dialer.mutex.Lock()
	defer dialer.mutex.Unlock()
	return dialer.machineModules[machineID]
}

// machineModulesOf returns what the dialer knows of the machine's modules,
// the same each time. Only a connection to the machine's agent calls it.
func (dialer *Dialer) machineModulesOf(machineID string) *machineModules {
	dialer.mutex.Lock()
	defer dialer.mutex.Unlock()
	known, found := dialer.machineModules[machineID]
	if !found {
		known = newMachineModules()
		dialer.machineModules[machineID] = known
	}
	return known
}

// forgetModules drops what the dialer knows of a removed machine's modules.
// Only the machine's one goroutine calls it, while it has no connection.
func (dialer *Dialer) forgetModules(machineID string) {
	dialer.mutex.Lock()
	defer dialer.mutex.Unlock()
	delete(dialer.machineModules, machineID)
}

// SendModules has the machine's connection send its agent the set of enabled
// modules again, as ModuleSettingsSource has it when the connection gets to
// it. Signals that come before then are one: the newest set is sent once. A
// machine that isn't connected gets the set when it connects. Call it after
// a change of the machine's set is committed. It also publishes, on the
// machine's own topic, that its modules changed, whether it's connected or not:
// what they are to a page doesn't wait for the agent. It never blocks.
func (dialer *Dialer) SendModules(machineID string) {
	dialer.publishModuleChange(machineID, dialer.logger)
	known := dialer.findMachineModules(machineID)
	if known == nil {
		// It sends the set when it first connects.
		return
	}
	select {
	case known.setSignal <- struct{}{}:
	default:
		// A signal waits already, and the set read when it's taken is the
		// newest.
	}
}

// ModuleReport returns what the hub knows of the modules on the machine's
// agent; found is false when the agent hasn't answered DescribeModules since
// the hub started. The report and what it holds are the caller's, except each
// module's Contract and Panels, which are shared.
func (dialer *Dialer) ModuleReport(machineID string) (report ModuleReport, found bool) {
	known := dialer.findMachineModules(machineID)
	if known == nil {
		return ModuleReport{}, false
	}
	return known.report()
}

// report is ModuleReport for these modules.
func (modules *machineModules) report() (report ModuleReport, found bool) {
	modules.mutex.Lock()
	defer modules.mutex.Unlock()
	if !modules.isDescribed {
		return ModuleReport{}, false
	}
	report = ModuleReport{
		Stale: modules.isStale, DescribedAt: modules.describedAt,
		Modules:  make([]ReportedModule, 0, len(modules.reported)),
		Refused:  slices.Clone(modules.refused),
		Statuses: make([]ModuleStatus, 0, len(modules.statuses)),
	}
	for _, module := range modules.reported {
		report.Modules = append(report.Modules, module)
	}
	slices.SortFunc(report.Modules, func(first, second ReportedModule) int { return strings.Compare(first.ID, second.ID) })
	for _, moduleStatus := range modules.statuses {
		report.Statuses = append(report.Statuses, moduleStatus)
	}
	slices.SortFunc(report.Statuses, func(first, second ModuleStatus) int { return strings.Compare(first.ID, second.ID) })
	return report, true
}

// keepModules runs the module RPCs of a connection whose machine is up,
// until ctx is cancelled: DescribeModules at once and every
// describeModulesInterval, SetModules after the first answer and whenever
// SendModules signals the machine, and the module event stream after the
// first SetModules that succeeded: before a set is sent the hub would drop the
// events the agent has waiting, as from modules it hasn't enabled. A call that
// failed is made again after the next heartbeat, which heartbeats
// signals. A DescribeModules that fails after an earlier one was answered
// doesn't hold back SetModules. One that is due waits, for a heartbeat at which
// there is some, while the machine has no checking time left (checkingBudget),
// also on the machine's next connection. An agent from before modules is asked
// nothing more on this connection, and has none. Nothing of it runs any more
// when it returns, and the machine's report is marked stale then.
func (dialer *Dialer) keepModules(
	ctx context.Context, client agentprotocol.AgentClient, machine machineFacts, heartbeats <-chan struct{}, logger *slog.Logger,
) {
	known := dialer.machineModulesOf(machine.id)
	known.connect(client)
	defer known.disconnect()
	describeTicks, stopDescribeTicks := dialer.startDescribeTicks(describeModulesInterval)
	defer stopDescribeTicks()
	var eventStreamer sync.WaitGroup
	defer eventStreamer.Wait()

	// isDescribed says a DescribeModules was answered on this connection.
	isDescribed, isStreaming := false, false
	needsDescribe, needsSet := true, true
	for {
		// The set goes before a repeated DescribeModules, which may take its
		// whole deadline to fail: also one signalled while the last call ran.
		select {
		case <-known.setSignal:
			needsSet = true
		default:
		}
		if isDescribed && needsSet {
			needsSet = !dialer.setModules(ctx, client, machine.id, known, logger)
			if !needsSet && !isStreaming {
				isStreaming = true
				eventStreamer.Go(func() { dialer.keepStreamingModuleEvents(ctx, client, machine.id, known, logger) })
			}
		}
		if needsDescribe && known.checking.admit(dialer.now(), logger) {
			describeError := dialer.describeModules(ctx, client, machine.id, known, logger)
			switch {
			case ctx.Err() != nil:
				return
			case errors.Is(describeError, errCheckingBudgetSpent):
				// Finds that it has to wait, and logs it.
				continue
			case describeError == nil:
				needsDescribe = false
				if !isDescribed {
					isDescribed = true
					// The set has waited for this answer.
					continue
				}
			case !isDescribed && status.Code(describeError) == codes.Unimplemented:
				logger.Info("the agent has no modules: it's from before them; not asking again on this connection")
				// Its report, of no modules, is fresh while the connection lasts.
				if known.keepDescription(dialer.now(), nil, nil) {
					dialer.publishModuleChange(machine.id, logger)
				}
				<-ctx.Done()
				return
			default:
				// Only the status code: the status text is the agent's.
				logger.Warn("asking the agent for its modules failed; asking again at the next heartbeat",
					"code", status.Code(describeError).String())
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-heartbeats:
		case <-describeTicks:
			needsDescribe = true
		case <-known.setSignal:
			needsSet = true
		}
	}
}

// connect records that a connection to the machine's agent is up, with no set
// sent on it yet.
func (modules *machineModules) connect(client agentprotocol.AgentClient) {
	modules.mutex.Lock()
	defer modules.mutex.Unlock()
	modules.client = client
	modules.isStale = true
	clear(modules.sent)
}

// disconnect records that the connection has ended: the report is stale.
func (modules *machineModules) disconnect() {
	modules.mutex.Lock()
	defer modules.mutex.Unlock()
	modules.client = nil
	modules.isStale = true
	clear(modules.sent)
}

// describeModules asks the agent for its modules and keeps what passes the
// hub's check of the answer as the machine's report, whatever it refused of
// it. It publishes that the machine's modules changed if they aren't as the last
// answer had them. It returns an error, whose text may be the agent's, when the
// call failed: nothing of its answer is kept then.
func (dialer *Dialer) describeModules(
	ctx context.Context, client agentprotocol.AgentClient, machineID string, known *machineModules, logger *slog.Logger,
) error {
	answer, callError := dialer.receiveModuleDescriptions(ctx, client, &known.checking)
	if callError != nil {
		return callError
	}
	switch {
	case answer.rejection != "":
		logger.Warn("the agent's modules were refused whole: it reports none", "reason", answer.rejection)
	case len(answer.reported) < answer.moduleCount:
		logger.Warn("some of the agent's modules were refused",
			"refusedCount", answer.moduleCount-len(answer.reported), "keptCount", len(answer.reported))
	}
	if known.keepDescription(dialer.now(), answer.reported, answer.refused) {
		dialer.publishModuleChange(machineID, logger)
	}
	return nil
}

// receiveModuleDescriptions calls DescribeModules and checks each module as it
// arrives, one at a time over all machines (runInTurn), so that no more than one
// is held unchecked. A machine waits for at most one check of each other per
// module, by the order that runInTurn keeps. It stops reading at one that
// refuses the whole answer. The time each check takes comes off budget, and
// nothing else does: the wait for the agent, or for the check's turn, isn't the
// hub's work. When nothing is left it stops with errCheckingBudgetSpent before
// the next module.
func (dialer *Dialer) receiveModuleDescriptions(
	ctx context.Context, client agentprotocol.AgentClient, budget *checkingBudget,
) (describedModules, error) {
	callContext, cancelCall := context.WithCancelCause(ctx)
	// Also ends a stream that wasn't read to its end.
	defer cancelCall(nil)
	timeLeft := describeModulesTimeout
	// awaitAgent runs wait, which waits for the agent, and ends the call once
	// the hub has waited for describeModulesTimeout in all.
	awaitAgent := func(wait func() error) error {
		waitStartedAt := time.Now()
		timeout := time.AfterFunc(timeLeft, func() { cancelCall(context.DeadlineExceeded) })
		waitError := wait()
		timeout.Stop()
		timeLeft -= time.Since(waitStartedAt)
		if status.Code(waitError) == codes.Canceled && errors.Is(context.Cause(callContext), context.DeadlineExceeded) {
			return status.FromContextError(context.DeadlineExceeded).Err()
		}
		return waitError
	}
	var stream grpc.ServerStreamingClient[agentprotocol.ModuleDescription]
	openError := awaitAgent(func() (openError error) {
		stream, openError = client.DescribeModules(callContext, &agentprotocol.DescribeModulesRequest{})
		return openError
	})
	if openError != nil {
		return describedModules{}, openError
	}
	answer := describedModules{seen: map[string]struct{}{}}
	for {
		var module *agentprotocol.ModuleDescription
		receiveError := awaitAgent(func() (receiveError error) {
			module, receiveError = stream.Recv()
			return receiveError
		})
		if errors.Is(receiveError, io.EOF) {
			return answer, nil
		}
		if receiveError != nil {
			return describedModules{}, receiveError
		}
		if !budget.hasTimeLeft(dialer.now()) {
			return describedModules{}, errCheckingBudgetSpent
		}
		if answer.add(module) {
			waitError := runInTurn(ctx, dialer.moduleCheckTurn, func() {
				checkStartedAt := dialer.now()
				checked, isValid := dialer.checkModule(module)
				checkEndedAt := dialer.now()
				budget.spend(checkEndedAt, checkEndedAt.Sub(checkStartedAt))
				answer.keep(module.GetId(), checked, isValid)
			})
			if waitError != nil {
				return describedModules{}, waitError
			}
		}
		if answer.rejection != "" {
			return answer, nil
		}
	}
}

// runInTurn runs check once no other that shares turn runs, or returns an error
// wrapping ctx's if that ends first. Those that wait go in the order they came:
// Go's specification doesn't promise that, but its runtime queues the senders
// that a channel blocks. TestMachinesTakeTurnsAtTheirChecks fails if one that has
// just had its turn can go before one that waits, and
// TestAnOrdinaryMachineGetsItsModulesBesideHostileOnes if several that wait go
// in another order.
//
// The hub checks what agents send one at a time, over all machines, where a
// check can take a few hundred megabytes: one module's description
// (Dialer.moduleCheckTurn) and one capability's result (resultCheckTurn).
func runInTurn(ctx context.Context, turn chan struct{}, check func()) error {
	select {
	case turn <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("waiting for the turn of a check: %w", ctx.Err())
	}
	defer func() { <-turn }()
	check()
	return nil
}

// keepDescription makes an answer to DescribeModules, as checked, the
// machine's report, which is fresh from now on. It reports whether the agent
// describes its modules otherwise than in its last answer, on whichever
// connection; before the first one it had none.
func (modules *machineModules) keepDescription(describedAt time.Time, reported []ReportedModule, refused []RefusedModule) (hasChanged bool) {
	modules.mutex.Lock()
	defer modules.mutex.Unlock()
	hasChanged = len(reported) != len(modules.reported) || !slices.Equal(refused, modules.refused)
	for _, module := range reported {
		hasChanged = hasChanged || !isSameDescription(module, modules.reported[module.ID])
	}
	modules.isDescribed = true
	modules.isStale = false
	modules.describedAt = describedAt
	clear(modules.reported)
	for _, module := range reported {
		modules.reported[module.ID] = module
	}
	modules.refused = refused
	return hasChanged
}

// isSameDescription says whether an agent described first and second in the same
// words. Their contracts are compiled from those, so they aren't compared.
func isSameDescription(first, second ReportedModule) bool {
	first.Contract, second.Contract = nil, nil
	return reflect.DeepEqual(first, second)
}

// The fixed codes, in the log, of why the hub refused an agent's
// DescribeModules answer whole.
const (
	rejectionTooManyModules = "tooManyModules"
	rejectionCoreModule     = "coreModule"
	rejectionRepeatedModule = "repeatedModule"
)

// describedModules is an agent's DescribeModules answer, checked as it arrives.
type describedModules struct {
	// moduleCount is how many modules have arrived.
	moduleCount int
	// seen are the IDs that have.
	seen map[string]struct{}
	// reported and refused are those that passed the hub's check and those
	// that didn't, in the order they came.
	reported []ReportedModule
	refused  []RefusedModule
	// rejection is the fixed code of why the whole answer is refused, or "";
	// reported and refused are empty then.
	rejection string
}

// add counts the answer's next module, which is hostile like anything an agent
// sends, and says whether it's still to be checked on its own (keep). More than
// agentprotocol.MaximumReportedModules modules, one that is core, or an ID twice
// refuses the whole answer. One with an ID that isn't one is dropped and only
// counted, since nothing of it can be shown. One with more capabilities or
// events than a module may have is refused here: a message full of empty ones
// takes 16 MB, which it would hold while it waits for its check. Don't call it
// on a refused answer.
func (modules *describedModules) add(module *agentprotocol.ModuleDescription) (needsCheck bool) {
	modules.moduleCount++
	_, isRepeated := modules.seen[module.GetId()]
	switch {
	case modules.moduleCount > agentprotocol.MaximumReportedModules:
		modules.rejection = rejectionTooManyModules
	case module.GetId() == sdk.CoreModuleID:
		modules.rejection = rejectionCoreModule
	case isRepeated:
		modules.rejection = rejectionRepeatedModule
	}
	if modules.rejection != "" {
		modules.reported, modules.refused = nil, nil
		return false
	}
	modules.seen[module.GetId()] = struct{}{}
	if sdk.CheckModuleID(module.GetId()) != nil {
		return false
	}
	if len(module.GetCapabilities()) > sdk.MaximumCapabilities || len(module.GetEventNames()) > sdk.MaximumEvents {
		modules.keep(module.GetId(), ReportedModule{}, false)
		return false
	}
	return true
}

// keep adds what became of the check of the module moduleID, which is refused,
// by ID, unless it's valid.
func (modules *describedModules) keep(moduleID string, checked ReportedModule, isValid bool) {
	if !isValid {
		modules.refused = append(modules.refused, RefusedModule{ID: moduleID, Reason: ModuleRefusalDescriptionInvalid})
		return
	}
	modules.reported = append(modules.reported, checked)
}

// checkModuleDescription checks one module of an answer (sdk/schema
// CheckDescription) and returns it as the hub keeps it, or reports that it
// failed. The check's reason quotes the module, so it goes nowhere. Panels that
// screenValidator refuses don't fail it: the module has a DeclarationProblem
// then. describedModules.add has bounded its capabilities, which are copied here.
func checkModuleDescription(module *agentprotocol.ModuleDescription, screenValidator *screens.Validator) (ReportedModule, bool) {
	description := sdk.Description{
		ID: module.GetId(), Title: module.GetTitle(), Version: module.GetVersion(), ConfigSchema: module.GetConfigSchema(),
		Capabilities: make([]sdk.Capability, 0, len(module.GetCapabilities())),
		Events:       module.GetEventNames(), Panels: module.GetPanels(),
	}
	for _, capability := range module.GetCapabilities() {
		description.Capabilities = append(description.Capabilities, sdk.Capability{
			Name: capability.GetName(), InputSchema: capability.GetInputSchema(), OutputSchema: capability.GetOutputSchema(),
			ReadOnly: capability.GetReadOnly(),
		})
	}
	contract, checkError := schema.CheckDescription(description)
	if checkError != nil {
		return ReportedModule{}, false
	}
	checked := ReportedModule{
		ID: description.ID, Title: description.Title, Version: description.Version,
		Capabilities: make([]ReportedCapability, 0, len(description.Capabilities)),
		Events:       slices.Clone(description.Events),
		Available:    module.GetAvailable(), AvailabilityReason: shownReason(module.GetAvailabilityReason()),
		Contract: contract,
	}
	var encodeError error
	if checked.ConfigSchema, encodeError = reencode(description.ConfigSchema, parseNested); encodeError != nil {
		return ReportedModule{}, false
	}
	for _, capability := range description.Capabilities {
		input, inputError := reencode(capability.InputSchema, parseNested)
		output, outputError := reencode(capability.OutputSchema, parseNested)
		if inputError != nil || outputError != nil {
			return ReportedModule{}, false
		}
		checked.Capabilities = append(checked.Capabilities, ReportedCapability{
			Name: capability.Name, InputSchema: input, OutputSchema: output, ReadOnly: capability.ReadOnly,
		})
	}
	if len(description.Panels) > 0 {
		var panelsError error
		if checked.Panels, panelsError = screenValidator.ValidateModule(description.Panels, panelScope(checked)); panelsError != nil {
			checked.DeclarationProblem = panelsError.Error()
		}
	}
	return checked, true
}

// panelScope returns what the module's panels may bind to: what it declares
// beside them.
func panelScope(module ReportedModule) screens.Module {
	scope := screens.Module{
		ID: module.ID, Capabilities: make(map[string]screens.Capability, len(module.Capabilities)), Events: module.Contract.Events,
	}
	for _, capability := range module.Capabilities {
		scope.Capabilities[capability.Name] = screens.Capability{ReadOnly: capability.ReadOnly}
	}
	return scope
}

// parseNested parses a schema, or a payload checked against one, the strict
// way and nested no deeper than sdk.MaximumSchemaDepth levels, as the check
// it passed did.
func parseNested(document []byte) (any, error) {
	return strictjson.ParseLimitingDepth(document, sdk.MaximumSchemaDepth)
}

// reencode parses document once, with parse, and returns it encoded again
// from that parse. The document has passed its check already; reencode fails
// only on what the check would have refused.
func reencode(document []byte, parse func([]byte) (any, error)) (json.RawMessage, error) {
	parsed, parseError := parse(document)
	if parseError != nil {
		return nil, fmt.Errorf("parsing a checked document: %w", parseError)
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	// As the document had it: escaping <, > and & would only make it longer.
	encoder.SetEscapeHTML(false)
	if encodeError := encoder.Encode(parsed); encodeError != nil {
		return nil, fmt.Errorf("encoding a checked document: %w", encodeError)
	}
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n")), nil
}

// shownReason returns an agent's availability reason if it may be shown as
// it is, at most sdk.MaximumReasonSize bytes without a character
// agentprotocol.IsForbiddenTextCharacter refuses, and the hub's own text
// otherwise.
func shownReason(reason string) string {
	if !isShowableText(reason, sdk.MaximumReasonSize) {
		return unavailableReasonHidden
	}
	return reason
}

// isShowableText reports whether text from an agent is at most maximumBytes
// bytes, with no character agentprotocol.IsForbiddenTextCharacter refuses
// (invalid UTF-8 among them).
func isShowableText(text string, maximumBytes int) bool {
	if len(text) > maximumBytes {
		return false
	}
	for _, character := range text {
		if agentprotocol.IsForbiddenTextCharacter(character) {
			return false
		}
	}
	return true
}

// setModules sends the agent the machine's set of enabled modules, as the
// source has it now, and reports whether the agent took it. From the moment
// it's sent, events are kept only from the modules in it. The statuses in the
// answer are recorded, and published if they changed. An answer the hub
// refuses whole (checkModuleStatuses) counts as a failure.
func (dialer *Dialer) setModules(
	ctx context.Context, client agentprotocol.AgentClient, machineID string, known *machineModules, logger *slog.Logger,
) bool {
	// Without a report there is no module to send, which the empty one says.
	report, _ := known.report()
	settings, sourceError := dialer.moduleSettings.ModuleSettings(ctx, machineID, report)
	if sourceError != nil {
		if ctx.Err() == nil {
			logger.Error("reading the machine's enabled modules failed; sending them at the next heartbeat", "error", sourceError)
		}
		return false
	}
	if len(settings) > agentprotocol.MaximumModulesPerSet {
		logger.Error("not sending the machine's enabled modules: there are more than an agent takes", "moduleCount", len(settings))
		return false
	}
	request := &agentprotocol.SetModulesRequest{Modules: make([]*agentprotocol.ModuleSetting, 0, len(settings))}
	sent := make(map[string]struct{}, len(settings))
	for _, setting := range settings {
		request.Modules = append(request.Modules, &agentprotocol.ModuleSetting{Id: setting.ID, Config: setting.Config, Revision: setting.Revision})
		sent[setting.ID] = struct{}{}
	}
	// Before the call: the agent may send a module's first events before its
	// answer. Nothing to undo if the call fails, as the set is sent again.
	known.markSent(sent)
	callContext, cancelCall := context.WithTimeout(ctx, setModulesTimeout)
	defer cancelCall()
	response, callError := client.SetModules(callContext, request)
	if ctx.Err() != nil {
		return false
	}
	if callError != nil {
		logger.Warn("sending the agent its enabled modules failed; sending them again at the next heartbeat", "code", status.Code(callError).String())
		return false
	}
	statuses, isValid := checkModuleStatuses(response.GetModules())
	if !isValid {
		logger.Warn("the agent's answer to its enabled modules was refused whole; sending them again at the next heartbeat")
	}
	if known.recordSetStatuses(statuses) {
		dialer.publishModuleChange(machineID, logger)
	}
	return isValid
}

// markSent makes sent, the IDs of the modules in a set that is about to be
// sent, the modules whose events are kept.
func (modules *machineModules) markSent(sent map[string]struct{}) {
	modules.mutex.Lock()
	defer modules.mutex.Unlock()
	modules.sent = sent
}

// recordSetStatuses records the statuses of a SetModules answer, except those
// of modules that weren't in the set sent. It reports whether one of the
// modules' statuses changed.
func (modules *machineModules) recordSetStatuses(statuses []ModuleStatus) (hasChanged bool) {
	modules.mutex.Lock()
	defer modules.mutex.Unlock()
	for _, moduleStatus := range statuses {
		if _, wasSent := modules.sent[moduleStatus.ID]; !wasSent {
			continue
		}
		hasChanged = modules.hasStatusChanged(moduleStatus) || hasChanged
		modules.statuses[moduleStatus.ID] = moduleStatus
	}
	return hasChanged
}

// hasStatusChanged reports whether moduleStatus says something else than the
// recorded status of its module, or is its first. The number of dropped events
// alone is no change: a noisy module's rises with every heartbeat. The mutex
// must be held.
func (modules *machineModules) hasStatusChanged(moduleStatus ModuleStatus) bool {
	recorded, isRecorded := modules.statuses[moduleStatus.ID]
	recorded.DroppedEventCount = moduleStatus.DroppedEventCount
	return !isRecorded || recorded != moduleStatus
}

// replaceStatuses records statuses, every module's, in place of the last ones.
// It reports whether one of them changed, a module without one any more
// included.
func (modules *machineModules) replaceStatuses(statuses []ModuleStatus) (hasChanged bool) {
	modules.mutex.Lock()
	defer modules.mutex.Unlock()
	hasChanged = len(statuses) != len(modules.statuses)
	for _, moduleStatus := range statuses {
		hasChanged = modules.hasStatusChanged(moduleStatus) || hasChanged
	}
	clear(modules.statuses)
	for _, moduleStatus := range statuses {
		modules.statuses[moduleStatus.ID] = moduleStatus
	}
	return hasChanged
}

// publishModuleChange publishes that a module on the machine changed, in its
// settings, its description or its status, on the machine's own topic only: the
// fleet's is for what a list of machines shows. It's published here and not by
// machines.Registry.PublishChanges, which compares only what a machine is shown
// as.
func (dialer *Dialer) publishModuleChange(machineID string, logger *slog.Logger) {
	topic := live.Topic{Kind: live.MachineState, MachineID: machineID}
	if publishError := dialer.livePublisher.Publish(topic, live.ChangeData{}); publishError != nil {
		logger.Error("publishing a changed module failed; open pages show it when they refetch", "error", publishError)
	}
}

// recordModuleStatuses records the statuses a heartbeat's answer carries,
// which are every module's, in place of the last ones, and publishes that they
// changed if they did. A list the hub refuses whole (checkModuleStatuses)
// leaves the last ones as they were.
func (dialer *Dialer) recordModuleStatuses(machineID string, reported []*agentprotocol.ModuleStatus, logger *slog.Logger) {
	statuses, isValid := checkModuleStatuses(reported)
	if !isValid {
		logger.Warn("the module statuses in a heartbeat's answer were refused")
		return
	}
	if dialer.machineModulesOf(machineID).replaceStatuses(statuses) {
		dialer.publishModuleChange(machineID, logger)
	}
}

// checkModuleStatuses checks the module statuses an agent reported. More than
// agentprotocol.MaximumReportedModules, or an ID twice, refuses them all
// (isValid is false). A status with an ID that isn't one, core among them, or
// a state the hub doesn't know is dropped; a failure it doesn't know is
// ModuleFailureOther, and a failure outside ModuleStateFailed is cleared.
func checkModuleStatuses(reported []*agentprotocol.ModuleStatus) (statuses []ModuleStatus, isValid bool) {
	if len(reported) > agentprotocol.MaximumReportedModules {
		return nil, false
	}
	seen := make(map[string]struct{}, len(reported))
	statuses = make([]ModuleStatus, 0, len(reported))
	for _, moduleStatus := range reported {
		if _, isRepeated := seen[moduleStatus.GetId()]; isRepeated {
			return nil, false
		}
		seen[moduleStatus.GetId()] = struct{}{}
		state, isKnown := moduleStateNames[moduleStatus.GetState()]
		if !isKnown || sdk.CheckModuleID(moduleStatus.GetId()) != nil {
			continue
		}
		checked := ModuleStatus{
			ID: moduleStatus.GetId(), State: state, Revision: moduleStatus.GetRevision(), DroppedEventCount: moduleStatus.GetDroppedEventCount(),
		}
		if state == ModuleStateFailed {
			checked.Failure = ModuleFailureOther
			if failure, isKnownFailure := moduleFailureNames[moduleStatus.GetFailure()]; isKnownFailure {
				checked.Failure = failure
			}
		}
		statuses = append(statuses, checked)
	}
	return statuses, true
}
