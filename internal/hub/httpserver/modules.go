package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"unicode/utf8"

	"elohim/internal/hub/agents"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/modules"
	"elohim/sdk"
	"elohim/sdk/schema"
)

// The names that the body of a module change may hold.
const (
	moduleEnabledField = "enabled"
	moduleConfigField  = "config"
)

var moduleChangeFields = map[string]struct{}{moduleEnabledField: {}, moduleConfigField: {}}

// The details of the 400 and 404 problems of the module operations.
const (
	noMachineDetail     = "No machine has this ID."
	badModuleIDDetail   = "No module can have this ID."
	badCapabilityDetail = "No capability can have this name."
	badEventDetail      = "No event can have this name."
)

// moduleRefusalDetails are the texts for the reasons why something can't be done
// with a module now.
var moduleRefusalDetails = map[modules.Refusal]string{
	modules.RefusalMachineNotUp:      "The machine isn't up.",
	modules.RefusalNotReported:       "The machine's agent doesn't report this module.",
	modules.RefusalNotAvailable:      "The module can't run on this machine.",
	modules.RefusalDeveloperModeOff:  "The module is offered only in developer mode, which is off.",
	modules.RefusalDisabled:          "The module isn't enabled on this machine.",
	modules.RefusalNotApplied:        "The machine's agent hasn't applied the module's latest settings.",
	modules.RefusalUnknownCapability: "The module has no capability with this name.",
}

// callFailureDetails are the texts for the capability calls that failed with a
// 502 problem.
var callFailureDetails = map[modules.CallFailure]string{
	modules.CallModuleFailed:   "The module failed.",
	modules.CallResultInvalid:  "The module's result doesn't match its schema, or has text that can't be shown.",
	modules.CallResultTooLarge: "The module's result is too large.",
	modules.CallAgentRefused:   "The machine's agent refused the call.",
	modules.CallConnectionLost: "The connection to the machine's agent was lost during the call.",
}

// newModuleConflict returns the 409 problem for what can't be done with a module
// now.
func newModuleConflict(refusal modules.Refusal) ModuleConflictApplicationProblemPlusJSONResponse {
	return ModuleConflictApplicationProblemPlusJSONResponse{
		Type:   "about:blank",
		Title:  http.StatusText(http.StatusConflict),
		Status: http.StatusConflict,
		Detail: moduleRefusalDetails[refusal],
		Code:   ModuleProblemCode(refusal),
	}
}

// ListMachineModules answers with every module that the machine's agent reports,
// or last reported if it's disconnected (stale), and every one with stored
// settings, ordered by ID. The module that only developer mode offers is left
// out while that is off. A machine without any has an empty list; an unknown
// machine is a 404 problem.
func (operations operations) ListMachineModules(ctx context.Context, request ListMachineModulesRequestObject) (ListMachineModulesResponseObject, error) {
	listed, listError := operations.modules.List(ctx, request.Id)
	if errors.Is(listError, machines.ErrNotFound) {
		return ListMachineModules404ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, noMachineDetail)),
		}, nil
	}
	if listError != nil {
		return nil, listError
	}
	entries := make([]MachineModule, 0, len(listed))
	for _, module := range listed {
		entries = append(entries, moduleEntry(module))
	}
	return ListMachineModules200JSONResponse{Modules: entries}, nil
}

// SaveMachineModule enables, disables or configures a module on a machine: all
// of the change or, if any of it is refused, nothing.
func (operations operations) SaveMachineModule(ctx context.Context, request SaveMachineModuleRequestObject) (SaveMachineModuleResponseObject, error) {
	if sdk.CheckModuleID(request.Module) != nil {
		return SaveMachineModule400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusBadRequest, badModuleIDDetail)),
		}, nil
	}
	change, problem := decodeModuleChange(*request.Body)
	if problem != nil {
		return SaveMachineModule400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	saved, saveError := operations.modules.Save(ctx, request.Id, request.Module, change, requestCaller(ctx))
	if errors.Is(saveError, machines.ErrNotFound) {
		return SaveMachineModule404ApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, noMachineDetail)), nil
	}
	if invalid, isInvalid := errors.AsType[*modules.InvalidConfigError](saveError); isInvalid {
		return SaveMachineModule400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(
			newFieldsProblem(payloadFieldErrors("/"+moduleConfigField, invalid.Faults)),
		)}, nil
	}
	if refused, isRefused := errors.AsType[*modules.RefusedError](saveError); isRefused {
		return SaveMachineModule409ApplicationProblemPlusJSONResponse{newModuleConflict(refused.Refusal)}, nil
	}
	if saveError != nil {
		return nil, saveError
	}
	return SaveMachineModule200JSONResponse(moduleEntry(saved)), nil
}

