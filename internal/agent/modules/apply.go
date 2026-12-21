package modules

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"

	"elohim/sdk"
	"elohim/sdk/schema"
)

// ErrSuperseded is an Apply that a newer one replaced before it started.
var ErrSuperseded = errors.New("a newer set of modules arrived before this one was applied")

// configuration is one module that an Apply configures.
type configuration struct {
	module     *module
	generation uint64
	config     []byte
}

// Apply makes settings the enabled set, replacing the last one, and returns
// the status of each module in it, in its order. A registered module that
// isn't in settings is disabled. A module is configured again, on a fresh
// instance, only if it wasn't enabled or its revision changed, so the same
// set sent again changes nothing, and a failed module is retried only by a
// new revision. An ID that isn't registered (core among them), or that comes
// twice, is logged and skipped without holding up the rest.
//
// A config that doesn't match the module's schema fails the module
// (ReasonConfigRefused) without it being called. The modules are configured
// in parallel, and Apply returns within the Configure deadline and its
// grace. Applies run one at a time; one that arrives while another waits
// replaces it, unless its caller gives up waiting, and the replaced one
// returns ErrSuperseded. A waiter that gives up in the moment it's replacing
// an older one may still supersede it; that's accepted, since the hub sends
// its set again at the next heartbeat. ctx ends only the
// wait: a set that has started being applied is applied whole, so the agent's
// modules always match the revisions it reports.
func (host *Host) Apply(ctx context.Context, settings []Setting) ([]Status, error) {
	arrival := host.arrive()
	select {
	case host.applySlot <- struct{}{}:
	case <-ctx.Done():
		host.giveUp(arrival)
		return nil, fmt.Errorf("waiting to apply the set of modules: %w", ctx.Err())
	}
	defer func() { <-host.applySlot }()
	if host.isSuperseded(arrival) {
		return nil, ErrSuperseded
	}

	pushed := make(map[string]Setting, len(settings))
	pushedOrder := make([]string, 0, len(settings))
	for _, setting := range settings {
		if _, isRegistered := host.modules[setting.ID]; !isRegistered {
			host.logger.Warn("ignoring a module the agent doesn't have in the set from the hub", "module", loggedText(setting.ID))
			continue
		}
		if _, isRepeated := pushed[setting.ID]; isRepeated {
			host.logger.Warn("ignoring a module that comes twice in the set from the hub", "module", setting.ID)
			continue
		}
		pushed[setting.ID] = setting
		pushedOrder = append(pushedOrder, setting.ID)
	}

	stops := make([]context.CancelFunc, 0, len(host.order))
	configurations := make([]configuration, 0, len(pushedOrder))
	host.mutex.Lock()
	for _, id := range host.order {
		module := host.modules[id]
		setting, isPushed := pushed[id]
		switch {
		case !isPushed:
			if module.isEnabled {
				module.isEnabled = false
				module.config = nil
				module.state = StateDisabled
				module.reason = ""
				module.generation++
				stops = append(stops, module.stopLocked())
			}
		case !module.isOffered:
			// Failed for good: it can't be configured.
		case module.isEnabled && module.revision == setting.Revision:
		default:
			stops = append(stops, module.stopLocked())
			module.isEnabled = true
			module.revision = setting.Revision
			// The host's own copy, which the caller can't change.
			module.config = bytes.Clone(setting.Config)
			module.state = StateConfiguring
			module.reason = ""
			module.generation++
			configurations = append(configurations, configuration{module: module, generation: module.generation, config: module.config})
		}
	}
	host.mutex.Unlock()
	for _, stop := range stops {
		stop()
	}

	// Not under ctx, which only bounds the wait above: each Configure has
	// its own deadline.
	var configuring sync.WaitGroup
	for _, pending := range configurations {
		//nolint:contextcheck // configure runs under the host's lifetime, not ctx, by design (comment above).
		configuring.Go(func() { host.configure(pending) })
	}
	configuring.Wait()

	statuses := make([]Status, 0, len(pushedOrder))
	host.mutex.Lock()
	defer host.mutex.Unlock()
	for _, id := range pushedOrder {
		statuses = append(statuses, host.modules[id].statusLocked())
	}
	return statuses, nil
}

// arrive numbers an Apply as it arrives and counts it as waiting.
func (host *Host) arrive() uint64 {
	host.applyQueueMutex.Lock()
	defer host.applyQueueMutex.Unlock()
	host.applyArrivals++
	host.waitingApplies[host.applyArrivals] = struct{}{}
	return host.applyArrivals
}

