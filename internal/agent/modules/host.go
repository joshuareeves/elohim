// Package modules is the agent's module host (spec m1/module-sdk): it runs
// the modules built into the agent in process, and others in processes of
// their own (Programs), the set the hub enables with their config, and
// contains what a module does wrong. Every call has a deadline. In process,
// a module that panics, hangs or whose event stream breaks is failed and
// called for nothing more until the hub sends a new revision of its
// settings. Out of process, one whose call passes its deadline, whose
// process exits or whose start fails is killed and started again, with
// backoff, until it's disabled or reconfigured; one that speaks no protocol
// version the agent does is failed instead. In both, output over its limits
// or not matching its schema is refused, and the module goes on; events are
// rate-limited per module. A disabled module runs nothing of its own: only
// Describe, once as the host starts, and Detect, when asked, are called on
// it, out of process in a process started for that call alone.
//
// The enabled set and its config live in memory only: after a restart only
// the core runs until the hub sends them again.
package modules

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"elohim/internal/shared/repeatedevent"
	"elohim/sdk"
	"elohim/sdk/plugin"
	"elohim/sdk/schema"
)

// The deadlines of a module's calls. At the deadline the call's context is
// cancelled; a call that returns within gracePeriod after it fails with a
// timeout, and one that doesn't is abandoned and its module failed.
const (
	describeTimeout  = 5 * time.Second
	detectTimeout    = 10 * time.Second
	configureTimeout = 10 * time.Second
	// executeTimeout applies unless the caller's context ends sooner.
	executeTimeout = 30 * time.Second
	// collectTimeout keeps a collection with a slow module within a third
	// of the 15-second interval, grace included.
	collectTimeout = 4 * time.Second
	gracePeriod    = time.Second
)

const (
	// maximumSamplesPerCollect caps one Collect answer; over it the whole
	// answer is refused. It's four times the series an agent may have, so
	// the limits stage still gets to choose which series to keep.
	maximumSamplesPerCollect = sdk.MaximumSamplesPerCollect
	// eventBurst is how many events a module may send at once; after it,
	// one a second (eventInterval).
	eventBurst    = 10
	eventInterval = time.Second
	// eventQueueSize is how many accepted events wait for whoever reads
	// Events. Past it, new ones are dropped and counted. It matches the
	// latest events the hub keeps per machine.
	eventQueueSize = 100
	// maximumLoggedTextBytes caps a panic value in the log, which a module
	// chooses.
	maximumLoggedTextBytes = 512
)

// SeriesLimitEvent is the event the agent raises, from module core, when a
// module's series are dropped over the limit on their number, once per module
// each time it's configured. Its summary names the module and the count.
const SeriesLimitEvent = "series_limit_reached"

// State is where a module is in its life on this agent.
type State string

// The states. Only the state and its Reason reach the hub, never a module's
// own text.
const (
	// StateDisabled is a module the hub hasn't enabled.
	StateDisabled State = "disabled"
	// StateConfiguring is an enabled module whose Configure hasn't
	// returned.
	StateConfiguring State = "configuring"
	// StateRunning is an enabled, configured module.
	StateRunning State = "running"
	// StateFailed is a module that did something the host contains (its
	// Reason says what). It's called for nothing, Detect included, until the
	// hub sends a new revision of its settings or the agent restarts, or,
	// out of process, until it's started again.
	StateFailed State = "failed"
)

// Reason is the fixed code of why a module failed.
type Reason string

