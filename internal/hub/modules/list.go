package modules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"elohim/internal/hub/agents"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/screens"
)

// State is what a module does on a machine, as the hub knows it, with the values
// of the API's MachineModuleState.
type State string

// The states.
const (
	// StateDisabled is a module that the hub has disabled.
	StateDisabled State = "disabled"
	// StatePending is an enabled module whose latest settings the agent hasn't
	// confirmed yet.
	StatePending State = "pending"
	// StateRunning is a module that the agent runs with them.
	StateRunning State = "running"
	// StateFailed is an enabled module that doesn't run, for its StateReason.
	StateFailed State = "failed"
	// StateUnavailable is an enabled module that the agent doesn't report with
	// a valid description.
	StateUnavailable State = "unavailable"
)

// StateReason is the fixed code of why a module is in its state, or of what is
// wrong with one that works, with the values of the API's
// MachineModuleStateReason: an agents.ModuleFailure, or one of the hub's own
// below. "" is none.
type StateReason string

const (
	// StateReasonConfigInvalid is a stored config that doesn't match the
	// module's config schema any more. It isn't sent to the agent.
	StateReasonConfigInvalid StateReason = "configInvalid"
	// StateReasonDescribeInvalid is a module whose description the hub or its
	// agent refused, so that nothing is known of it but its ID.
	StateReasonDescribeInvalid = StateReason(agents.ModuleFailureDescribeInvalid)
	// StateReasonDeclarationInvalid is an enabled module whose panels the hub
	// refused, so that it has none. It works all the same, and keeps its state,
	// StateRunning or StatePending.
	StateReasonDeclarationInvalid StateReason = "declarationInvalid"
)

// Module is a module on a machine: what the agent reports of it and what the hub
// has set for it. Title, Version, AvailabilityReason, ConfigSchema and
// DeclarationProblem are the agent's, to be shown as text only and never logged.
type Module struct {
	ID string
	// Title, Version, AvailabilityReason and ConfigSchema are empty unless the
	// agent reports the module with a valid description.
	Title              string
	Version            string
	ConfigSchema       json.RawMessage
	IsAvailable        bool
	AvailabilityReason string
	// IsStale says that what the agent reported is from before now.
	IsStale   bool
	IsEnabled bool
	// Config is the stored one, or an empty object.
	Config      json.RawMessage
	State       State
	StateReason StateReason
	// DeclarationProblem is why the hub refused the module's panels, exactly
	// when StateReason is StateReasonDeclarationInvalid.
	DeclarationProblem string
}

// reportIndex is a machine's module report, by module ID.
type reportIndex struct {
	isStale bool
	modules map[string]agents.ReportedModule
	// invalidIDs are the modules whose description the hub or the agent
	// refused.
	invalidIDs map[string]struct{}
	statuses   map[string]agents.ModuleStatus
}

// indexedReport returns the report the dialer has of the machine's modules now.
func (registry *Registry) indexedReport(machineID string) reportIndex {
	report, isFound := registry.dialer.ModuleReport(machineID)
	index := reportIndex{
		isStale:    !isFound || report.Stale,
		modules:    make(map[string]agents.ReportedModule, len(report.Modules)),
		invalidIDs: make(map[string]struct{}, len(report.Refused)),
		statuses:   make(map[string]agents.ModuleStatus, len(report.Statuses)),
	}
	for _, reported := range report.Modules {
		index.modules[reported.ID] = reported
	}
	for _, refused := range report.Refused {
		index.invalidIDs[refused.ID] = struct{}{}
	}
	for _, status := range report.Statuses {
		index.statuses[status.ID] = status
		// The agent leaves a module whose description it refused out of the
		// report, and says so only here.
		if _, isReported := index.modules[status.ID]; !isReported && status.Failure == agents.ModuleFailureDescribeInvalid {
			index.invalidIDs[status.ID] = struct{}{}
		}
	}
	return index
}

// List returns every module that the machine's agent reports and every one that
// has stored settings, ordered by ID and never nil. The developer module is left
// out unless developer mode is on. It returns an error wrapping
// machines.ErrNotFound if no machine has this ID.
func (registry *Registry) List(ctx context.Context, machineID string) ([]Module, error) {
	facts, machineError := readMachine(ctx, registry.mainDatabase, machineID)
	if machineError != nil {
		return nil, fmt.Errorf("listing a machine's modules: %w", machineError)
	}
	storedModules, readError := readStoredModules(ctx, registry.mainDatabase, machineID, facts)
	if readError != nil {
		return nil, readError
	}
	index := registry.indexedReport(machineID)

	moduleIDs := make(map[string]struct{}, len(storedModules)+len(index.modules)+len(index.invalidIDs))
	for moduleID := range storedModules {
		moduleIDs[moduleID] = struct{}{}
	}
	for moduleID := range index.modules {
		moduleIDs[moduleID] = struct{}{}
	}
	for moduleID := range index.invalidIDs {
		moduleIDs[moduleID] = struct{}{}
	}
	listed := make([]Module, 0, len(moduleIDs))
	for moduleID := range moduleIDs {
		if !facts.offers(moduleID) {
			continue
		}
		stored, isStored := storedModules[moduleID]
		if !isStored {
			stored = unsavedModule(moduleID)
		}
		listed = append(listed, index.moduleOf(stored))
	}
	slices.SortFunc(listed, func(first, second Module) int { return strings.Compare(first.ID, second.ID) })
	return listed, nil
}