// giveUp forgets a waiting Apply whose caller gave up, so it supersedes
// none that arrived before it.
func (host *Host) giveUp(arrival uint64) {
	host.applyQueueMutex.Lock()
	defer host.applyQueueMutex.Unlock()
	delete(host.waitingApplies, arrival)
}

// isSuperseded reports whether an Apply that holds the slot was replaced: a
// newer one has been applied, or waits and hasn't given up. If not, it
// becomes the newest applied.
func (host *Host) isSuperseded(arrival uint64) bool {
	host.applyQueueMutex.Lock()
	defer host.applyQueueMutex.Unlock()
	delete(host.waitingApplies, arrival)
	if host.lastApplied > arrival {
		return true
	}
	for waiting := range host.waitingApplies {
		if waiting > arrival {
			return true
		}
	}
	host.lastApplied = arrival
	return false
}

// configure checks a module's config against its schema, configures a fresh
// instance with it and starts its event stream, or fails the module. No
// caller's context bounds it: Configure has its own deadline, and the
// stream lasts until the module is stopped or the host's lifetime ends.
func (host *Host) configure(pending configuration) {
	module := pending.module
	// Compiled again here, not kept from New: a disabled module holds no
	// compiled schemas. It passed in New, and the check is deterministic.
	contract, checkError := schema.CheckDescription(module.description)
	if checkError != nil {
		host.fail(module, pending.generation, ReasonDescribeInvalid)
		return
	}
	// The reason may quote the config, so neither goes in the log.
	if configError := contract.Config.Validate(pending.config, sdk.MaximumConfigSize); configError != nil {
		host.logger.Warn("a module's config doesn't match its schema: the module failed", "module", module.id)
		host.fail(module, pending.generation, ReasonConfigRefused)
		return
	}
	// Made inside the call, so a constructor that panics is contained too.
	// Read only once the call has returned in time, which orders the write
	// before the read.
	var implementation sdk.Module
	_, ended, moduleError := callModule(host.lifetime, host.logger, module.id, "Configure", configureTimeout,
		func(callContext context.Context) (struct{}, error) {
			implementation = module.constructor()
			return struct{}{}, implementation.Configure(callContext, bytes.Clone(pending.config))
		})
	switch {
	case ended.failure() != "":
		host.fail(module, pending.generation, ended.failure())
		return
	case ended == callLate:
		// Not configured, so it can't run, though it did return.
		host.logger.Warn("a module's Configure returned after its deadline: the module failed", "module", module.id)
		host.fail(module, pending.generation, ReasonTimedOut)
		return
	case moduleError != nil:
		// The module's error may quote its config.
		host.logger.Warn("a module refused its config: the module failed", "module", module.id)
		host.fail(module, pending.generation, ReasonConfigRefused)
		return
	}

	// The stream outlasts the Apply that starts it: it ends when the module
	// is stopped or the host's lifetime does (spec m1/module-sdk, "the
	// agent's shutdown reaches module calls"), never with a caller's ctx.
	streamContext, stopEvents := context.WithCancel(host.lifetime)
	running := &instance{implementation: implementation, contract: contract, generation: pending.generation, stopEvents: stopEvents}
	host.mutex.Lock()
	if module.generation != pending.generation {
		host.mutex.Unlock()
		stopEvents()
		return
	}
	module.running = running
	module.state = StateRunning
	host.mutex.Unlock()
	host.streams.Add(1)
	go func() {
		defer host.streams.Done()
		defer stopEvents()
		host.runEvents(streamContext, module, running)
	}()
}

// runEvents runs a module's event stream until ctx is cancelled, and a
// second more for the stream to end. A stream that ends before, or panics,
// fails the module.
func (host *Host) runEvents(ctx context.Context, module *module, running *instance) {
	emit := func(event sdk.Event) { host.emit(module, running, event) }
	ended, isLate, isAbandoned := awaitCall(ctx, startCall(ctx, func(streamContext context.Context) (struct{}, error) {
		return struct{}{}, running.implementation.Events(streamContext, emit)
	}))
	switch {
	case isAbandoned:
		host.logger.Error("a module's event stream didn't end within a second of being stopped: abandoned", "module", module.id)
	case ended.hasPanicked:
		logPanic(host.logger, module.id, "Events", ended.panicText)
		host.fail(module, running.generation, ReasonPanicked)
	case !isLate && ctx.Err() == nil:
		host.logger.Error("a module's event stream ended before it was stopped: the module failed", "module", module.id)
		host.fail(module, running.generation, ReasonCrashed)
	}
}
