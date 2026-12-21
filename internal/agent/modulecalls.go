package agent

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/agent/modules"
	"elohim/internal/shared/agentprotocol"
	"elohim/sdk"
)

// The protocol's codes for the module host's states and reasons. A reason
// missing here reaches the hub as no failure code, which it shows as other.
var (
	moduleStateCodes = map[modules.State]agentprotocol.ModuleState{
		modules.StateDisabled:    agentprotocol.ModuleState_MODULE_STATE_DISABLED,
		modules.StateConfiguring: agentprotocol.ModuleState_MODULE_STATE_CONFIGURING,
		modules.StateRunning:     agentprotocol.ModuleState_MODULE_STATE_RUNNING,
		modules.StateFailed:      agentprotocol.ModuleState_MODULE_STATE_FAILED,
	}
	moduleFailureCodes = map[modules.Reason]agentprotocol.ModuleFailure{
		modules.ReasonPanicked:        agentprotocol.ModuleFailure_MODULE_FAILURE_PANICKED,
		modules.ReasonTimedOut:        agentprotocol.ModuleFailure_MODULE_FAILURE_TIMED_OUT,
		modules.ReasonCrashed:         agentprotocol.ModuleFailure_MODULE_FAILURE_CRASHED,
		modules.ReasonConfigRefused:   agentprotocol.ModuleFailure_MODULE_FAILURE_CONFIG_REFUSED,
		modules.ReasonDescribeInvalid: agentprotocol.ModuleFailure_MODULE_FAILURE_DESCRIBE_INVALID,
		modules.ReasonExited:          agentprotocol.ModuleFailure_MODULE_FAILURE_EXITED,
		modules.ReasonHandshakeFailed: agentprotocol.ModuleFailure_MODULE_FAILURE_HANDSHAKE_FAILED,
		modules.ReasonVersionMismatch: agentprotocol.ModuleFailure_MODULE_FAILURE_VERSION_MISMATCH,
	}
)

// capabilityFailures maps the module host's Execute errors to the
// protocol's codes. It's a slice, not a map, because Execute wraps them: each
// is matched with errors.Is, which a map can't look up. No error matches two,
// so their order doesn't matter.
var capabilityFailures = []struct {
	hostError error
	failure   agentprotocol.CapabilityFailure
}{
	{modules.ErrUnknownModule, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_UNKNOWN_MODULE},
	{modules.ErrModuleDisabled, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_MODULE_DISABLED},
	{modules.ErrModuleNotRunning, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_MODULE_NOT_RUNNING},
	{modules.ErrModuleFailed, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_MODULE_FAILED},
	{sdk.ErrUnknownCapability, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_UNKNOWN_CAPABILITY},
	{modules.ErrInputInvalid, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_INPUT_INVALID},
	{modules.ErrTimedOut, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_TIMED_OUT},
	{modules.ErrModuleError, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_MODULE_ERROR},
	{modules.ErrOutputTooLarge, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_OUTPUT_TOO_LARGE},
	{modules.ErrOutputInvalid, agentprotocol.CapabilityFailure_CAPABILITY_FAILURE_OUTPUT_INVALID},
}

// DescribeModules sends every offered module's Describe answer, as the host
// kept it from its start, and the availability a Detect run for this call
// found, one message per module. The first comes once the slowest Detect has
// answered, after at most 11 seconds.
func (server *Server) DescribeModules(
	_ *agentprotocol.DescribeModulesRequest, hub grpc.ServerStreamingServer[agentprotocol.ModuleDescription],
) error {
	detections := server.moduleHost.Detect(hub.Context())
	availabilities := make(map[string]sdk.Availability, len(detections))
	for _, detection := range detections {
		availabilities[detection.ID] = detection.Availability
	}
	for _, description := range server.moduleHost.Descriptions() {
		capabilities := make([]*agentprotocol.ModuleCapability, 0, len(description.Capabilities))
		for _, capability := range description.Capabilities {
			capabilities = append(capabilities, &agentprotocol.ModuleCapability{
				Name: capability.Name, InputSchema: capability.InputSchema, OutputSchema: capability.OutputSchema, ReadOnly: capability.ReadOnly,
			})
		}
		availability := availabilities[description.ID]
		sendError := hub.Send(&agentprotocol.ModuleDescription{
			Id: description.ID, Title: description.Title, Version: description.Version, ConfigSchema: description.ConfigSchema,
			Capabilities: capabilities, EventNames: description.Events, Panels: description.Panels,
			Available: availability.Available, AvailabilityReason: availability.Reason,
		})
		if sendError != nil {
			return fmt.Errorf("sending the description of module %s: %w", description.ID, sendError)
		}
	}
	return nil
}