// The reasons.
const (
	// ReasonPanicked is a panic in a call or in the event stream.
	ReasonPanicked Reason = "panicked"
	// ReasonTimedOut is a call that didn't return within a second of its
	// deadline, or a Configure that returned after it; out of process, any
	// call that passed its deadline.
	ReasonTimedOut Reason = "timedOut"
	// ReasonCrashed is an event stream that ended before it was stopped.
	ReasonCrashed Reason = "crashed"
	// ReasonExited is an out-of-process module whose process ended before
	// it was stopped: it exited, crashed or panicked.
	ReasonExited Reason = "exited"
	// ReasonHandshakeFailed is an out-of-process module whose process
	// couldn't be started or didn't complete go-plugin's handshake in time.
	ReasonHandshakeFailed Reason = "handshakeFailed"
	// ReasonVersionMismatch is an out-of-process module that speaks no
	// module protocol version the agent does. It isn't started again until
	// its settings change.
	ReasonVersionMismatch Reason = "versionMismatch"
	// ReasonConfigRefused is a config that doesn't match the module's
	// schema, or that Configure refused.
	ReasonConfigRefused Reason = "configRefused"
	// ReasonDescribeInvalid is a Describe answer that failed its check or
	// whose ID isn't the one the module is registered under. Such a module
	// isn't offered, and can't be enabled.
	ReasonDescribeInvalid Reason = "describeInvalid"
)

// Setting is the hub's word on one enabled module.
type Setting struct {
	// ID is the module's.
	ID string
	// Config is the module's config, which the host checks against its
	// config schema before Configure sees it.
	Config json.RawMessage
	// Revision changes with every change the user saves, even one that
	// changes nothing. The host reconfigures a module only when it does.
	Revision uint64
}

// Status is a module's state as the agent reports it.
type Status struct {
	ID    string
	State State
	// Reason is set only in StateFailed.
	Reason Reason
	// Revision is the revision of the settings last applied; 0 before any.
	Revision uint64
	// Availability is the last Detect answer; while failed, the one before
	// the failure. When Detect itself failed (an error, a timeout, a panic),
	// it's unavailable with the host's own reason saying which; a reason of
	// the module's that can't be shown is replaced by the host's too.
	Availability sdk.Availability
	// DroppedEvents counts the module's events dropped since the agent
	// started: undeclared, too long, over the rate limit, or past a full
	// queue.
	DroppedEvents uint64
}

// Event is an event accepted from a module, or raised by the host about one.
type Event struct {
	// Module is the ID of the module that sent it, or sdk.CoreModuleID for
	// the host's own, whose summary names the module.
	Module  string
	Name    string
	Summary string
	// Time is when the host accepted it, by the agent's clock.
	Time time.Time
}

// Host runs the agent's built-in modules. Make it with New; it's safe for
// concurrent use.
type Host struct {
	now    func() time.Time
	logger *slog.Logger
	// lifetime is what every module call's context and every event stream's
	// derives from: it ends when New's context does or Close is called, so
	// the agent's shutdown reaches the modules, and no caller's cancellation
	// does.
	lifetime    context.Context
	endLifetime context.CancelFunc
	// modules are the registered modules by ID, set by New and never
	// changed after.
	modules map[string]*module
	// order is the modules' IDs, sorted: the order of every list.
	order []string
	// events holds accepted events for whoever reads Events.
	events chan Event
	// applySlot holds a token while an Apply runs, so applies run one at a
	// time.
	applySlot chan struct{}
	// applyQueueMutex guards the three fields after it, which tell an Apply
	// that waited for its slot whether a newer one replaced it.
	applyQueueMutex sync.Mutex
	// applyArrivals numbers the Apply calls as they arrive.
	applyArrivals uint64
	// waitingApplies are the numbers of those waiting for the slot.
	waitingApplies map[uint64]struct{}
	// lastApplied is the number of the newest Apply that was applied.
	lastApplied uint64
	// streams counts the goroutines that watch event streams, which Close
	// waits for.
	streams sync.WaitGroup
	// background counts the goroutines that kill and restart module
	// processes, which Close waits for.
	background sync.WaitGroup
	// socketFolder is Programs.SocketFolder.
	socketFolder string
	// startRestartWait starts the wait before a module's restart:
	// time.NewTimer, which tests replace.
	startRestartWait func(delay time.Duration) *time.Timer

	// mutex guards the fields each module's comment says it guards, and
	// those of its instance.
	mutex sync.Mutex
}

