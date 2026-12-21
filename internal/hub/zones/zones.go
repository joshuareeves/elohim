// Package zones is the hub's record of zones (spec m1/settings-screens): labels
// for the parts of the network that machines are in, which can be marked as
// exposed to the internet. They're for display only, never a trust level
// (ARCHITECTURE.md §5). It audits what it changes. Which zone a machine is in
// belongs to the machine, so package machines stores and audits that.
package zones

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/machines"
)

// ErrNotFound is returned (wrapped) for a zone ID that no zone has.
var ErrNotFound = errors.New("zone not found")

// ErrNameTaken is returned (wrapped) by Create and Change when another zone has
// the name, also in another case.
var ErrNameTaken = errors.New("a zone with this name already exists")

// InvalidNameError is returned by Create and Change for a name that breaks the
// rules of a display name.
type InvalidNameError struct {
	// Detail says what is wrong. It's written for the API's client and never
	// quotes the name.
	Detail string
}

func (nameError *InvalidNameError) Error() string { return "invalid zone name" }

// Zone is a zone as it was at the moment it was read, with how many machines were
// in it then.
type Zone struct {
	ID string
	// Name is as it was typed.
	Name string
	// IsExposed says that the zone faces the internet.
	IsExposed    bool
	MachineCount int
}

// Creation is a zone to create. Name must be acceptable (CheckName) and unique
// without regard to case.
type Creation struct {
	Name      string
	IsExposed bool
}

// Change is what Registry.Change changes of a zone. A nil field leaves that
// part as it is.
type Change struct {
	Name      *string
	IsExposed *bool
}

// Registry is the zones in elohim.db. It's safe for concurrent use: its fields
// never change, and each change is one transaction.
type Registry struct {
	mainDatabase *sql.DB
	auditLog     *audit.Log
	machines     *machines.Registry
}

// NewRegistry returns the zones stored in mainDatabase, which must already be
// migrated, auditing to auditLog. machineRegistry takes the machines out of a
// zone that is deleted; it must be of the same database.
func NewRegistry(mainDatabase *sql.DB, auditLog *audit.Log, machineRegistry *machines.Registry) *Registry {
	return &Registry{mainDatabase: mainDatabase, auditLog: auditLog, machines: machineRegistry}
}

// CheckName returns why name isn't acceptable for a zone, or "" if it is, as a
// sentence for the API's client that never quotes it: a zone's name follows the
// rules of a machine's display name. Create and Change apply it themselves; use
// it only to report a wrong name beside what is wrong with a request besides.
// Whether another zone has the name is only for those two to say.
func CheckName(name string) (detail string) { return machines.CheckDisplayName(name) }

// nameKey returns what makes a zone's name unique, and what zones are ordered
// by: the name in lower case. Two Unicode spellings of the same letters, such
// as é as one character and as e with an accent, have different keys.
func nameKey(name string) string { return strings.ToLower(name) }

// selectZones reads the columns that scanZone scans, of every zone.
const selectZones = `
	SELECT zones.id, zones.name, zones.exposed, (SELECT COUNT(*) FROM machines WHERE machines.zone_id = zones.id)
	FROM zones`

// List returns every zone, ordered by name without regard to case. The result
// is never nil.
func (registry *Registry) List(ctx context.Context) (_ []Zone, readError error) {
	rows, queryError := registry.mainDatabase.QueryContext(ctx, selectZones+" ORDER BY name_key")
	if queryError != nil {
		return nil, fmt.Errorf("reading zones: %w", queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			readError = errors.Join(readError, fmt.Errorf("reading zones: %w", closeError))
		}
	}()
	listed := []Zone{}
	for rows.Next() {
		zone, scanError := scanZone(rows)
		if scanError != nil {
			return nil, fmt.Errorf("reading zones: %w", scanError)
		}
		listed = append(listed, zone)
	}
	if rowsError := rows.Err(); rowsError != nil {
		return nil, fmt.Errorf("reading zones: %w", rowsError)
	}
	return listed, nil
}

