package modules

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/machines"
	"elohim/sdk"
	"elohim/sdk/schema"
)

// Change is what a user saves for a module on a machine.
type Change struct {
	// IsEnabled is nil to leave the module enabled or disabled as it's stored
	// when the change is saved.
	IsEnabled *bool
	// Config is the whole config, encoded from one parse (encoding/json's order
	// of names and no spaces), so that the same config is the same text. nil
	// keeps the stored one.
	Config json.RawMessage
}

// InvalidConfigError is returned (wrapped) by Save for a config that doesn't
// match the module's schema.
type InvalidConfigError struct {
	// Faults say what is wrong and where in the config, as
	// schema.PayloadError.Faults has them. They're for the caller only: never
	// log them.
	Faults []schema.Fault
}

func (configError *InvalidConfigError) Error() string {
	return "the config doesn't match the module's schema"
}

// Save stores change for the module moduleID, which must have passed
// sdk.CheckModuleID, on the machine, and has the dialer send the machine's agent
// the new set and publish on the machine's topic that its modules changed. It
// returns the module as List has it then. sourceIP is the caller's address, for
// the audit entries ("" if unknown).
//
// Every save raises the module's revision, also that of an enabled module with
// nothing changed, or with an empty change, which is how a user has the agent
// retry a failed one. Only a save that leaves a disabled module as it is writes
// and audits nothing, and neither sends nor publishes. Disabling with the config
// kept always works. Any other change needs the machine up and its agent
// reporting the module; enabling needs it available too, and the config that is
// stored then must match the module's schema.
//
// It returns an error wrapping machines.ErrNotFound if no machine has this ID, a
// *RefusedError if the change isn't possible now, and an *InvalidConfigError.
// The audit entries, which say that a config changed but not what is in it, are
// appended before the change is committed.
func (registry *Registry) Save(ctx context.Context, machineID, moduleID string, change Change, sourceIP string) (Module, error) {
	isUp := registry.dialer.Connections()[machineID].Status == machines.ConnectionUp
	index := registry.indexedReport(machineID)
	var saved storedModule
	hasSaved := false
	saveError := database.InTransaction(ctx, registry.mainDatabase, func(transaction *sql.Tx) error {
		// The first statement is a write that changes nothing, so the
		// transaction holds the write lock, and neither another save nor a
		// change of developer mode can come between the checks and the change.
		facts, machineError := scanMachine(transaction.QueryRowContext(ctx, `
			UPDATE machines SET display_name = display_name WHERE id = ?
			RETURNING display_name, (SELECT developer_mode FROM settings WHERE id = 1)`, machineID))
		if machineError != nil {
			return machineError
		}
		current, readError := readStoredModule(ctx, transaction, machineID, moduleID)
		if readError != nil {
			return readError
		}
		saved = current
		if change.IsEnabled != nil {
			saved.isEnabled = *change.IsEnabled
		}
		if change.Config != nil {
			saved.config = change.Config
		}
		hasConfigChange := !bytes.Equal(saved.config, current.config)
		if !saved.isEnabled && !current.isEnabled && !hasConfigChange {
			return nil
		}
		if saved.isEnabled || hasConfigChange {
			if checkError := index.checkChange(current, saved, facts, isUp); checkError != nil {
				return checkError
			}
		}
		saved.revision++
		_, writeError := transaction.ExecContext(ctx, `
			INSERT INTO machine_modules (machine_id, module_id, enabled, config, revision) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (machine_id, module_id) DO UPDATE SET enabled = excluded.enabled, config = excluded.config, revision = excluded.revision`,
			machineID, moduleID, saved.isEnabled, string(saved.config), saved.revision)
		if writeError != nil {
			return fmt.Errorf("storing the module: %w", writeError)
		}
		hasSaved = true
		for _, action := range actionsOf(current, saved, hasConfigChange) {
			if auditError := registry.auditLog.Append(ctx, moduleEntry(action, machineID, facts.displayName, moduleID, sourceIP)); auditError != nil {
				return auditError
			}
		}
		return nil
	})
	if saveError != nil {
		return Module{}, fmt.Errorf("saving a module: %w", saveError)
	}
	if hasSaved {
		registry.dialer.SendModules(machineID)
	}
	return index.moduleOf(saved), nil
}

// readStoredModule returns the module's row, or unsavedModule if it has none.
func readStoredModule(ctx context.Context, transaction *sql.Tx, machineID, moduleID string) (storedModule, error) {
	stored := storedModule{id: moduleID}
	var config string
	scanError := transaction.QueryRowContext(ctx,
		"SELECT enabled, config, revision FROM machine_modules WHERE machine_id = ? AND module_id = ?", machineID, moduleID).
		Scan(&stored.isEnabled, &config, &stored.revision)
	if errors.Is(scanError, sql.ErrNoRows) {
		return unsavedModule(moduleID), nil
	}
	if scanError != nil {
		return storedModule{}, fmt.Errorf("reading the module: %w", scanError)
	}
	stored.config = json.RawMessage(config)
	return stored, nil
}