// RunModuleCapability runs a capability of a module on a machine and returns its
// result. No text of the module or the agent is in its problems.
func (operations operations) RunModuleCapability(ctx context.Context, request RunModuleCapabilityRequestObject) (RunModuleCapabilityResponseObject, error) {
	invalidDetail := ""
	switch {
	case sdk.CheckModuleID(request.Module) != nil:
		invalidDetail = badModuleIDDetail
	case sdk.CheckName(request.Name) != nil:
		invalidDetail = badCapabilityDetail
	case !utf8.Valid(*request.Body):
		invalidDetail = "The request body isn't valid UTF-8."
	}
	if invalidDetail != "" {
		return RunModuleCapability400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusBadRequest, invalidDetail)),
		}, nil
	}
	session, _ := requestSession(ctx) // the route needs one
	answer, runError := operations.modules.RunCapability(ctx, request.Id, request.Module, request.Name, *request.Body,
		requestCaller(ctx), mayUse(session.User, OperateMachines))
	if runError == nil {
		return RunModuleCapability200JSONResponse{Result: answer.Result, DurationMilliseconds: answer.Duration.Milliseconds()}, nil
	}
	if errors.Is(runError, modules.ErrNotReadOnly) {
		return nil, &missingPermissionError{permission: OperateMachines}
	}
	if errors.Is(runError, machines.ErrNotFound) {
		return RunModuleCapability404ApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, noMachineDetail)), nil
	}
	// Only the input's faults are the caller's to correct: a module's result has
	// faults of the same type.
	if rejected, isRejected := errors.AsType[*schema.PayloadError](runError); isRejected && errors.Is(runError, agents.ErrInputInvalid) {
		return RunModuleCapability400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newFieldsProblem(payloadFieldErrors("", rejected.Faults))),
		}, nil
	}
	if errors.Is(runError, agents.ErrTooManyCapabilityCalls) {
		return RunModuleCapability429ApplicationProblemPlusJSONResponse(
			newProblem(http.StatusTooManyRequests, "Too many capability calls wait for this machine."),
		), nil
	}
	if refused, isRefused := errors.AsType[*modules.RefusedError](runError); isRefused {
		return RunModuleCapability409ApplicationProblemPlusJSONResponse{newModuleConflict(refused.Refusal)}, nil
	}
	failed, isFailed := errors.AsType[*modules.CallFailedError](runError)
	if !isFailed {
		return nil, runError
	}
	if failed.Failure == modules.CallTimedOut {
		return RunModuleCapability504ApplicationProblemPlusJSONResponse(
			newProblem(http.StatusGatewayTimeout, "The capability call took too long."),
		), nil
	}
	return RunModuleCapability502ApplicationProblemPlusJSONResponse{
		Type:   "about:blank",
		Title:  http.StatusText(http.StatusBadGateway),
		Status: http.StatusBadGateway,
		Detail: callFailureDetails[failed.Failure],
		Code:   CapabilityProblemCode(failed.Failure),
	}, nil
}

// ListModuleEvents answers with the events that the hub has kept in memory of the
// machine's modules, newest first; the filters narrow those, so events that were
// pushed out are never found again. A filter that no module ID (or core, for the
// agent's own events) or event name can match is a 400 problem, checked before
// the machine; an unknown machine is a 404 problem.
func (operations operations) ListModuleEvents(ctx context.Context, request ListModuleEventsRequestObject) (ListModuleEventsResponseObject, error) {
	var moduleID, eventName, invalidDetail string
	if request.Params.Module != nil {
		moduleID = *request.Params.Module
		// The agent's own events have it, though no module does.
		if moduleID != sdk.CoreModuleID && sdk.CheckModuleID(moduleID) != nil {
			invalidDetail = badModuleIDDetail
		}
	}
	if request.Params.Event != nil {
		eventName = *request.Params.Event
		if sdk.CheckName(eventName) != nil {
			invalidDetail = badEventDetail
		}
	}
	if invalidDetail != "" {
		return ListModuleEvents400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusBadRequest, invalidDetail)),
		}, nil
	}
	exists, lookupError := operations.machines.Exists(ctx, request.Id)
	if lookupError != nil {
		return nil, lookupError
	}
	if !exists {
		return ListModuleEvents404ApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, noMachineDetail)), nil
	}
	latest := operations.modules.Events(request.Id, moduleID, eventName)
	events := make([]ModuleEvent, 0, len(latest))
	for _, event := range latest {
		events = append(events, ModuleEvent{
			Id: event.ID, Module: event.Module, Event: event.Event, Time: event.Time.UnixMilli(), Summary: event.Summary,
		})
	}
	return ListModuleEvents200JSONResponse{Events: events}, nil
}

