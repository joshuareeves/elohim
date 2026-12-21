package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/shared/agentprotocol"
	"elohim/sdk"
	"elohim/sdk/schema"
)

const (
	// capabilityTimeout is the hub's deadline for a capability call, which
	// the agent gets with the call.
	capabilityTimeout = 30 * time.Second
	// maximumCapabilityCallsInFlight is how many capability calls may wait
	// for one machine's agent at a time.
	maximumCapabilityCallsInFlight = 4
)

// The errors RunCapability returns. None holds an agent's or a module's text,
// so each can be answered as it is; only ErrInputInvalid comes with the schema
// check's *schema.PayloadError, which may quote the caller's input and so goes
// back to the caller only.
var (
	// ErrMachineNotUp is a machine with no connection up to its agent.
	ErrMachineNotUp = errors.New("the machine isn't up")
	// ErrModuleNotReported is a module that isn't in the fresh report of
	// the machine's agent.
	ErrModuleNotReported = errors.New("the machine's agent doesn't report the module")
	// ErrUnknownCapability is a capability the module doesn't declare.
	ErrUnknownCapability = errors.New("the module has no such capability")
	// ErrInputInvalid is input over sdk.MaximumInputSize or not matching the
	// capability's input schema.
	ErrInputInvalid = errors.New("the input doesn't match the capability's schema")
	// ErrTooManyCapabilityCalls is a call while
	// maximumCapabilityCallsInFlight others wait for the same machine.
	ErrTooManyCapabilityCalls = errors.New("too many capability calls wait for the machine")
	// ErrCapabilityTimedOut is a call that passed its deadline, the hub's or
	// the module's.
	ErrCapabilityTimedOut = errors.New("the capability call timed out")
	// ErrModuleFailed is a module that has failed, failed during the call, or
	// returned an error.
	ErrModuleFailed = errors.New("the module failed")
	// ErrResultInvalid is a result that doesn't match the capability's
	// output schema, by the hub's check or the agent's, or that has a string
	// holding a character that can't be shown (isShowableResult).
	ErrResultInvalid = errors.New("the module's result doesn't match its schema or can't be shown")
	// ErrResultTooLarge is a result over sdk.MaximumOutputSize.
	ErrResultTooLarge = errors.New("the module's result is over its size limit")
	// ErrAgentRefused is a call the agent refused: it doesn't have the
	// module or its capability, the module isn't running there, it took the
	// input for invalid, or it answered with a code the hub doesn't know.
	ErrAgentRefused = errors.New("the agent refused the capability call")
	// ErrConnectionLost is a call whose connection failed before the agent
	// answered.
	ErrConnectionLost = errors.New("the connection to the agent was lost")
)

// CapabilityResult is a capability call's answer.
type CapabilityResult struct {
	// Result is the module's result, checked against the capability's output
	// schema and re-encoded from one parse. It's the module's text: never log
	// or audit it.
	Result json.RawMessage
	// Duration is how long the call took, from sending it to the agent to
	// its answer, by the hub's clock.
	Duration time.Duration
}

// RunCapability runs a capability of a module on the machine's agent, with
// input, and returns its result: the input is checked against the
// capability's schema first, and the result after, both from the fresh
// report of the agent (ModuleReport). The call has the hub's deadline of 30
// seconds, or ctx's if sooner, which the agent gets too, and is never sent
// twice. Results are checked one at a time, over all machines: the wait for that
// has no deadline but ctx's, and isn't in the result's Duration. At most
// maximumCapabilityCallsInFlight calls wait for one machine, for either.
// The errors are those above, besides ctx's own when it ends first. Whether
// the module is enabled is the caller's to check; the agent refuses a call
// to one it doesn't run. The input may hold what the user typed: it's never
// logged. Safe to call from any goroutine.
func (dialer *Dialer) RunCapability(
	ctx context.Context, machineID, moduleID, capabilityName string, input json.RawMessage,
) (CapabilityResult, error) {
	known := dialer.findMachineModules(machineID)
	if known == nil {
		return CapabilityResult{}, ErrMachineNotUp
	}
	client, capability, reserveError := known.reserveCall(moduleID, capabilityName)
	if reserveError != nil {
		return CapabilityResult{}, reserveError
	}
	defer known.endCall()
	if inputError := capability.Input.Validate(input, sdk.MaximumInputSize); inputError != nil {
		return CapabilityResult{}, fmt.Errorf("%w: %w", ErrInputInvalid, inputError)
	}

	callContext, cancelCall := context.WithTimeout(ctx, capabilityTimeout)
	defer cancelCall()
	sentAt := dialer.now()
	response, callError := client.ExecuteCapability(callContext, &agentprotocol.ExecuteCapabilityRequest{
		Module: moduleID, Capability: capabilityName, Input: input,
	})
	duration := dialer.now().Sub(sentAt)
	if callError != nil {
		return CapabilityResult{}, callFailure(ctx, callError)
	}
	if failureError := capabilityFailureError(response.GetFailure()); failureError != nil {
		return CapabilityResult{}, failureError
	}
	var result json.RawMessage
	var checkError error
	// By ctx, not callContext: the agent answered in time, and mustn't look late
	// because of the results of others.
	waitError := runInTurn(ctx, dialer.resultCheckTurn, func() {
		result, checkError = dialer.checkResult(response.GetOutput(), capability)
	})
	if waitError != nil {
		return CapabilityResult{}, waitError
	}
	if checkError != nil {
		return CapabilityResult{}, checkError
	}
	return CapabilityResult{Result: result, Duration: duration}, nil
}

