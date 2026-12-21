package machines

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

// Tests for spec m1/settings-screens, AC-1: a machine's zone. Those of the
// requests are in package httpserver, those of the zones in package zones.

// addZone stores a zone that isn't exposed.
func (registry testRegistry) addZone(test *testing.T, zoneID, name string) {
	test.Helper()
	registry.execute(test, "INSERT INTO zones (id, name, name_key, exposed) VALUES (?, ?, ?, 0)", zoneID, name, strings.ToLower(name))
}

// clearZone takes the machines out of a zone and deletes it, as package zones
// does.
func (registry testRegistry) clearZone(test *testing.T, zoneID, name string) {
	test.Helper()
	clearError := database.InTransaction(context.Background(), registry.mainDatabase, func(transaction *sql.Tx) error {
		if clearError := registry.ClearZone(context.Background(), transaction, zoneID, name, "192.0.2.9"); clearError != nil {
			return clearError
		}
		_, deleteError := transaction.ExecContext(context.Background(), "DELETE FROM zones WHERE id = ?", zoneID)
		return deleteError
	})
	if clearError != nil {
		test.Fatal(clearError)
	}
}

// AC-1: a machine's zone is set at registration and by a change, and a change
// of something else leaves it. Its audit entries have the zone's ID and its name
// at the time, or null; what changes nothing has none, and the entry of a zone
// that is deleted goes to each machine that was in it.
func TestTheZoneOfAMachineIsStoredAndAudited(test *testing.T) {
	registry := newTestRegistry(test)
	registry.addZone(test, "dmzid", "DMZ")
	registry.addZone(test, "labid", "Lab")
	issuedToken, registerError := registry.Register(context.Background(), Registration{
		Address: "nas.example.com", Port: 7475, DisplayName: "NAS", Platform: PlatformDocker, ZoneID: new("dmzid"),
	}, testSourceIP)
	if registerError != nil {
		test.Fatal(registerError)
	}
	otherMachineID := registry.mustRegister(test, "pi.example.com", 7475, "Pi").MachineID
	if machine := registry.mustList(test)[0]; machine.Zone == nil || *machine.Zone != (Zone{ID: "dmzid", Name: "DMZ"}) {
		test.Errorf("registered with the zone %+v, want DMZ", machine.Zone)
	}

	auditedDMZ, auditedPerimeter := map[string]any{"id": "dmzid", "name": "DMZ"}, map[string]any{"id": "dmzid", "name": "Perimeter"}
	auditedLab := map[string]any{"id": "labid", "name": "Lab"}
	for _, step := range []struct {
		name     string
		change   Change
		wantZone *Zone
	}{
		{"nothing", Change{}, &Zone{ID: "dmzid", Name: "DMZ"}},
		{"the zone it has", Change{Zone: &ZoneChange{ID: "dmzid"}}, &Zone{ID: "dmzid", Name: "DMZ"}},
		{"another field", Change{DisplayName: new("Storage")}, &Zone{ID: "dmzid", Name: "DMZ"}},
		{"another zone", Change{Zone: &ZoneChange{ID: "labid"}}, &Zone{ID: "labid", Name: "Lab"}},
		{"no zone", Change{Zone: &ZoneChange{ClearsZone: true}}, nil},
		{"no zone again", Change{Zone: &ZoneChange{ClearsZone: true}}, nil},
	} {
		if machine := registry.mustChange(test, issuedToken.MachineID, step.change); !reflect.DeepEqual(machine.Zone, step.wantZone) {
			test.Errorf("after a change to %s its zone is %+v, want %+v", step.name, machine.Zone, step.wantZone)
		}
	}
	registry.execute(test, "UPDATE zones SET name = 'Perimeter' WHERE id = 'dmzid'")
	registry.mustChange(test, issuedToken.MachineID, Change{Zone: &ZoneChange{ID: "dmzid"}})
	registry.mustChange(test, otherMachineID, Change{Zone: &ZoneChange{ID: "labid"}})
	registry.clearZone(test, "dmzid", "Perimeter")
	if machine := registry.machineNow(test, issuedToken.MachineID); machine.Zone != nil {
		test.Errorf("after its zone was deleted it has the zone %+v, want none", machine.Zone)
	}
	if machine := registry.machineNow(test, otherMachineID); machine.Zone == nil || machine.Zone.Name != "Lab" {
		test.Errorf("after another zone was deleted it has the zone %+v, want Lab still", machine.Zone)
	}

	records := registry.auditRecords(test)
	for recordIndex, wantZone := range []any{auditedDMZ, nil} {
		details := records[recordIndex].Details
		if zone, isPresent := details["zone"]; !isPresent || !reflect.DeepEqual(zone, wantZone) {
			test.Errorf("registration %d was audited with %v, want the zone %v", recordIndex, details, wantZone)
		}
	}
	zoneChange := func(oldZone, newZone any) map[string]any {
		return map[string]any{"zone": map[string]any{"old": oldZone, "new": newZone}}
	}
	wantedEntries := []audit.Entry{
		{TargetID: issuedToken.MachineID, TargetName: "NAS", SourceIP: testSourceIP, Details: map[string]any{
			"displayName": map[string]any{"old": "NAS", "new": "Storage"},
		}},
		{TargetID: issuedToken.MachineID, TargetName: "Storage", SourceIP: testSourceIP, Details: zoneChange(auditedDMZ, auditedLab)},
		{TargetID: issuedToken.MachineID, TargetName: "Storage", SourceIP: testSourceIP, Details: zoneChange(auditedLab, nil)},
		{TargetID: issuedToken.MachineID, TargetName: "Storage", SourceIP: testSourceIP, Details: zoneChange(nil, auditedPerimeter)},
		{TargetID: otherMachineID, TargetName: "Pi", SourceIP: testSourceIP, Details: zoneChange(nil, auditedLab)},
		{TargetID: issuedToken.MachineID, TargetName: "Storage", SourceIP: "192.0.2.9", Details: zoneChange(auditedPerimeter, nil)},
	}
	if len(records) != 2+len(wantedEntries) {
		test.Fatalf("%d audit entries, want those of 2 registrations and %d changes: %+v", len(records), len(wantedEntries), records)
	}
	for recordIndex, want := range wantedEntries {
		want.ActorType, want.Action, want.TargetType, want.Result = audit.ActorAnonymous, "machine.changed", "machine", audit.ResultSuccess
		if got := records[2+recordIndex].Entry; !reflect.DeepEqual(got, want) {
			test.Errorf("entry %d is %+v, want %+v", recordIndex, got, want)
		}
	}
}

