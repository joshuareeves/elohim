package machines

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"elohim/internal/hub/audit"
)

// Zone is what a machine's entry has of the zone that the machine is in. The
// zones themselves are package zones'.
type Zone struct {
	ID        string
	Name      string
	IsExposed bool
}

// ZoneChange is a machine's new zone: the one with ID, or none if ClearsZone
// is set.
type ZoneChange struct {
	ClearsZone bool
	ID         string
}

// namedZone is a zone as a machine's audit entries have it: its ID, and its
// name at the time. The zero value is none.
type namedZone struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// orNull returns zone for an audit entry: null if it's none.
func (zone namedZone) orNull() any {
	if zone == (namedZone{}) {
		return nil
	}
	return zone
}

// readChosenZone returns the zone that a machine is to be in, as part of
// transaction, which stores that. It returns an *InvalidInputError if no zone
// has the ID, which may be any text.
func readChosenZone(ctx context.Context, transaction *sql.Tx, zoneID string) (namedZone, error) {
	zone := namedZone{ID: zoneID}
	// A write that changes nothing, so the transaction holds the write lock
	// from here on, if it didn't yet (database.InTransaction), and the zone
	// can't be deleted before the machine is stored with it.
	scanError := transaction.QueryRowContext(ctx, "UPDATE zones SET name = name WHERE id = ? RETURNING name", zoneID).Scan(&zone.Name)
	if errors.Is(scanError, sql.ErrNoRows) {
		return namedZone{}, &InvalidInputError{Fields: []InvalidField{{Field: FieldZoneID, Detail: zoneUnknownDetail}}}
	}
	if scanError != nil {
		return namedZone{}, fmt.Errorf("reading the zone: %w", scanError)
	}
	return zone, nil
}

// ClearZone takes every machine out of the zone, as part of transaction, which
// deletes it (zones.Registry.Delete calls it). Each of those machines gets its
// own audit entry, with zoneName as the zone's name. sourceIP is that of whoever
// deletes the zone.
func (registry *Registry) ClearZone(ctx context.Context, transaction *sql.Tx, zoneID, zoneName, sourceIP string) error {
	cleared, clearError := clearStoredZone(ctx, transaction, zoneID)
	if clearError != nil {
		return fmt.Errorf("taking the machines out of a zone: %w", clearError)
	}
	differences := map[string]any{auditedZone: oldAndNew(namedZone{ID: zoneID, Name: zoneName}, nil)}
	for _, machine := range cleared {
		if auditError := registry.auditLog.Append(ctx, changedEntry(machine.id, machine.displayName, sourceIP, differences)); auditError != nil {
			return auditError
		}
	}
	return nil
}

// namedMachine is a machine as an audit entry names it.
type namedMachine struct {
	id, displayName string
}

// clearStoredZone is ClearZone without the audit entries: it returns the machines
// that need one.
func clearStoredZone(ctx context.Context, transaction *sql.Tx, zoneID string) (_ []namedMachine, clearError error) {
	rows, queryError := transaction.QueryContext(ctx,
		"UPDATE machines SET zone_id = NULL WHERE zone_id = ? RETURNING id, display_name", zoneID)
	if queryError != nil {
		return nil, queryError
	}
	defer func() {
		clearError = errors.Join(clearError, rows.Close())
	}()
	var cleared []namedMachine
	for rows.Next() {
		var machine namedMachine
		if scanError := rows.Scan(&machine.id, &machine.displayName); scanError != nil {
			return nil, scanError
		}
		cleared = append(cleared, machine)
	}
	return cleared, rows.Err()
}

// auditedZone is the name that a machine's audit entries have its zone under.
// It isn't FieldZoneID, since they have the zone's name too.
const auditedZone = "zone"

// oldAndNew returns the change of one field as audit entries have it.
func oldAndNew(oldValue, newValue any) map[string]any {
	return map[string]any{"old": oldValue, "new": newValue}
}

// changedEntry returns the audit entry of a change to the machine, by whoever
// called the API from sourceIP. machineName is the name the machine had, and
// differences has each field that changed, as oldAndNew gives it.
func changedEntry(machineID, machineName, sourceIP string, differences map[string]any) audit.Entry {
	return audit.Entry{
		ActorType:  audit.ActorAnonymous,
		Action:     "machine.changed",
		TargetType: "machine",
		TargetID:   machineID,
		TargetName: machineName,
		Result:     audit.ResultSuccess,
		SourceIP:   sourceIP,
		Details:    differences,
	}
}