// SetModules makes the hub's set the enabled one (modules.Host.Apply) and
// answers with each module's status. A set of more than
// agentprotocol.MaximumModulesPerSet modules is refused whole, before any of
// it is read. The request holds the modules' config, so nothing of it is
// logged here.
func (server *Server) SetModules(ctx context.Context, request *agentprotocol.SetModulesRequest) (*agentprotocol.SetModulesResponse, error) {
	if len(request.GetModules()) > agentprotocol.MaximumModulesPerSet {
		return nil, status.Errorf(codes.InvalidArgument, "a set holds at most %d modules", agentprotocol.MaximumModulesPerSet)
	}
	settings := make([]modules.Setting, 0, len(request.GetModules()))
	for _, setting := range request.GetModules() {
		settings = append(settings, modules.Setting{ID: setting.GetId(), Config: setting.GetConfig(), Revision: setting.GetRevision()})
	}
	statuses, applyError := server.moduleHost.Apply(ctx, settings)
	switch {
	case errors.Is(applyError, modules.ErrSuperseded):
		return nil, status.Error(codes.Aborted, "a newer set of modules arrived before this one was applied")
	case applyError != nil:
		// Only the wait for the slot fails otherwise, when ctx ends.
		return nil, status.FromContextError(applyError).Err()
	}
	return &agentprotocol.SetModulesResponse{Modules: moduleStatuses(statuses)}, nil
}

// ExecuteCapability runs a capability through the module host, which checks
// the input and the result, and answers with the result or the code of why
// there is none. The input may quote what the user typed, so nothing of it
// is logged here.
func (server *Server) ExecuteCapability(
	ctx context.Context, request *agentprotocol.ExecuteCapabilityRequest,
) (*agentprotocol.ExecuteCapabilityResponse, error) {
	output, executeError := server.moduleHost.Execute(ctx, request.GetModule(), request.GetCapability(), request.GetInput())
	if executeError == nil {
		return &agentprotocol.ExecuteCapabilityResponse{Output: output}, nil
	}
	for _, mapping := range capabilityFailures {
		if errors.Is(executeError, mapping.hostError) {
			return &agentprotocol.ExecuteCapabilityResponse{Failure: mapping.failure}, nil
		}
	}
	// The host documents no other error: this is a bug.
	server.logger.Error("a capability call failed with an error that has no code", "error", fmt.Sprintf("%T", executeError))
	return nil, status.Error(codes.Internal, "the capability call failed")
}

// StreamModuleEvents sends the hub the module host's events as they're
// accepted, until the hub ends the call, opens a newer one (Aborted), or the
// agent stops (Unavailable). Only one stream reads the host's events at a
// time.
func (server *Server) StreamModuleEvents(_ *agentprotocol.StreamModuleEventsRequest, hub grpc.ServerStreamingServer[agentprotocol.ModuleEvent]) error {
	replacedSignal := server.openEventStream()
	defer server.closeEventStream(replacedSignal)
	server.logger.Info("module event stream opened")
	for {
		select {
		case <-replacedSignal:
			server.logger.Info("module event stream ended", "cause", streamReplaced)
			return status.Error(codes.Aborted, "the hub opened a newer module event stream")
		case <-server.stopSignal:
			server.logger.Info("module event stream ended", "cause", streamAgentStopped)
			return status.Error(codes.Unavailable, "the agent is stopping")
		case <-hub.Context().Done():
			server.logger.Info("module event stream ended", "cause", streamFailed)
			return status.FromContextError(hub.Context().Err()).Err()
		case event := <-server.moduleHost.Events():
			// An event whose send fails is lost: the hub keeps only the latest
			// events anyway.
			if sendError := hub.Send(&agentprotocol.ModuleEvent{Module: event.Module, Name: event.Name, Summary: event.Summary}); sendError != nil {
				server.logger.Info("module event stream ended", "cause", streamFailed, "error", sendError)
				return status.Error(codes.Unavailable, "the module event stream failed")
			}
		}
	}
}

// openEventStream makes a new module event stream the only one, and returns
// the signal that is closed when a newer one replaces it. Close it with
// closeEventStream.
func (server *Server) openEventStream() <-chan struct{} {
	replacedSignal := make(chan struct{})
	server.eventStreamMutex.Lock()
	previous := server.eventStreamReplaced
	server.eventStreamReplaced = replacedSignal
	server.eventStreamMutex.Unlock()
	if previous != nil {
		close(previous)
	}
	return replacedSignal
}

// closeEventStream forgets the stream whose signal replacedSignal is, unless
// a newer one has replaced it already.
func (server *Server) closeEventStream(replacedSignal <-chan struct{}) {
	server.eventStreamMutex.Lock()
	defer server.eventStreamMutex.Unlock()
	if server.eventStreamReplaced == replacedSignal {
		server.eventStreamReplaced = nil
	}
}

// moduleStatuses returns statuses as the protocol has them.
func moduleStatuses(statuses []modules.Status) []*agentprotocol.ModuleStatus {
	encoded := make([]*agentprotocol.ModuleStatus, 0, len(statuses))
	for _, moduleStatus := range statuses {
		encoded = append(encoded, &agentprotocol.ModuleStatus{
			Id: moduleStatus.ID, State: moduleStateCodes[moduleStatus.State], Failure: moduleFailureCodes[moduleStatus.Reason],
			Revision: moduleStatus.Revision, DroppedEventCount: moduleStatus.DroppedEvents,
		})
	}
	return encoded
}