// GetModule answers with what the hub knows of a module across the machines. An
// ID that no module can have is a 400 problem; the hub can't tell whether a
// module with any other exists.
func (operations operations) GetModule(ctx context.Context, request GetModuleRequestObject) (GetModuleResponseObject, error) {
	if sdk.CheckModuleID(request.Module) != nil {
		return GetModule400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusBadRequest, badModuleIDDetail)),
		}, nil
	}
	enabledMachineCount, countError := operations.modules.EnabledMachineCount(ctx, request.Module)
	if countError != nil {
		return nil, countError
	}
	return GetModule200JSONResponse{EnabledMachineCount: enabledMachineCount}, nil
}

// payloadFieldErrors returns the faults of a payload that a module's schema
// refused as the errors of a request body that has the payload at the JSON
// pointer location.
func payloadFieldErrors(location string, faults []schema.Fault) []FieldError {
	fieldErrors := make([]FieldError, 0, len(faults))
	for _, fault := range faults {
		fieldErrors = append(fieldErrors, FieldError{Pointer: location + fault.Pointer, Detail: fault.Text})
	}
	return fieldErrors
}

// moduleEntry returns module as the API has it.
func moduleEntry(module modules.Module) MachineModule {
	entry := MachineModule{
		Id: module.ID, Title: unlessEmpty(module.Title), Version: unlessEmpty(module.Version),
		Available: module.IsAvailable, AvailabilityReason: unlessEmpty(module.AvailabilityReason), Stale: module.IsStale,
		Enabled: module.IsEnabled, Config: module.Config, State: MachineModuleState(module.State),
		DeclarationProblem: unlessEmpty(module.DeclarationProblem),
	}
	if module.ConfigSchema != nil {
		entry.ConfigSchema = &module.ConfigSchema
	}
	if module.StateReason != "" {
		entry.StateReason = new(MachineModuleStateReason(module.StateReason))
	}
	return entry
}

// decodeModuleChange reads the body of a module change strictly (decodeObject),
// with each field of its type. It returns a 400 problem, with an entry per wrong
// field, for a body that fails; whether the config matches the module's schema
// is for modules.Registry.Save to say.
func decodeModuleChange(body json.RawMessage) (modules.Change, *Problem) {
	fields, problem := decodeObject(body)
	if problem != nil {
		return modules.Change{}, problem
	}
	var change modules.Change
	var fieldErrors []FieldError
	if value, hasEnabled := fields[moduleEnabledField]; hasEnabled {
		isEnabled, isBoolean := value.(bool)
		if !isBoolean {
			fieldErrors = append(fieldErrors, FieldError{Pointer: "/" + moduleEnabledField, Detail: "Must be true or false."})
		}
		change.IsEnabled = &isEnabled
	}
	if value, hasConfig := fields[moduleConfigField]; hasConfig {
		config, isObject := value.(map[string]any)
		if !isObject {
			fieldErrors = append(fieldErrors, FieldError{Pointer: "/" + moduleConfigField, Detail: "Must be an object."})
		}
		change.Config = encodeConfig(config)
	}
	fieldErrors = refuseUnknownFields(fields, moduleChangeFields, fieldErrors)
	if len(fieldErrors) > 0 {
		fieldsProblem := newFieldsProblem(fieldErrors)
		return modules.Change{}, &fieldsProblem
	}
	return change, nil
}

// encodeConfig returns a config that was parsed from JSON as modules.Change
// takes it.
func encodeConfig(config map[string]any) json.RawMessage {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	// As the caller wrote it: escaping <, > and & would only make it longer.
	encoder.SetEscapeHTML(false)
	if encodeError := encoder.Encode(config); encodeError != nil {
		// What was parsed from JSON always encodes.
		panic(fmt.Sprintf("encoding a parsed config: %v", encodeError))
	}
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n"))
}