// Get returns the one zone with zoneID, which may be any text, as List has it.
// It returns an error wrapping ErrNotFound if there is none.
func (registry *Registry) Get(ctx context.Context, zoneID string) (Zone, error) {
	zone, readError := scanZone(registry.mainDatabase.QueryRowContext(ctx, selectZones+" WHERE zones.id = ?", zoneID))
	if readError != nil {
		return Zone{}, fmt.Errorf("reading a zone: %w", readError)
	}
	return zone, nil
}

// storedRow is a *sql.Row, or *sql.Rows at one of them.
type storedRow interface {
	Scan(destinations ...any) error
}

// scanZone reads a row of selectZones. It returns ErrNotFound for a single row
// that isn't there.
func scanZone(row storedRow) (Zone, error) {
	var zone Zone
	scanError := row.Scan(&zone.ID, &zone.Name, &zone.IsExposed, &zone.MachineCount)
	if errors.Is(scanError, sql.ErrNoRows) {
		return Zone{}, ErrNotFound
	}
	return zone, scanError
}

// Create stores a new zone and returns it. sourceIP is the caller's address,
// for the audit entry ("" if unknown), which is appended before the zone is
// committed.
//
// It returns an *InvalidNameError for a name that breaks the rules, and an
// error wrapping ErrNameTaken if there is a zone with the name.
func (registry *Registry) Create(ctx context.Context, creation Creation, sourceIP string) (Zone, error) {
	if detail := CheckName(creation.Name); detail != "" {
		return Zone{}, &InvalidNameError{Detail: detail}
	}
	// The form of a machine's ID.
	zone := Zone{ID: strings.ToLower(rand.Text()), Name: creation.Name, IsExposed: creation.IsExposed}
	createError := database.InTransaction(ctx, registry.mainDatabase, func(transaction *sql.Tx) error {
		// The conflict clause names the key only, so any other constraint
		// failure is still an error.
		inserted, insertError := transaction.ExecContext(ctx,
			"INSERT INTO zones (id, name, name_key, exposed) VALUES (?, ?, ?, ?) ON CONFLICT (name_key) DO NOTHING",
			zone.ID, zone.Name, nameKey(zone.Name), zone.IsExposed)
		if insertError != nil {
			return fmt.Errorf("storing the zone: %w", insertError)
		}
		insertedRows, countError := inserted.RowsAffected()
		if countError != nil {
			return fmt.Errorf("storing the zone: %w", countError)
		}
		if insertedRows == 0 {
			return ErrNameTaken
		}
		return registry.auditLog.Append(ctx, zoneEntry("zone.created", zone, sourceIP, map[string]any{"exposed": zone.IsExposed}))
	})
	if createError != nil {
		return Zone{}, fmt.Errorf("creating a zone: %w", createError)
	}
	return zone, nil
}