// checkCapabilityResult checks what the capability's module returned, and
// returns it re-encoded, or ErrResultTooLarge or ErrResultInvalid.
func checkCapabilityResult(output []byte, capability schema.Capability) (json.RawMessage, error) {
	if len(output) > sdk.MaximumOutputSize {
		return nil, ErrResultTooLarge
	}
	// The reason quotes the result, which is the module's: it goes nowhere.
	if capability.Output.Validate(output, sdk.MaximumOutputSize) != nil {
		return nil, ErrResultInvalid
	}
	result, encodeError := reencode(output, func(document []byte) (any, error) {
		parsed, parseError := parseNested(document)
		if parseError == nil && !isShowableResult(parsed) {
			return nil, ErrResultInvalid
		}
		return parsed, parseError
	})
	if encodeError != nil {
		return nil, ErrResultInvalid
	}
	return result, nil
}

// isShowableResult reports whether every string in a parsed result, the names
// of its objects too, is free of the characters sdk.IsForbiddenTextCharacter
// refuses, but for newlines and tabs: the UI shows them as the module's text, as
// it does declarations and event summaries.
func isShowableResult(value any) bool {
	switch value := value.(type) {
	case string:
		for _, character := range value {
			if character != '\n' && character != '\t' && sdk.IsForbiddenTextCharacter(character) {
				return false
			}
		}
	case []any:
		for _, item := range value {
			if !isShowableResult(item) {
				return false
			}
		}
	case map[string]any:
		for name, item := range value {
			if !isShowableResult(name) || !isShowableResult(item) {
				return false
			}
		}
	}
	return true
}

// reserveCall counts a capability call as waiting for the machine's agent,
// and returns the connection's client and the capability's checked schemas;
// call endCall when it no longer waits. It counts nothing when it returns an
// error: ErrMachineNotUp, ErrModuleNotReported, ErrUnknownCapability or
// ErrTooManyCapabilityCalls.
func (modules *machineModules) reserveCall(
	moduleID, capabilityName string,
) (client agentprotocol.AgentClient, capability schema.Capability, reserveError error) {
	modules.mutex.Lock()
	defer modules.mutex.Unlock()
	if modules.client == nil {
		return nil, schema.Capability{}, ErrMachineNotUp
	}
	module, isReported := modules.reported[moduleID]
	if !modules.isDescribed || modules.isStale || !isReported {
		return nil, schema.Capability{}, ErrModuleNotReported
	}
	checked, isDeclared := module.Contract.Capabilities[capabilityName]
	if !isDeclared {
		return nil, schema.Capability{}, ErrUnknownCapability
	}
	if modules.callsInFlight >= maximumCapabilityCallsInFlight {
		return nil, schema.Capability{}, ErrTooManyCapabilityCalls
	}
	modules.callsInFlight++
	return modules.client, checked, nil
}

// endCall counts a call reserved with reserveCall as no longer waiting.
func (modules *machineModules) endCall() {
	modules.mutex.Lock()
	defer modules.mutex.Unlock()
	modules.callsInFlight--
}

// callFailure returns the error of a capability call that failed with
// callError, a gRPC status: ctx's own error when ctx ended, and otherwise one
// of RunCapability's errors by the status code alone, whose text is the
// agent's.
func callFailure(ctx context.Context, callError error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("running a capability: %w", ctx.Err())
	}
	switch status.Code(callError) {
	case codes.DeadlineExceeded:
		return ErrCapabilityTimedOut
	case codes.ResourceExhausted:
		return ErrResultTooLarge
	case codes.Unimplemented, codes.PermissionDenied, codes.InvalidArgument, codes.Internal:
		return ErrAgentRefused
	default:
		return ErrConnectionLost
	}
}

// capabilityFailureError returns the error of a call the agent answered with
// failure, or nil for none.
func capabilityFailureError(failure agentprotocol.CapabilityFailure) error {
	switch failure {
	case agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_UNSPECIFIED:
		return nil
	case agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_TIMED_OUT:
		return ErrCapabilityTimedOut
	case agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_MODULE_FAILED, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_MODULE_ERROR:
		return ErrModuleFailed
	case agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_OUTPUT_TOO_LARGE:
		return ErrResultTooLarge
	case agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_OUTPUT_INVALID:
		return ErrResultInvalid
	default:
		return ErrAgentRefused
	}
}
