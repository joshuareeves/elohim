package modules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"elohim/sdk"
)

// The errors Execute returns, besides sdk.ErrUnknownCapability for a
// capability the module doesn't declare. None holds a module's own text, so
// each can reach the hub; only ErrInputInvalid wraps the schema check's
// reason, which may quote the caller's input and so goes back to the caller
// only. A payload over its size limit also matches sdk.ErrTooLarge, as out
// of process.
var (
	// ErrUnknownModule is a module ID that isn't registered.
	ErrUnknownModule = errors.New("no module has this ID")
	// ErrModuleDisabled is a module the hub hasn't enabled: its commands
	// are refused before their input is read.
	ErrModuleDisabled = errors.New("the module is disabled")
	// ErrModuleNotRunning is a module still being configured.
	ErrModuleNotRunning = errors.New("the module is being configured")
	// ErrModuleFailed is a failed module, or one that failed during the
	// call.
	ErrModuleFailed = errors.New("the module has failed")
	// ErrInputInvalid is input that doesn't match the capability's schema.
	ErrInputInvalid = errors.New("the input doesn't match the capability's schema")
	// ErrTimedOut is a call that passed its deadline. If it didn't return
	// within a second after, the module was failed as well.
	ErrTimedOut = errors.New("the module's call timed out")
	// ErrModuleError is an error the module returned.
	ErrModuleError = errors.New("the module returned an error")
	// ErrOutputTooLarge is a result over sdk.MaximumOutputSize. It wraps
	// sdk.ErrTooLarge.
	ErrOutputTooLarge = fmt.Errorf("the module's result is over its size limit: %w", sdk.ErrTooLarge)
	// ErrOutputInvalid is a result that doesn't match the capability's
	// output schema.
	ErrOutputInvalid = errors.New("the module's result doesn't match its schema")
)

// Execute runs the capability of the module moduleID with input, within 30
// seconds or ctx's deadline, whichever comes first. Only a running module's
// commands are run, and only declared capabilities with input that matches
// their schema (at most sdk.MaximumInputSize bytes); the result is checked
// the same way, and is the module's: re-encode it before sending it on. The
// errors are those above; a module that panics or hangs is failed.
func (host *Host) Execute(ctx context.Context, moduleID, capabilityName string, input json.RawMessage) (json.RawMessage, error) {
	module, isRegistered := host.modules[moduleID]
	if !isRegistered {
		return nil, ErrUnknownModule
	}
	host.mutex.Lock()
	state, running := module.state, module.running
	host.mutex.Unlock()
	switch state {
	case StateDisabled:
		return nil, ErrModuleDisabled
	case StateConfiguring:
		return nil, ErrModuleNotRunning
	case StateFailed:
		return nil, ErrModuleFailed
	}
	if running == nil {
		// Running, but its instance is gone: the host is closed.
		return nil, ErrModuleNotRunning
	}
	capability, isDeclared := running.contract.Capabilities[capabilityName]
	if !isDeclared {
		return nil, sdk.ErrUnknownCapability
	}
	if len(input) > sdk.MaximumInputSize {
		return nil, fmt.Errorf("%w: it's %d bytes: %w", ErrInputInvalid, len(input), sdk.ErrTooLarge)
	}
	if inputError := capability.Input.Validate(input, sdk.MaximumInputSize); inputError != nil {
		return nil, fmt.Errorf("%w: %w", ErrInputInvalid, inputError)
	}
	// The caller's deadline, if sooner, but not its cancellation.
	timeout := executeTimeout
	if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
		timeout = min(timeout, time.Until(deadline))
	}
	//nolint:contextcheck // The call runs under the host's lifetime, not ctx, by design: only ctx's deadline counts (above).
	output, ended, moduleError := callModule(host.lifetime, host.logger, module.id, "Execute", timeout,
		func(callContext context.Context) (json.RawMessage, error) {
			return running.implementation.Execute(callContext, capabilityName, input)
		})
	if failure := ended.failure(); failure != "" {
		host.fail(module, running.generation, failure)
	}
	switch {
	case ended == callPanicked:
		return nil, ErrModuleFailed
	case ended == callLate || ended == callAbandoned:
		return nil, ErrTimedOut
	case moduleError != nil:
		return nil, ErrModuleError
	}
	var rejection error
	if len(output) > sdk.MaximumOutputSize {
		rejection = ErrOutputTooLarge
	} else if outputError := capability.Output.Validate(output, sdk.MaximumOutputSize); outputError != nil {
		// The reason quotes the module's output, so it goes nowhere.
		rejection = ErrOutputInvalid
	}
	host.recordOutput(module, rejection != nil)
	if rejection != nil {
		return nil, rejection
	}
	return output, nil
}