// module is one registered module.
type module struct {
	id string
	// constructor makes its instances in process, and program starts them
	// out of process: one of the two is set.
	constructor sdk.Constructor
	program     *Program
	// description is the Describe answer from New, kept. Only an offered
	// module has one that passed the check.
	description sdk.Description
	isOffered   bool

	// The fields below are guarded by the host's mutex.

	isEnabled bool
	revision  uint64
	// config is the config last applied while the module is enabled, and
	// nil while it's disabled. The host keeps it so that task d's restart of
	// an out-of-process module can configure it again.
	config        json.RawMessage
	state         State
	reason        Reason
	availability  sdk.Availability
	droppedEvents uint64
	// generation changes whenever the module's state does, so the outcome
	// of a call changes the module only if nothing has since.
	generation uint64
	// running is the configured instance while the module is running, and
	// nil otherwise: a disabled or failed module has no instance, compiled
	// schemas or event stream.
	running *instance
	// eventTokens and lastRefill are the module's token bucket for events.
	eventTokens float64
	lastRefill  time.Time
	// Out of process: runningSince is when the module last became running,
	// zero since it failed; restartDelay is the wait before its next start
	// after a failure; stopRestart, closed, ends a wait in progress, and is
	// nil otherwise.
	runningSince time.Time
	restartDelay time.Duration
	stopRestart  chan struct{}
	// processSlot, of capacity 1, is full while a process of the module
	// may live: whoever starts one fills it first, and empties it once the
	// process has ended, so a new one never starts beside the old one, whose
	// port or lock file it may need. New's Describe runs alone, without it.
	// Not guarded by the mutex.
	processSlot chan struct{}
	// droppedEventLog, rejectedOutputLog and failedCollectionLog decide
	// what is logged of each.
	droppedEventLog, rejectedOutputLog, failedCollectionLog repeatedevent.Event
}

// instance is a configured instance of a module. The host makes a fresh one
// on every enable and reconfigure, so a hung call on an old one never
// overlaps the new one.
type instance struct {
	implementation sdk.Module
	contract       *schema.Contract
	// generation is the module's generation the instance was configured in.
	generation uint64
	// stopEvents cancels the event stream's context.
	stopEvents context.CancelFunc
	// process is the instance's process out of process, and nil in
	// process.
	process *plugin.Client
	// isSeriesLimitReported says SeriesLimitEvent was raised for it. Guarded
	// by the host's mutex.
	isSeriesLimitReported bool
}

// New returns a host for the modules in registry, by the ID each is
// registered under, all disabled and run in process. It calls each one's
// Describe once, in parallel, and keeps the answer: a module whose answer
// fails sdk/schema.CheckDescription or names another ID isn't offered, and is
// failed for good. So New takes as long as the slowest Describe, at most
// six seconds.
//
// now is the agent's clock, which stamps events and paces their rate limit,
// and times restarts. The modules' calls and streams end with ctx, or with
// Close.
func New(ctx context.Context, registry map[string]sdk.Constructor, now func() time.Time, logger *slog.Logger) *Host {
	return NewWithPrograms(ctx, registry, Programs{}, now, logger)
}

// NewWithPrograms is New, with the modules of programs run out of process
// as well. Their Describe comes from a process started for it alone, which
// adds up to ten seconds of start to New; one whose process can't be
// started isn't offered either. An ID must not be in both registry and
// programs: that's a programming error, which panics.
func NewWithPrograms(
	ctx context.Context, registry map[string]sdk.Constructor, programs Programs, now func() time.Time, logger *slog.Logger,
) *Host {
	lifetime, endLifetime := context.WithCancel(ctx)
	moduleCount := len(registry) + len(programs.ByID)
	host := &Host{
		lifetime:         lifetime,
		endLifetime:      endLifetime,
		now:              now,
		logger:           logger,
		modules:          make(map[string]*module, moduleCount),
		order:            make([]string, 0, moduleCount),
		events:           make(chan Event, eventQueueSize),
		applySlot:        make(chan struct{}, 1),
		waitingApplies:   map[uint64]struct{}{},
		socketFolder:     programs.SocketFolder,
		startRestartWait: time.NewTimer,
	}
	for id, constructor := range registry {
		host.register(&module{id: id, constructor: constructor})
	}
	for id, program := range programs.ByID {
		if _, isRegistered := host.modules[id]; isRegistered {
			panic(fmt.Sprintf("the module %q is registered both in process and out of process", id))
		}
		// The host's own copy, which the caller can't change.
		program.Arguments = slices.Clone(program.Arguments)
		host.register(&module{id: id, program: &program})
	}
	slices.Sort(host.order)
	var describing sync.WaitGroup
	for _, module := range host.modules {
		describing.Go(func() { host.describe(module) })
	}
	describing.Wait()
	return host
}

