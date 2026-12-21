// Package modules is the agent's module host (spec m1/module-sdk): it runs
// the modules built into the agent in process, the set the hub enables with
// their config, and contains what a module does wrong. Every call has a
// deadline; a module that panics, hangs or whose event stream breaks is
// failed and called for nothing more until the hub sends a new revision of
// its settings; output over its limits or not matching its schema is
// refused; events are rate-limited per module. A disabled module runs
// nothing of its own: only Describe, once as the host starts, and Detect,
// when asked, are called on it.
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
	maximumSamplesPerCollect = 2000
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
	// hub sends a new revision of its settings or the agent restarts.
	StateFailed State = "failed"
)

// Reason is the fixed code of why a module failed.
type Reason string

// The reasons.
const (
	// ReasonPanicked is a panic in a call or in the event stream.
	ReasonPanicked Reason = "panicked"
	// ReasonTimedOut is a call that didn't return within a second of its
	// deadline, or a Configure that returned after it.
	ReasonTimedOut Reason = "timedOut"
	// ReasonCrashed is an event stream that ended before it was stopped.
	ReasonCrashed Reason = "crashed"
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

	// mutex guards the fields each module's comment says it guards, and
	// those of its instance.
	mutex sync.Mutex
}

// module is one registered module.
type module struct {
	id          string
	constructor sdk.Constructor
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
	// isSeriesLimitReported says SeriesLimitEvent was raised for it. Guarded
	// by the host's mutex.
	isSeriesLimitReported bool
}

// New returns a host for the modules in registry, by the ID each is
// registered under, all disabled. It calls each one's Describe once, in
// parallel, and keeps the answer: a module whose answer fails
// sdk/schema.CheckDescription or names another ID isn't offered, and is
// failed for good. So New takes as long as the slowest Describe, at most
// six seconds.
//
// now is the agent's clock, which stamps events and paces their rate limit.
// The modules' calls and streams end with ctx, or with Close.
func New(ctx context.Context, registry map[string]sdk.Constructor, now func() time.Time, logger *slog.Logger) *Host {
	lifetime, endLifetime := context.WithCancel(ctx)
	host := &Host{
		lifetime:       lifetime,
		endLifetime:    endLifetime,
		now:            now,
		logger:         logger,
		modules:        make(map[string]*module, len(registry)),
		order:          make([]string, 0, len(registry)),
		events:         make(chan Event, eventQueueSize),
		applySlot:      make(chan struct{}, 1),
		waitingApplies: map[uint64]struct{}{},
	}
	for id, constructor := range registry {
		host.modules[id] = &module{
			id: id, constructor: constructor, state: StateDisabled,
			droppedEventLog: repeatedevent.Event{
				StartMessage:    "dropping a module's events: undeclared, too long, over its rate limit or past a full queue",
				ContinueMessage: "still dropping a module's events",
				EndMessage:      "no longer dropping a module's events",
			},
			rejectedOutputLog: repeatedevent.Event{
				StartMessage:    "refusing a module's output: over its size limit or not matching its schema",
				ContinueMessage: "still refusing a module's output",
				EndMessage:      "no longer refusing a module's output",
			},
			failedCollectionLog: repeatedevent.Event{
				StartMessage:    "a module's Collect failed or timed out",
				ContinueMessage: "a module's Collect still fails or times out",
				EndMessage:      "a module's Collect works again",
			},
		}
		host.order = append(host.order, id)
	}
	slices.Sort(host.order)
	var describing sync.WaitGroup
	for _, module := range host.modules {
		describing.Go(func() { host.describe(module) })
	}
	describing.Wait()
	return host
}

// describe calls a module's Describe on a fresh instance and keeps the
// answer if it passes, or fails the module for good.
func (host *Host) describe(module *module) {
	description, ended, moduleError := callModule(host.lifetime, host.logger, module.id, "Describe", describeTimeout,
		func(callContext context.Context) (sdk.Description, error) {
			return module.constructor().Describe(callContext)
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

// Close ends the host's lifetime, which cancels every call in progress and
// stops every event stream, and waits for each stream to end, or to be
// abandoned a second after it was stopped. Calls in progress are cancelled,
// not waited for. No Apply may be running or start after it.
func (host *Host) Close() {
	host.endLifetime()
	host.mutex.Lock()
	stops := make([]context.CancelFunc, 0, len(host.order))
	for _, id := range host.order {
		stops = append(stops, host.modules[id].stopLocked())
	}
	host.mutex.Unlock()
	for _, stop := range stops {
		stop()
	}
	host.streams.Wait()
}

// statusLocked returns the module's status. The host's mutex must be held.
func (module *module) statusLocked() Status {
	return Status{
		ID: module.id, State: module.state, Reason: module.reason, Revision: module.revision,
		Availability: module.availability, DroppedEvents: module.droppedEvents,
	}
}

// stopLocked drops the module's running instance and returns the function
// that stops its event stream, to call once the mutex is released. The
// host's mutex must be held.
func (module *module) stopLocked() context.CancelFunc {
	running := module.running
	module.running = nil
	if running == nil {
		return func() {}
	}
	return running.stopEvents
}

// fail marks the module failed for reason, if its generation is still
// generation: a call that outlived a reconfigure doesn't fail the new
// instance.
func (host *Host) fail(module *module, generation uint64, reason Reason) {
	host.mutex.Lock()
	if module.generation != generation {
		host.mutex.Unlock()
		return
	}
	stop := module.failLocked(reason)
	host.mutex.Unlock()
	stop()
}

// failLocked marks the module failed for reason and returns the function
// that stops its event stream, as stopLocked does. The host's mutex must be
// held.
func (module *module) failLocked(reason Reason) context.CancelFunc {
	module.state = StateFailed
	module.reason = reason
	module.generation++
	return module.stopLocked()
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