// Panels returns the panels to add to the host screen of the machine (package
// screens' HostScreen): those of each module that is enabled on it, ordered by
// module ID, as its agent last declared them, whether the machine is up or not. A
// module whose panels the hub refused has none, and neither has one that isn't
// offered or that the agent hasn't reported since the hub started. It returns
// none for a machine that isn't registered.
func (registry *Registry) Panels(ctx context.Context, machineID string) ([]screens.ModulePanels, error) {
	facts, machineError := readMachine(ctx, registry.mainDatabase, machineID)
	if errors.Is(machineError, machines.ErrNotFound) {
		return nil, nil
	}
	if machineError != nil {
		return nil, fmt.Errorf("reading a machine's panels: %w", machineError)
	}
	storedModules, readError := readStoredModules(ctx, registry.mainDatabase, machineID, facts)
	if readError != nil {
		return nil, readError
	}
	// Read after the settings, so a change of either that comes in between is
	// published after this, and the page reads the screen again.
	report, _ := registry.dialer.ModuleReport(machineID)
	panels := make([]screens.ModulePanels, 0, len(report.Modules))
	for _, reported := range report.Modules { // ordered by ID
		if storedModules[reported.ID].isEnabled {
			panels = append(panels, reported.Panels)
		}
	}
	return panels, nil
}

// EnabledMachineCount returns on how many machines the module moduleID is
// enabled in the hub's settings, whether they are up or not and whatever their
// agents report: 0 also for a module that doesn't exist.
func (registry *Registry) EnabledMachineCount(ctx context.Context, moduleID string) (int, error) {
	var count int
	scanError := registry.mainDatabase.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM machine_modules WHERE module_id = ? AND enabled = 1", moduleID).Scan(&count)
	if scanError != nil {
		return 0, fmt.Errorf("counting the machines with a module enabled: %w", scanError)
	}
	return count, nil
}

// unsavedModule is what the hub has for a module without a row.
func unsavedModule(moduleID string) storedModule {
	return storedModule{id: moduleID, config: json.RawMessage(emptyConfig)}
}

// moduleOf returns the module with what is stored of it.
func (index reportIndex) moduleOf(stored storedModule) Module {
	module := Module{ID: stored.id, IsStale: index.isStale, IsEnabled: stored.isEnabled, Config: stored.config}
	module.State, module.StateReason = index.stateOf(stored)
	if reported, isReported := index.modules[stored.id]; isReported {
		module.Title, module.Version, module.ConfigSchema = reported.Title, reported.Version, reported.ConfigSchema
		module.IsAvailable, module.AvailabilityReason = reported.Available, reported.AvailabilityReason
		if module.StateReason == StateReasonDeclarationInvalid {
			module.DeclarationProblem = reported.DeclarationProblem
		}
	}
	return module
}

// stateOf is the one place a module's state is decided, from what is stored of
// it and the report, so nothing stale is ever stored.
func (index reportIndex) stateOf(stored storedModule) (State, StateReason) {
	reported, isReported := index.modules[stored.id]
	var unreportedReason StateReason
	if _, isInvalid := index.invalidIDs[stored.id]; isInvalid {
		unreportedReason = StateReasonDescribeInvalid
	}
	switch {
	case !stored.isEnabled:
		return StateDisabled, unreportedReason
	case !isReported:
		return StateUnavailable, unreportedReason
	case !fits(stored, reported):
		return StateFailed, StateReasonConfigInvalid
	}
	// A failure has a reason of its own instead.
	var declarationReason StateReason
	if reported.DeclarationProblem != "" {
		declarationReason = StateReasonDeclarationInvalid
	}
	// A status of another revision is about settings that were replaced since.
	status, isKnown := index.statuses[stored.id]
	if isKnown && status.Revision == stored.revision {
		switch status.State {
		case agents.ModuleStateRunning:
			return StateRunning, declarationReason
		case agents.ModuleStateFailed:
			return StateFailed, StateReason(status.Failure)
		case agents.ModuleStateDisabled, agents.ModuleStateConfiguring:
		}
	}
	return StatePending, declarationReason
}

// Events returns the latest events of the machine's modules that the hub has
// kept, newest first and never nil: those of the module moduleID, or of any if
// it's "", with the name eventName, or any if it's "". It returns none for a
// machine that isn't registered; ask machines.Registry.Exists first.
func (registry *Registry) Events(machineID, moduleID, eventName string) []agents.ModuleEvent {
	kept, _ := registry.dialer.ModuleEvents(machineID)
	matching := make([]agents.ModuleEvent, 0, len(kept))
	for _, event := range slices.Backward(kept) {
		if (moduleID == "" || event.Module == moduleID) && (eventName == "" || event.Event == eventName) {
			matching = append(matching, event)
		}
	}
	return matching
}