// register adds a module, disabled, with its logs of repeated events.
func (host *Host) register(module *module) {
	module.state = StateDisabled
	module.processSlot = make(chan struct{}, 1)
	module.droppedEventLog = repeatedevent.Event{
		StartMessage:    "dropping a module's events: undeclared, too long, over its rate limit or past a full queue",
		ContinueMessage: "still dropping a module's events",
		EndMessage:      "no longer dropping a module's events",
	}
	module.rejectedOutputLog = repeatedevent.Event{
		StartMessage:    "refusing a module's output: over its size limit or not matching its schema",
		ContinueMessage: "still refusing a module's output",
		EndMessage:      "no longer refusing a module's output",
	}
	module.failedCollectionLog = repeatedevent.Event{
		StartMessage:    "a module's Collect failed or timed out",
		ContinueMessage: "a module's Collect still fails or times out",
		EndMessage:      "a module's Collect works again",
	}
	host.modules[module.id] = module
	host.order = append(host.order, module.id)
}

// describe calls a module's Describe on a fresh instance, out of process in
// a process started for it, and keeps the answer if it passes, or fails the
// module for good.
func (host *Host) describe(module *module) {
	// The instance to ask out of process; in process one is made in the
	// call, so a constructor that panics is contained too.
	var implementation sdk.Module
	if module.program != nil {
		process, startFailure := host.startProcess(host.lifetime, module)
		if startFailure != "" {
			// Without the mutex: nothing else reads the module before New
			// returns.
			module.state = StateFailed
			module.reason = startFailure
			return
		}
		defer process.Kill()
		implementation = process
	}
	description, ended, moduleError := callModule(host.lifetime, host.logger, module.id, "Describe", describeTimeout,
		func(callContext context.Context) (sdk.Description, error) {
			if implementation == nil {
				return module.constructor().Describe(callContext)
			}
			return implementation.Describe(callContext)
		})
	failure := ended.failure()
	switch {
	case failure != "":
	case ended != callReturned || moduleError != nil:
		host.logger.Error("a module's Describe failed or timed out: it isn't offered", "module", module.id)
		failure = ReasonDescribeInvalid
	default:
		_, checkError := schema.CheckDescription(description)
		switch {
		case checkError != nil:
			// The module's own declaration, not its config: its author needs
			// the reason.
			host.logger.Error("a module's Describe answer is invalid: it isn't offered", "module", module.id, "reason", loggedText(checkError))
		case description.ID != module.id:
			host.logger.Error("a module's Describe answer names another ID: it isn't offered",
				"module", module.id, "describedID", description.ID)
		default:
			module.description = description
			module.isOffered = true
			return
		}
		failure = ReasonDescribeInvalid
	}
	// Without the mutex: nothing else reads the module before New returns.
	module.state = StateFailed
	module.reason = failure
}

// Descriptions returns the Describe answers of the offered modules, by ID,
// as kept from New. They're the host's: don't change them.
func (host *Host) Descriptions() []sdk.Description {
	descriptions := make([]sdk.Description, 0, len(host.order))
	for _, id := range host.order {
		if module := host.modules[id]; module.isOffered {
			descriptions = append(descriptions, module.description)
		}
	}
	return descriptions
}

// States returns every registered module's status, by ID.
func (host *Host) States() []Status {
	host.mutex.Lock()
	defer host.mutex.Unlock()
	statuses := make([]Status, 0, len(host.order))
	for _, id := range host.order {
		statuses = append(statuses, host.modules[id].statusLocked())
	}
	return statuses
}

// Events returns the accepted events, from every module, in the order they
// were accepted. Read it continuously: once eventQueueSize events wait, new
// ones are dropped and counted.
func (host *Host) Events() <-chan Event {
	return host.events
}

