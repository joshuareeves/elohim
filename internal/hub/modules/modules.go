// Package modules is the hub's record of which modules are enabled on each
// machine, with their configs (spec m1/module-sdk): saving them, listing them
// with what the machine's agent reports, giving their panels for the machine's
// host screen (m1/settings-screens), and running their capabilities. It
// owns developer mode's rule of which module is offered only then, and audits
// what it changes and runs. The dialer (package agents) carries it all to the
// agents, and reads there what to send them (SettingsSource).
package modules

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"elohim/internal/hub/agents"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/machines"
	"elohim/sdk"
)

// developerModuleID is the module that is offered only in developer mode, on
// every machine: it's for diagnosing, not for everyday use. It's the one module
// the hub treats differently.
const developerModuleID = "diagnostics"

// emptyConfig is the config of a module that was never configured.
const emptyConfig = "{}"

// Dialer is what the registry needs from the hub's dialer of agents
// (agents.Dialer).
type Dialer interface {
	// Connections returns what the dialer last saw of every machine. A
	// machine missing from it has no connection.
	Connections() map[string]machines.Connection
	// ModuleReport returns what the hub knows of the modules on the machine's
	// agent; found is false when that is nothing.
	ModuleReport(machineID string) (report agents.ModuleReport, found bool)
	// SendModules has the machine's connection, if there is one, send its
	// agent the set of enabled modules again, and publishes on the machine's
	// topic that its modules changed, connected or not. It never blocks.
	SendModules(machineID string)
	// RunCapability runs a capability on the machine's agent. Its errors are
	// those of package agents.
	RunCapability(ctx context.Context, machineID, moduleID, capabilityName string, input json.RawMessage) (agents.CapabilityResult, error)
	// ModuleEvents returns the latest events of the machine's modules, oldest
	// first.
	ModuleEvents(machineID string) (events []agents.ModuleEvent, droppedCount uint64)
}

// Registry is the modules of the registered machines, stored in elohim.db. It's
// safe for concurrent use: its fields never change, and each change is one
// transaction.
type Registry struct {
	mainDatabase *sql.DB
	auditLog     *audit.Log
	dialer       Dialer
	logger       *slog.Logger
}

// NewRegistry returns the registry stored in mainDatabase, which must already
// be migrated, auditing to auditLog. dialer has the agents' reports and carries
// changes and calls to them.
func NewRegistry(mainDatabase *sql.DB, auditLog *audit.Log, dialer Dialer, logger *slog.Logger) *Registry {
	return &Registry{mainDatabase: mainDatabase, auditLog: auditLog, dialer: dialer, logger: logger}
}

// Refusal is the fixed code of why something can't be done with a module as
// things are now, with the values of the API's ModuleProblemCode.
type Refusal string

// The refusals. RefusalDisabled, RefusalNotApplied and RefusalUnknownCapability
// are of capability calls only.
const (
	// RefusalMachineNotUp means that the machine isn't up.
	RefusalMachineNotUp Refusal = "machineNotUp"
	// RefusalNotReported means that the machine's agent doesn't report the
	// module, or hasn't reported any on this connection yet.
	RefusalNotReported Refusal = "moduleNotReported"
	// RefusalNotAvailable means that the module can't run on the machine.
	RefusalNotAvailable Refusal = "moduleNotAvailable"
	// RefusalDeveloperModeOff means that the module is offered only in
	// developer mode, which is off.
	RefusalDeveloperModeOff Refusal = "developerModeOff"
	// RefusalDisabled means that the module isn't enabled on the machine.
	RefusalDisabled Refusal = "moduleDisabled"
	// RefusalNotApplied means that the agent hasn't applied the module's
	// latest settings.
	RefusalNotApplied Refusal = "moduleNotApplied"
	// RefusalUnknownCapability means that the module doesn't declare the
	// capability.
	RefusalUnknownCapability Refusal = "unknownCapability"
)

// RefusedError is returned (wrapped) for what can't be done now. Nothing was
// changed or sent.
type RefusedError struct {
	Refusal Refusal
}

func (refusedError *RefusedError) Error() string {
	return fmt.Sprintf("not possible with the module now: %s", refusedError.Refusal)
}

// machineFacts is what the registry needs of a machine's row and the settings.
type machineFacts struct {
	displayName     string
	isDeveloperMode bool
}

// offers reports whether the module may be listed, enabled and run at all.
func (facts machineFacts) offers(moduleID string) bool {
	return facts.isDeveloperMode || moduleID != developerModuleID
}