// recordOutput counts whether a module's output was refused, for the log.
func (host *Host) recordOutput(module *module, isRejected bool) {
	rejectedCount := 0
	if isRejected {
		rejectedCount = 1
	}
	host.mutex.Lock()
	lines := module.rejectedOutputLog.Record(rejectedCount, host.now())
	host.mutex.Unlock()
	host.writeLines(module.id, lines)
}

// Detection is one module's availability.
type Detection struct {
	ID           string
	Availability sdk.Availability
}

// The availability recorded when Detect doesn't answer. The host's own
// words, never the module's.
const (
	detectFailedReason   = "detection failed"
	detectTimedOutReason = "detection timed out"
	detectPanickedReason = "detection panicked"
	// detectReasonInvalid replaces a reason over sdk.MaximumReasonSize or
	// with characters that can't be shown.
	detectReasonInvalid = "the module's reason couldn't be shown"
)

// Detect asks every offered module whether it can run on this host, in
// parallel, within ten seconds each (eleven with the grace), and returns
// their answers by ID. A running module answers on its instance, any other
// on a fresh one that is never configured; a failed one isn't asked, and its
// last answer is returned. A module whose Detect fails is unavailable; one
// that panics or hangs is also failed, so one that hangs while disabled stays
// unavailable until the agent restarts. The caller's context reaches no
// module: Detect keeps its own deadline, and only the host's shutdown ends it
// sooner.
func (host *Host) Detect(_ context.Context) []Detection {
	type detectTarget struct {
		module *module
		// running is the instance to ask, or nil for a fresh one.
		running    *instance
		generation uint64
	}
	targets := make([]detectTarget, 0, len(host.order))
	host.mutex.Lock()
	for _, id := range host.order {
		module := host.modules[id]
		if !module.isOffered || module.state == StateFailed {
			continue
		}
		target := detectTarget{module: module, generation: module.generation}
		if module.state == StateRunning {
			target.running = module.running
		}
		targets = append(targets, target)
	}
	host.mutex.Unlock()

	var detecting sync.WaitGroup
	for _, target := range targets {
		detecting.Go(func() { host.detect(target.module, target.running, target.generation) })
	}
	detecting.Wait()

	detections := make([]Detection, 0, len(host.order))
	host.mutex.Lock()
	defer host.mutex.Unlock()
	for _, id := range host.order {
		if module := host.modules[id]; module.isOffered {
			detections = append(detections, Detection{ID: id, Availability: module.availability})
		}
	}
	return detections
}

// detect asks one module, on running or on a fresh instance when it's nil,
// and records its answer if its generation is still generation.
func (host *Host) detect(module *module, running *instance, generation uint64) {
	availability, ended, moduleError := callModule(host.lifetime, host.logger, module.id, "Detect", detectTimeout,
		func(callContext context.Context) (sdk.Availability, error) {
			if running != nil {
				return running.implementation.Detect(callContext)
			}
			return module.constructor().Detect(callContext)
		})
	failure := ended.failure()
	switch {
	case ended == callPanicked:
		availability = sdk.Availability{Reason: detectPanickedReason}
	case ended == callLate || ended == callAbandoned:
		availability = sdk.Availability{Reason: detectTimedOutReason}
	case moduleError != nil:
		host.logger.Warn("a module's Detect returned an error: it's reported unavailable", "module", module.id)
		availability = sdk.Availability{Reason: detectFailedReason}
	case !isShowableReason(availability.Reason):
		availability.Reason = detectReasonInvalid
	}
	host.mutex.Lock()
	if module.generation != generation {
		host.mutex.Unlock()
		return
	}
	module.availability = availability
	stop := func() {}
	if failure != "" {
		stop = module.failLocked(failure)
	}
	host.mutex.Unlock()
	stop()
}

// isShowableReason reports whether a module's reason may reach the hub as it
// is: at most sdk.MaximumReasonSize bytes, with no character
// sdk.IsForbiddenTextCharacter refuses (invalid UTF-8 among them).
func isShowableReason(reason string) bool {
	if len(reason) > sdk.MaximumReasonSize {
		return false
	}
	for _, character := range reason {
		if sdk.IsForbiddenTextCharacter(character) {
			return false
		}
	}
	return true
}