// Change makes change to the zone, all of it or nothing, and returns the zone
// as it is then. sourceIP is the caller's address, for the audit entry ("" if
// unknown).
//
// It returns an *InvalidNameError for a name that breaks the rules, an error
// wrapping ErrNotFound if no zone has this ID, and one wrapping ErrNameTaken if
// another zone has the name. What changes is recorded in one audit entry under
// the name the zone had, appended before the change is committed, and none is
// written for its machines; a change to what the zone has already writes
// nothing.
func (registry *Registry) Change(ctx context.Context, zoneID string, change Change, sourceIP string) (Zone, error) {
	if change.Name != nil {
		if detail := CheckName(*change.Name); detail != "" {
			return Zone{}, &InvalidNameError{Detail: detail}
		}
	}
	var updated Zone
	changeError := database.InTransaction(ctx, registry.mainDatabase, func(transaction *sql.Tx) error {
		current, readError := lockZone(ctx, transaction, zoneID)
		if readError != nil {
			return readError
		}
		updated = current
		differences := map[string]any{}
		if change.Name != nil && *change.Name != current.Name {
			updated.Name = *change.Name
			differences["name"] = map[string]any{"old": current.Name, "new": updated.Name}
		}
		if change.IsExposed != nil && *change.IsExposed != current.IsExposed {
			updated.IsExposed = *change.IsExposed
			differences["exposed"] = map[string]any{"old": current.IsExposed, "new": updated.IsExposed}
		}
		if len(differences) == 0 {
			return nil
		}
		var isTaken bool
		takenError := transaction.QueryRowContext(ctx,
			"SELECT EXISTS (SELECT 1 FROM zones WHERE name_key = ? AND id <> ?)", nameKey(updated.Name), zoneID).Scan(&isTaken)
		if takenError != nil {
			return fmt.Errorf("looking for another zone with the name: %w", takenError)
		}
		if isTaken {
			return ErrNameTaken
		}
		_, updateError := transaction.ExecContext(ctx,
			"UPDATE zones SET name = ?, name_key = ?, exposed = ? WHERE id = ?", updated.Name, nameKey(updated.Name), updated.IsExposed, zoneID)
		if updateError != nil {
			return fmt.Errorf("storing the change: %w", updateError)
		}
		return registry.auditLog.Append(ctx, zoneEntry("zone.changed", current, sourceIP, differences))
	})
	if changeError != nil {
		return Zone{}, fmt.Errorf("changing a zone: %w", changeError)
	}
	return updated, nil
}

// Delete deletes the zone, however many machines are in it by now: they have no
// zone then. sourceIP is the caller's address, for the audit entries ("" if
// unknown): one for the zone and one for each of those machines, appended before
// the change is committed. It returns an error wrapping ErrNotFound if no zone
// has this ID.
func (registry *Registry) Delete(ctx context.Context, zoneID, sourceIP string) error {
	deleteError := database.InTransaction(ctx, registry.mainDatabase, func(transaction *sql.Tx) error {
		zone, readError := lockZone(ctx, transaction, zoneID)
		if readError != nil {
			return readError
		}
		if clearError := registry.machines.ClearZone(ctx, transaction, zone.ID, zone.Name, sourceIP); clearError != nil {
			return clearError
		}
		if _, removeError := transaction.ExecContext(ctx, "DELETE FROM zones WHERE id = ?", zoneID); removeError != nil {
			return fmt.Errorf("removing the zone: %w", removeError)
		}
		return registry.auditLog.Append(ctx, zoneEntry("zone.deleted", zone, sourceIP, map[string]any{"exposed": zone.IsExposed}))
	})
	if deleteError != nil {
		return fmt.Errorf("deleting a zone: %w", deleteError)
	}
	return nil
}

// lockZone returns the zone, as the first statement of transaction, which
// changes it. It returns ErrNotFound if no zone has the ID.
func lockZone(ctx context.Context, transaction *sql.Tx, zoneID string) (Zone, error) {
	// A write that changes nothing, so the transaction holds the write lock
	// before it reads what it compares with (database.InTransaction).
	zone, readError := scanZone(transaction.QueryRowContext(ctx, `
		UPDATE zones SET name = name WHERE id = ?
		RETURNING id, name, exposed, (SELECT COUNT(*) FROM machines WHERE machines.zone_id = zones.id)`, zoneID))
	if readError != nil && !errors.Is(readError, ErrNotFound) {
		return Zone{}, fmt.Errorf("reading the zone: %w", readError)
	}
	return zone, readError
}

// zoneEntry returns the audit entry of an action that succeeded on the zone, by
// whoever called the API from sourceIP. zone has the name it had before.
func zoneEntry(action string, zone Zone, sourceIP string, details map[string]any) audit.Entry {
	return audit.Entry{
		ActorType:  audit.ActorAnonymous,
		Action:     action,
		TargetType: "zone",
		TargetID:   zone.ID,
		TargetName: zone.Name,
		Result:     audit.ResultSuccess,
		SourceIP:   sourceIP,
		Details:    details,
	}
}