// readMachine returns the machine's facts, or an error wrapping
// machines.ErrNotFound if there is none. Read it before the machine's rows:
// turning developer mode off disables rows in the same transaction, so rows
// read later never show the developer module enabled when it's off.
func readMachine(ctx context.Context, mainDatabase *sql.DB, machineID string) (machineFacts, error) {
	return scanMachine(mainDatabase.QueryRowContext(ctx,
		"SELECT machines.display_name, settings.developer_mode FROM machines, settings WHERE machines.id = ? AND settings.id = 1", machineID))
}

// scanMachine reads the columns of machineFacts from row.
func scanMachine(row *sql.Row) (machineFacts, error) {
	var facts machineFacts
	scanError := row.Scan(&facts.displayName, &facts.isDeveloperMode)
	if errors.Is(scanError, sql.ErrNoRows) {
		return machineFacts{}, machines.ErrNotFound
	}
	if scanError != nil {
		return machineFacts{}, fmt.Errorf("reading the machine: %w", scanError)
	}
	return facts, nil
}

// storedModule is a module's row: what the hub has set for it on one machine.
type storedModule struct {
	id        string
	isEnabled bool
	config    json.RawMessage
	// revision counts the saves of the row, from 1; 0 without one.
	revision uint64
}

// readStoredModules returns the rows of the machine's modules by module ID,
// without those that facts say aren't offered.
func readStoredModules(
	ctx context.Context, mainDatabase *sql.DB, machineID string, facts machineFacts,
) (_ map[string]storedModule, readError error) {
	rows, queryError := mainDatabase.QueryContext(ctx,
		"SELECT module_id, enabled, config, revision FROM machine_modules WHERE machine_id = ?", machineID)
	if queryError != nil {
		return nil, fmt.Errorf("reading the machine's modules: %w", queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			readError = errors.Join(readError, fmt.Errorf("reading the machine's modules: %w", closeError))
		}
	}()
	storedModules := map[string]storedModule{}
	for rows.Next() {
		var stored storedModule
		var config string
		if scanError := rows.Scan(&stored.id, &stored.isEnabled, &config, &stored.revision); scanError != nil {
			return nil, fmt.Errorf("reading the machine's modules: %w", scanError)
		}
		stored.config = json.RawMessage(config)
		if facts.offers(stored.id) {
			storedModules[stored.id] = stored
		}
	}
	if rowsError := rows.Err(); rowsError != nil {
		return nil, fmt.Errorf("reading the machine's modules: %w", rowsError)
	}
	return storedModules, nil
}

// SettingsSource is where the dialer reads the set of enabled modules to send a
// machine's agent (agents.ModuleSettingsSource), as Registry has stored it.
// It's safe for concurrent use.
type SettingsSource struct {
	mainDatabase *sql.DB
}

// NewSettingsSource returns the source that reads mainDatabase, which must
// already be migrated.
func NewSettingsSource(mainDatabase *sql.DB) *SettingsSource {
	return &SettingsSource{mainDatabase: mainDatabase}
}

// ModuleSettings returns the modules to send the machine's agent, ordered by ID:
// the enabled ones that report has and whose stored config matches the schema
// it has for them. The developer module is among them only in developer mode.
// It returns none for a machine that isn't registered any more.
func (source *SettingsSource) ModuleSettings(
	ctx context.Context, machineID string, report agents.ModuleReport,
) ([]agents.ModuleSetting, error) {
	facts, machineError := readMachine(ctx, source.mainDatabase, machineID)
	if errors.Is(machineError, machines.ErrNotFound) {
		return nil, nil
	}
	if machineError != nil {
		return nil, machineError
	}
	storedModules, readError := readStoredModules(ctx, source.mainDatabase, machineID, facts)
	if readError != nil {
		return nil, readError
	}
	moduleSettings := make([]agents.ModuleSetting, 0, len(storedModules))
	// The report's modules are ordered by ID.
	for _, reported := range report.Modules {
		stored, isStored := storedModules[reported.ID]
		if !isStored || !stored.isEnabled || !fits(stored, reported) {
			continue
		}
		moduleSettings = append(moduleSettings, agents.ModuleSetting{ID: stored.id, Config: stored.config, Revision: stored.revision})
	}
	return moduleSettings, nil
}

// fits reports whether the module's stored config matches the config schema it
// has now, which an update of the agent may have changed.
func fits(stored storedModule, reported agents.ReportedModule) bool {
	return reported.Contract.Config.Validate(stored.config, sdk.MaximumConfigSize) == nil
}