// checkChange returns why the module can't be saved as changed, a *RefusedError
// or an *InvalidConfigError, or nil: changed is enabled or has another config
// than current.
func (index reportIndex) checkChange(current, changed storedModule, facts machineFacts, isUp bool) error {
	reported, isReported := index.modules[changed.id]
	switch {
	case !facts.offers(changed.id):
		return &RefusedError{Refusal: RefusalDeveloperModeOff}
	case !isUp:
		return &RefusedError{Refusal: RefusalMachineNotUp}
	case index.isStale || !isReported:
		return &RefusedError{Refusal: RefusalNotReported}
	case changed.isEnabled && !current.isEnabled && !reported.Available:
		return &RefusedError{Refusal: RefusalNotAvailable}
	}
	configError := reported.Contract.Config.Validate(changed.config, sdk.MaximumConfigSize)
	if rejected, isRejected := errors.AsType[*schema.PayloadError](configError); isRejected {
		return &InvalidConfigError{Faults: rejected.Faults}
	}
	return nil
}

// The audited actions on a module.
const (
	actionEnabled       = "module.enabled"
	actionDisabled      = "module.disabled"
	actionConfigured    = "module.configured"
	actionCapabilityRun = "module.capability.run"
)

// actionsOf returns what a save is audited as. Saving an enabled module again
// with nothing changed is module.configured: the agent configures it again.
func actionsOf(current, saved storedModule, hasConfigChange bool) []string {
	var actions []string
	isResave := saved.isEnabled && current.isEnabled
	if hasConfigChange || isResave {
		actions = append(actions, actionConfigured)
	}
	if saved.isEnabled && !current.isEnabled {
		actions = append(actions, actionEnabled)
	}
	if !saved.isEnabled && current.isEnabled {
		actions = append(actions, actionDisabled)
	}
	return actions
}

// moduleEntry returns the audit entry of an action that succeeded on a module of
// the machine, by whoever called the API from sourceIP.
func moduleEntry(action, machineID, machineName, moduleID, sourceIP string) audit.Entry {
	return audit.Entry{
		ActorType:  audit.ActorAnonymous,
		Action:     action,
		TargetType: "machine",
		TargetID:   machineID,
		TargetName: machineName,
		Result:     audit.ResultSuccess,
		SourceIP:   sourceIP,
		Details:    map[string]any{"module": moduleID},
	}
}

// DisableDeveloperModules disables the developer module on every machine that
// has it enabled, keeping its config, as part of transaction, which turns
// developer mode off (settings.Store.Update calls it). Each is audited. It
// returns the IDs of those machines: call SendModules for each once the
// transaction is committed. sourceIP is that of whoever changes the setting.
func (registry *Registry) DisableDeveloperModules(ctx context.Context, transaction *sql.Tx, sourceIP string) ([]string, error) {
	disabled, disableError := disableOnEveryMachine(ctx, transaction)
	if disableError != nil {
		return nil, fmt.Errorf("disabling the module %s: %w", developerModuleID, disableError)
	}
	machineIDs := make([]string, 0, len(disabled))
	for _, machine := range disabled {
		entry := moduleEntry(actionDisabled, machine.id, machine.displayName, developerModuleID, sourceIP)
		entry.Details["reason"] = string(RefusalDeveloperModeOff)
		if auditError := registry.auditLog.Append(ctx, entry); auditError != nil {
			return nil, auditError
		}
		machineIDs = append(machineIDs, machine.id)
	}
	return machineIDs, nil
}

// namedMachine is a machine as an audit entry names it.
type namedMachine struct {
	id, displayName string
}

// disableOnEveryMachine disables the developer module wherever it's enabled and
// returns those machines.
func disableOnEveryMachine(ctx context.Context, transaction *sql.Tx) (_ []namedMachine, disableError error) {
	rows, queryError := transaction.QueryContext(ctx, `
		UPDATE machine_modules SET enabled = 0, revision = revision + 1 WHERE module_id = ? AND enabled = 1
		RETURNING machine_id, (SELECT display_name FROM machines WHERE machines.id = machine_id)`, developerModuleID)
	if queryError != nil {
		return nil, queryError
	}
	defer func() {
		disableError = errors.Join(disableError, rows.Close())
	}()
	var disabled []namedMachine
	for rows.Next() {
		var machine namedMachine
		if scanError := rows.Scan(&machine.id, &machine.displayName); scanError != nil {
			return nil, scanError
		}
		disabled = append(disabled, machine)
	}
	return disabled, rows.Err()
}

// SendModules has the dialer send the machine's agent its set of enabled modules
// again, and publish on the machine's topic that its modules changed, whether
// it's connected or not. Call it after a change made outside Save is committed.
func (registry *Registry) SendModules(machineID string) {
	registry.dialer.SendModules(machineID)
}