// AC-1: a zone that doesn't exist is invalid input, said before a conflict of
// the address and only once the other fields are right. Nothing is stored or
// audited then.
func TestAnUnknownZoneIsRefused(test *testing.T) {
	registry := newTestRegistry(test)
	registry.addZone(test, "dmzid", "DMZ")
	machineID := registry.mustRegister(test, "nas.example.com", 7475, "NAS").MachineID
	registry.mustRegister(test, "taken.example.com", 7475, "Taken")
	for name, testCase := range map[string]struct {
		address, displayName, zoneID string
		wantField                    Field
	}{
		"unknown":                    {"other.example.com", "Other", strings.Repeat("a", 26), FieldZoneID},
		"empty":                      {"other.example.com", "Other", "", FieldZoneID},
		"malformed":                  {"other.example.com", "Other", "' OR 1=1 --\x00", FieldZoneID},
		"a zone's name":              {"other.example.com", "Other", "DMZ", FieldZoneID},
		"unknown, and a conflict":    {"taken.example.com", "Other", "nozone", FieldZoneID},
		"unknown, and another field": {"other.example.com", "", "nozone", FieldDisplayName},
	} {
		changeError := registry.Change(context.Background(), machineID, Change{
			Address: &testCase.address, DisplayName: &testCase.displayName, Zone: &ZoneChange{ID: testCase.zoneID},
		}, testSourceIP)
		registrationWithoutColor := Registration{
			Address: testCase.address, Port: 7475, DisplayName: testCase.displayName, Platform: PlatformDocker, ZoneID: &testCase.zoneID,
		}
		registrationWithColor := registrationWithoutColor
		registrationWithColor.ChipColor = new(ChipColor("teal"))
		_, registerError := registry.Register(context.Background(), registrationWithoutColor, testSourceIP)
		_, coloredError := registry.Register(context.Background(), registrationWithColor, testSourceIP)
		for _, refusal := range []error{changeError, registerError, coloredError} {
			invalid, isInvalid := errors.AsType[*InvalidInputError](refusal)
			if !isInvalid || len(invalid.Fields) != 1 || invalid.Fields[0].Field != testCase.wantField {
				test.Errorf("%s: refused with %v, want only the field %s", name, refusal, testCase.wantField)
			}
		}
	}
	if listedMachines := registry.mustList(test); len(listedMachines) != 2 || listedMachines[0].Address != "nas.example.com" || listedMachines[0].DisplayName != "NAS" || listedMachines[0].Zone != nil {
		test.Errorf("after refused requests the machines are %+v, want the two as they were", listedMachines)
	}
	if records := registry.auditRecords(test); len(records) != 2 {
		test.Errorf("%d audit entries, want only those of the two registrations", len(records))
	}
}
