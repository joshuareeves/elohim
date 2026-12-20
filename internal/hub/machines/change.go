package machines

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// Change is what Registry.Change changes of a machine. A nil field leaves
// that part as it is.
type Change struct {
	DisplayName  *string
	ChipColor    *ChipColor
	IconOverride *IconChange
}

// IconChange is a new icon override: Icon, or none if ClearsOverride is set,
// which shows the hub's guess again.
type IconChange struct {
	ClearsOverride bool
	Icon           Icon
}

// InvalidFields returns the fields of change whose values break their rules,
// in the order of the Field constants. Registry.Change checks them itself; use
// this only to report them beside what is wrong with a request besides.
func (change Change) InvalidFields() []InvalidField {
	var invalidFields []InvalidField
	if change.DisplayName != nil {
		if detail := checkDisplayName(*change.DisplayName); detail != "" {
			invalidFields = append(invalidFields, InvalidField{Field: FieldDisplayName, Detail: detail})
		}
	}
	if change.ChipColor != nil && !isChipColor(*change.ChipColor) {
		invalidFields = append(invalidFields, InvalidField{Field: FieldChipColor, Detail: chipColorDetail})
	}
	if change.IconOverride != nil && !change.IconOverride.ClearsOverride && !isIcon(change.IconOverride.Icon) {
		invalidFields = append(invalidFields, InvalidField{Field: FieldIconOverride, Detail: iconOverrideDetail})
	}
	return invalidFields
}

// changeableFields are what of a machine's row a Change can change.
type changeableFields struct {
	displayName string
	chipColor   ChipColor
	// iconOverride is "" for none.
	iconOverride Icon
}

// applyTo returns current with the change made.
func (change Change) applyTo(current changeableFields) changeableFields {
	if change.DisplayName != nil {
		current.displayName = *change.DisplayName
	}
	if change.ChipColor != nil {
		current.chipColor = *change.ChipColor
	}
	if change.IconOverride != nil {
		current.iconOverride = change.IconOverride.Icon
		if change.IconOverride.ClearsOverride {
			current.iconOverride = ""
		}
	}
	return current
}

// differences returns the fields that differ between fields and updated, each with
// its old and new value, as the audit log records them: null for no icon
// override.
func (fields changeableFields) differences(updated changeableFields) map[string]any {
	nullIfNone := func(icon Icon) any {
		if icon == "" {
			return nil
		}
		return string(icon)
	}
	differences := map[string]any{}
	for _, field := range []struct {
		name               Field
		oldValue, newValue any
	}{
		{FieldDisplayName, fields.displayName, updated.displayName},
		{FieldChipColor, string(fields.chipColor), string(updated.chipColor)},
		{FieldIconOverride, nullIfNone(fields.iconOverride), nullIfNone(updated.iconOverride)},
	} {
		if field.oldValue != field.newValue {
			differences[string(field.name)] = map[string]any{"old": field.oldValue, "new": field.newValue}
		}
	}
	return differences
}

// Change makes change to the machine, all of it or, if any field is invalid,
// nothing. sourceIP is the caller's address, for the audit entry ("" if
// unknown).
//
// It returns an *InvalidInputError for values that break the rules, and an
// error wrapping ErrNotFound if no machine has this ID. What changes is
// recorded in one audit entry under the name the machine had, appended before
// the change is committed; a change to what the machine has already writes
// nothing.
func (registry *Registry) Change(ctx context.Context, machineID string, change Change, sourceIP string) error {
	if invalidFields := change.InvalidFields(); len(invalidFields) > 0 {
		return &InvalidInputError{Fields: invalidFields}
	}
	changeError := database.InTransaction(ctx, registry.mainDatabase, func(transaction *sql.Tx) error {
		var displayName, chipColor string
		var iconOverride sql.NullString
		// A write that changes nothing, so the transaction holds the write
		// lock before it reads what it compares with (database.InTransaction).
		scanError := transaction.QueryRowContext(ctx,
			"UPDATE machines SET id = id WHERE id = ? RETURNING display_name, chip_color, icon_override", machineID).
			Scan(&displayName, &chipColor, &iconOverride)
		if errors.Is(scanError, sql.ErrNoRows) {
			return ErrNotFound
		}
		if scanError != nil {
			return fmt.Errorf("reading the machine: %w", scanError)
		}
		current := changeableFields{displayName: displayName, chipColor: ChipColor(chipColor), iconOverride: Icon(iconOverride.String)}
		updated := change.applyTo(current)
		differences := current.differences(updated)
		if len(differences) == 0 {
			return nil
		}
		_, updateError := transaction.ExecContext(ctx, "UPDATE machines SET display_name = ?, chip_color = ?, icon_override = ? WHERE id = ?",
			updated.displayName, string(updated.chipColor),
			sql.NullString{String: string(updated.iconOverride), Valid: updated.iconOverride != ""}, machineID)
		if updateError != nil {
			return fmt.Errorf("storing the change: %w", updateError)
		}
		return registry.auditLog.Append(ctx, audit.Entry{
			ActorType:  audit.ActorAnonymous,
			Action:     "machine.changed",
			TargetType: "machine",
			TargetID:   machineID,
			TargetName: current.displayName,
			Result:     audit.ResultSuccess,
			SourceIP:   sourceIP,
			Details:    differences,
		})
	})
	if changeError != nil {
		return fmt.Errorf("changing a machine: %w", changeError)
	}
	return nil
}