// Close ends the host's lifetime, which cancels every call in progress,
// stops every event stream and every wait for a restart, and kills every
// module process; it waits for each stream to end, or to be abandoned a
// second after it was stopped, and for each process to have exited. Calls in
// progress are cancelled, not waited for. No Apply may be running or start
// after it.
func (host *Host) Close() {
	host.endLifetime()
	host.mutex.Lock()
	stops := make([]context.CancelFunc, 0, len(host.order))
	for _, id := range host.order {
		stops = append(stops, host.stopLocked(host.modules[id]))
	}
	host.mutex.Unlock()
	for _, stop := range stops {
		stop()
	}
	host.streams.Wait()
	host.background.Wait()
}

// statusLocked returns the module's status. The host's mutex must be held.
func (module *module) statusLocked() Status {
	return Status{
		ID: module.id, State: module.state, Reason: module.reason, Revision: module.revision,
		Availability: module.availability, DroppedEvents: module.droppedEvents,
	}
}

// stopLocked drops the module's running instance, cancels a wait for its
// restart, and returns the function that stops its event stream, to call
// once the mutex is released. An instance's process is killed in the
// background, after its stream is stopped. The host's mutex must be held.
func (host *Host) stopLocked(module *module) context.CancelFunc {
	if module.stopRestart != nil {
		close(module.stopRestart)
		module.stopRestart = nil
	}
	running := module.running
	module.running = nil
	if running == nil {
		return func() {}
	}
	if running.process != nil {
		// The stream first, so its end doesn't read as the module's failure.
		host.background.Go(func() {
			running.stopEvents()
			running.process.Kill()
			<-module.processSlot
		})
	}
	return running.stopEvents
}

// fail marks the module failed for reason, if its generation is still
// generation: a call that outlived a reconfigure doesn't fail the new
// instance. Out of process, the module is then restarted after a wait,
// unless reason is a version mismatch.
func (host *Host) fail(module *module, generation uint64, reason Reason) {
	host.failIfCurrent(module, generation, reason, true)
}

// failForGood is fail without a restart, for what starting the module again
// can't change: an invalid Describe answer, or a config its schema refuses.
func (host *Host) failForGood(module *module, generation uint64, reason Reason) {
	host.failIfCurrent(module, generation, reason, false)
}

// failIfCurrent marks the module failed for reason, if its generation is
// still generation, and restarts it only if canRestart.
func (host *Host) failIfCurrent(module *module, generation uint64, reason Reason, canRestart bool) {
	host.mutex.Lock()
	if module.generation != generation {
		host.mutex.Unlock()
		return
	}
	afterUnlock := host.failLocked(module, reason, canRestart)
	host.mutex.Unlock()
	afterUnlock()
}

// failLocked marks the module failed for reason and, if canRestart, starts
// the wait for its restart (scheduleRestartLocked). It returns what to do
// once the mutex is released: stop its event stream, as stopLocked says, and
// log the restart. The host's mutex must be held.
func (host *Host) failLocked(module *module, reason Reason, canRestart bool) func() {
	module.state = StateFailed
	module.reason = reason
	module.generation++
	stop := host.stopLocked(module)
	if !canRestart {
		return stop
	}
	delay, isRestarting := host.scheduleRestartLocked(module)
	return func() {
		stop()
		if isRestarting {
			host.logger.Warn("starting a failed module's process again after a wait",
				"module", module.id, "reason", string(reason), "wait", delay.String())
		}
	}
}

// writeLines logs what a repeatedevent.Event decided, naming the module.
func (host *Host) writeLines(moduleID string, lines []repeatedevent.Line) {
	for _, line := range lines {
		if line.IsWarning {
			host.logger.Warn(line.Message, "module", moduleID, "count", line.BatchCount)
		} else {
			host.logger.Info(line.Message, "module", moduleID, "count", line.BatchCount)
		}
	}
}

// loggedText returns value as text of at most maximumLoggedTextBytes, cut on
// a character boundary.
func loggedText(value any) string {
	text := fmt.Sprintf("%v", value)
	if len(text) <= maximumLoggedTextBytes {
		return text
	}
	cut := maximumLoggedTextBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return fmt.Sprintf("%s...", text[:cut])
}
