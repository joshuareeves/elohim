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
	// Address is a hostname or an IP literal.
	Address *string
	// Port is the one the hub dials: the agent isn't told.
	Port         *int
	DisplayName  *string
	ChipColor    *ChipColor
	IconOverride *IconChange
	Zone         *ZoneChange
}

// IconChange is a new icon override: Icon, or none if ClearsOverride is set,
// which shows the hub's guess again.
type IconChange struct {
	ClearsOverride bool
	Icon           Icon
}

// InvalidFields returns the fields of change whose values break their rules,
// in the order of the Field constants. Registry.Change checks them itself; use
// this only to report them beside what is wrong with a request besides. A zone
// that doesn't exist isn't among them: only Registry.Change looks for it.
func (change Change) InvalidFields() []InvalidField {
	var invalidFields []InvalidField
	if change.Address != nil {
		if _, detail := normalizeAddress(*change.Address); detail != "" {
			invalidFields = append(invalidFields, InvalidField{Field: FieldAddress, Detail: detail})
		}
	}
	if change.Port != nil && !isPort(*change.Port) {
		invalidFields = append(invalidFields, InvalidField{Field: FieldPort, Detail: portDetail})
	}
	if change.DisplayName != nil {
		if detail := CheckDisplayName(*change.DisplayName); detail != "" {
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
	// address is in stored form.
	address     string
	port        int
	displayName string
	chipColor   ChipColor
	// iconOverride is "" for none.
	iconOverride Icon
	zone         namedZone
}

// applyTo returns current with the change made, which has no invalid field. The
// zone is left as it is, since its name has to be read for that.
func (change Change) applyTo(current changeableFields) changeableFields {
	if change.Address != nil {
		// The detail is empty: the address is a valid one.
		current.address, _ = normalizeAddress(*change.Address)
	}
	if change.Port != nil {
		current.port = *change.Port
	}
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
// override and no zone.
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
		{FieldAddress, fields.address, updated.address},
		{FieldPort, fields.port, updated.port},
		{FieldDisplayName, fields.displayName, updated.displayName},
		{FieldChipColor, string(fields.chipColor), string(updated.chipColor)},
		{FieldIconOverride, nullIfNone(fields.iconOverride), nullIfNone(updated.iconOverride)},
		{auditedZone, fields.zone.orNull(), updated.zone.orNull()},
	} {
		if field.oldValue != field.newValue {
			differences[string(field.name)] = oldAndNew(field.oldValue, field.newValue)
		}
	}
	return differences
}

// Change makes change to the machine, all of it or, if any field is invalid,
// nothing. caller is whose request it is, for the audit entry.
//
// Once a new address or port is committed the dialer is woken: it ends the
// connection it holds and dials there.
//
// It returns an *InvalidInputError for values that break the rules, an error
// wrapping ErrNotFound if no machine has this ID, one wrapping an
// *InvalidInputError if no zone has the new zone's ID, and one wrapping
// ErrAddressTaken if another machine has the address and port. What changes is
// recorded in one audit entry under the name the machine had, appended before
// the change is committed; a change to what the machine has already writes
// nothing.
func (registry *Registry) Change(ctx context.Context, machineID string, change Change, caller audit.Caller) error {
	if invalidFields := change.InvalidFields(); len(invalidFields) > 0 {
		return &InvalidInputError{Fields: invalidFields}
	}
	hasMoved := false
	changeError := database.InTransaction(ctx, registry.mainDatabase, func(transaction *sql.Tx) error {
		var current changeableFields
		var chipColor string
		var iconOverride, zoneID, zoneName sql.NullString
		// A write that changes nothing, so the transaction holds the write
		// lock before it reads what it compares with (database.InTransaction).
		scanError := transaction.QueryRowContext(ctx,
			`UPDATE machines SET id = id WHERE id = ?
			RETURNING address, port, display_name, chip_color, icon_override,
				zone_id, (SELECT name FROM zones WHERE zones.id = machines.zone_id)`, machineID).
			Scan(&current.address, &current.port, &current.displayName, &chipColor, &iconOverride, &zoneID, &zoneName)
		if errors.Is(scanError, sql.ErrNoRows) {
			return ErrNotFound
		}
		if scanError != nil {
			return fmt.Errorf("reading the machine: %w", scanError)
		}
		current.chipColor, current.iconOverride = ChipColor(chipColor), Icon(iconOverride.String)
		current.zone = namedZone{ID: zoneID.String, Name: zoneName.String}
		updated := change.applyTo(current)
		if change.Zone != nil {
			updated.zone = namedZone{}
			if !change.Zone.ClearsZone {
				chosenZone, zoneError := readChosenZone(ctx, transaction, change.Zone.ID)
				if zoneError != nil {
					return zoneError
				}
				updated.zone = chosenZone
			}
		}
		differences := current.differences(updated)
		if len(differences) == 0 {
			return nil
		}
		var isTaken bool
		takenError := transaction.QueryRowContext(ctx,
			"SELECT EXISTS (SELECT 1 FROM machines WHERE address = ? AND port = ? AND id <> ?)", updated.address, updated.port, machineID).
			Scan(&isTaken)
		if takenError != nil {
			return fmt.Errorf("looking for another machine with the address: %w", takenError)
		}
		if isTaken {
			return ErrAddressTaken
		}
		hasMoved = updated.address != current.address || updated.port != current.port
		_, updateError := transaction.ExecContext(ctx,
			"UPDATE machines SET address = ?, port = ?, display_name = ?, chip_color = ?, icon_override = ?, zone_id = ? WHERE id = ?",
			updated.address, updated.port, updated.displayName, string(updated.chipColor),
			sql.NullString{String: string(updated.iconOverride), Valid: updated.iconOverride != ""},
			sql.NullString{String: updated.zone.ID, Valid: updated.zone.ID != ""}, machineID)
		if updateError != nil {
			return fmt.Errorf("storing the change: %w", updateError)
		}
		return registry.auditLog.Append(ctx, changedEntry(machineID, current.displayName, differences).By(caller))
	})
	if changeError != nil {
		return fmt.Errorf("changing a machine: %w", changeError)
	}
	if hasMoved {
		registry.dialer.Wake(machineID)
	}
	return nil
}
