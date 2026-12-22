package modules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"elohim/internal/hub/agents"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/machines"
)

// CallFailure is the fixed code of why a capability call that was sent to the
// agent failed. All but CallTimedOut and CallAborted are values of the API's
// CapabilityProblemCode.
type CallFailure string

// The failures.
const (
	CallTimedOut       CallFailure = "timedOut"
	CallModuleFailed   CallFailure = "moduleFailed"
	CallResultInvalid  CallFailure = "resultInvalid"
	CallResultTooLarge CallFailure = "resultTooLarge"
	CallAgentRefused   CallFailure = "agentRefused"
	CallConnectionLost CallFailure = "connectionLost"
	// CallAborted is a call whose caller stopped waiting. It's in the audit
	// log only: nobody is there to be told.
	CallAborted CallFailure = "aborted"
)

// ErrNotReadOnly is returned by RunCapability for a capability that isn't
// read-only and a caller who may run only those.
var ErrNotReadOnly = errors.New("the caller may run only capabilities that are read-only")

// CallFailedError is returned by RunCapability for a call that was sent to the
// agent and failed. The module may have done some or all of it.
type CallFailedError struct {
	Failure CallFailure
}

func (failedError *CallFailedError) Error() string {
	return fmt.Sprintf("the capability call failed: %s", failedError.Failure)
}

// unsentError returns the error for a call that the dialer refused with
// callError before it sent anything, or nil for one that it sent.
func unsentError(callError error) error {
	switch {
	case errors.Is(callError, agents.ErrInputInvalid), errors.Is(callError, agents.ErrTooManyCapabilityCalls):
		return callError
	case errors.Is(callError, agents.ErrMachineNotUp):
		return &RefusedError{Refusal: RefusalMachineNotUp}
	case errors.Is(callError, agents.ErrModuleNotReported):
		return &RefusedError{Refusal: RefusalNotReported}
	case errors.Is(callError, agents.ErrUnknownCapability):
		return &RefusedError{Refusal: RefusalUnknownCapability}
	}
	return nil
}

// failureOf returns why a call that the dialer sent failed with callError.
// What isn't one of the dialer's errors is the caller's context's.
func failureOf(callError error) CallFailure {
	switch {
	case errors.Is(callError, agents.ErrCapabilityTimedOut):
		return CallTimedOut
	case errors.Is(callError, agents.ErrModuleFailed):
		return CallModuleFailed
	case errors.Is(callError, agents.ErrResultInvalid):
		return CallResultInvalid
	case errors.Is(callError, agents.ErrResultTooLarge):
		return CallResultTooLarge
	case errors.Is(callError, agents.ErrAgentRefused):
		return CallAgentRefused
	case errors.Is(callError, agents.ErrConnectionLost):
		return CallConnectionLost
	}
	return CallAborted
}

// RunCapability runs a capability of a module on the machine with input, and
// returns its result, which is the module's: never log it. The module must be
// enabled and its agent have applied its latest settings. A call of a capability
// that isn't read-only is audited once it ends, with its outcome but not its
// input or result; one refused before it's sent isn't. caller is whose request it
// is, for the audit entry.
//
// Without mayOperate, which says that the caller may work with machines, only a
// capability that the module declares as read-only runs. For any other, one that
// it doesn't declare included, it returns ErrNotReadOnly, before it looks at
// anything else. The word is the agent's: a hostile one can mislabel only what
// runs on its own machine.
//
// It returns an error wrapping machines.ErrNotFound if no machine has this ID, a
// *RefusedError for a call that isn't possible now, agents.ErrInputInvalid and
// agents.ErrTooManyCapabilityCalls as agents.Dialer.RunCapability does, a
// *CallFailedError for a call that failed, and ctx's error if it ended first.
// Any other error means that the call may have run and couldn't be audited.
func (registry *Registry) RunCapability(
	ctx context.Context, machineID, moduleID, capabilityName string, input json.RawMessage, caller audit.Caller, mayOperate bool,
) (agents.CapabilityResult, error) {
	index := registry.indexedReport(machineID)
	isReadOnly := index.isReadOnly(moduleID, capabilityName)
	if !isReadOnly && !mayOperate {
		return agents.CapabilityResult{}, ErrNotReadOnly
	}
	// The entry comes only after the call.
	if callerError := caller.Check(); callerError != nil {
		return agents.CapabilityResult{}, fmt.Errorf("running a capability: %w", callerError)
	}
	facts, machineError := readMachine(ctx, registry.mainDatabase, machineID)
	if machineError != nil {
		return agents.CapabilityResult{}, fmt.Errorf("running a capability: %w", machineError)
	}
	storedModules, readError := readStoredModules(ctx, registry.mainDatabase, machineID, facts)
	if readError != nil {
		return agents.CapabilityResult{}, readError
	}
	isUp := registry.dialer.Connections()[machineID].Status == machines.ConnectionUp
	if refusal := index.checkCall(moduleID, storedModules[moduleID], facts, isUp); refusal != "" {
		return agents.CapabilityResult{}, &RefusedError{Refusal: refusal}
	}

	result, callError := registry.dialer.RunCapability(ctx, machineID, moduleID, capabilityName, input)
	if refusedError := unsentError(callError); refusedError != nil {
		return agents.CapabilityResult{}, refusedError
	}
	// A capability that the module had not declared yet when the report was
	// read counts as one that isn't read-only.
	if !isReadOnly {
		entry := moduleEntry(actionCapabilityRun, machineID, facts.displayName, moduleID).By(caller)
		entry.Details["capability"] = capabilityName
		if callError != nil {
			entry.Result, entry.Details["failure"] = audit.ResultFailure, string(failureOf(callError))
		}
		// Also when the caller has gone: the call was made.
		if auditError := registry.auditLog.Append(context.WithoutCancel(ctx), entry); auditError != nil {
			if ctx.Err() != nil {
				// Returned, it would count as a request that was given up,
				// which isn't logged as an error.
				registry.logger.Error("a capability call wasn't audited", "machine", machineID, "module", moduleID, "error", auditError)
			}
			return agents.CapabilityResult{}, fmt.Errorf("auditing a capability call: %w", auditError)
		}
	}
	if callError == nil {
		return result, nil
	}
	if failure := failureOf(callError); failure != CallAborted {
		return agents.CapabilityResult{}, &CallFailedError{Failure: failure}
	}
	return agents.CapabilityResult{}, callError
}

// isReadOnly says whether the agent reports the module, and the module declares
// this capability as read-only.
func (index reportIndex) isReadOnly(moduleID, capabilityName string) bool {
	module, isReported := index.modules[moduleID]
	return isReported && module.Contract.Capabilities[capabilityName].ReadOnly
}

// checkCall returns why the capabilities of the module moduleID, with what is
// stored of it, can't be run now, or "".
func (index reportIndex) checkCall(moduleID string, stored storedModule, facts machineFacts, isUp bool) Refusal {
	_, isReported := index.modules[moduleID]
	switch {
	case !facts.offers(moduleID):
		return RefusalDeveloperModeOff
	case !stored.isEnabled:
		return RefusalDisabled
	case !isUp:
		return RefusalMachineNotUp
	case index.isStale || !isReported:
		return RefusalNotReported
	}
	// A failed module is asked too: the agent then answers for it.
	if state, reason := index.stateOf(stored); state == StatePending || reason == StateReasonConfigInvalid {
		return RefusalNotApplied
	}
	return ""
}
