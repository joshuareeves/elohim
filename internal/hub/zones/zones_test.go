package zones

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/machines"
)

// Tests for spec m1/settings-screens, AC-1.

const testSourceIP = "192.0.2.7"

// testCaller is whose requests these tests carry out.
var testCaller = audit.Caller{UserID: "mapleid", Username: "maple", SessionID: "maplesessionid", SourceIP: testSourceIP}

// sleepingDialer is a machines.Dialer for a registry that only registers.
type sleepingDialer struct{ machines.Dialer }

func (sleepingDialer) Wake(string) {}

// testRegistry is a registry over a migrated elohim.db and audit.db in a fresh
// directory, with the machines in it.
type testRegistry struct {
	*Registry
	machineRegistry *machines.Registry
	auditDatabase   *sql.DB
}

func newTestRegistry(test *testing.T) testRegistry {
	test.Helper()
	directory := test.TempDir()
	logger := slog.New(slog.DiscardHandler)
	mainDatabase := openDatabase(test, filepath.Join(directory, "elohim.db"))
	migrateError := database.MigrateMain(context.Background(), mainDatabase, database.MainMigrations(), "v0.1.0", filepath.Join(directory, "snapshots"), logger)
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	auditDatabase := openDatabase(test, filepath.Join(directory, "audit.db"))
	if migrateAuditError := database.MigrateAudit(context.Background(), auditDatabase, database.AuditMigrations(), logger); migrateAuditError != nil {
		test.Fatal(migrateAuditError)
	}
	auditLog := audit.New(auditDatabase)
	machineRegistry := machines.NewRegistry(mainDatabase, auditLog, time.Now, sleepingDialer{}, nil, logger)
	return testRegistry{
		Registry: NewRegistry(mainDatabase, auditLog, machineRegistry), machineRegistry: machineRegistry, auditDatabase: auditDatabase,
	}
}

func openDatabase(test *testing.T, path string) *sql.DB {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	// A test may have closed the pool itself; closing twice is harmless.
	test.Cleanup(func() { _ = pool.Close() })
	return pool
}

func (registry testRegistry) mustCreate(test *testing.T, name string, isExposed bool) Zone {
	test.Helper()
	zone, createError := registry.Create(context.Background(), Creation{Name: name, IsExposed: isExposed}, testCaller)
	if createError != nil {
		test.Fatalf("Create(%q): %v", name, createError)
	}
	return zone
}

func (registry testRegistry) mustChange(test *testing.T, zoneID string, change Change) Zone {
	test.Helper()
	zone, changeError := registry.Change(context.Background(), zoneID, change, testCaller)
	if changeError != nil {
		test.Fatal(changeError)
	}
	return zone
}

// mustRegister registers a machine in the zone and returns its ID.
func (registry testRegistry) mustRegister(test *testing.T, name, zoneID string) string {
	test.Helper()
	issued, registerError := registry.machineRegistry.Register(context.Background(), machines.Registration{
		Address: name, Port: 7475, DisplayName: name, Platform: machines.PlatformLinux, ZoneID: &zoneID,
	}, testCaller)
	if registerError != nil {
		test.Fatal(registerError)
	}
	return issued.MachineID
}

func (registry testRegistry) mustList(test *testing.T) []Zone {
	test.Helper()
	listed, listError := registry.List(context.Background())
	if listError != nil {
		test.Fatal(listError)
	}
	return listed
}

func (registry testRegistry) auditRecords(test *testing.T) []audit.Record {
	test.Helper()
	records, readError := registry.auditLog.Read(context.Background(), 0, 100)
	if readError != nil {
		test.Fatal(readError)
	}
	return records
}

// AC-1: a name is unique without regard to case, also of letters that SQLite
// doesn't fold, and is stored as it was typed. A zone may change the case of its
// own name. Two Unicode spellings of one name are different ones.
func TestNamesAreUniqueWithoutRegardToCase(test *testing.T) {
	registry := newTestRegistry(test)
	officeZone := registry.mustCreate(test, "BÜRO dmz", false)
	labZone := registry.mustCreate(test, "Lab", false)
	for _, takenName := range []string{"BÜRO dmz", "büro DMZ", "Büro Dmz"} {
		if _, createError := registry.Create(context.Background(), Creation{Name: takenName}, testCaller); !errors.Is(createError, ErrNameTaken) {
			test.Errorf("creating %q beside %q returned %v, want ErrNameTaken", takenName, officeZone.Name, createError)
		}
		change := Change{Name: &takenName, IsExposed: new(true)}
		if _, changeError := registry.Change(context.Background(), labZone.ID, change, testCaller); !errors.Is(changeError, ErrNameTaken) {
			test.Errorf("renaming Lab to %q returned %v, want ErrNameTaken", takenName, changeError)
		}
	}
	if listedZones := registry.mustList(test); !slices.Equal(listedZones, []Zone{officeZone, labZone}) {
		test.Errorf("after refused requests the zones are %+v, want %+v", listedZones, []Zone{officeZone, labZone})
	}

	renamedZone := registry.mustChange(test, officeZone.ID, Change{Name: new("Büro DMZ")})
	if storedZone := registry.mustList(test)[0]; renamedZone.Name != "Büro DMZ" || storedZone != renamedZone {
		test.Errorf("after a change of case the zone is %+v and stored as %+v, want Büro DMZ", renamedZone, storedZone)
	}
	registry.mustCreate(test, "Bu\u0308ro DMZ", false)
	// The key moved with the name: the old one is free, the new one is taken.
	registry.mustChange(test, labZone.ID, Change{Name: new("Attic")})
	registry.mustCreate(test, "LAB", false)
	if _, createError := registry.Create(context.Background(), Creation{Name: "attic"}, testCaller); !errors.Is(createError, ErrNameTaken) {
		test.Errorf("creating attic beside Attic returned %v, want ErrNameTaken", createError)
	}
}

// AC-1: the list is ordered by name without regard to case, also of letters
// that SQLite doesn't fold, and is never nil.
func TestZonesAreListedByName(test *testing.T) {
	registry := newTestRegistry(test)
	if listed := registry.mustList(test); listed == nil || len(listed) != 0 {
		test.Errorf("without zones the list is %#v, want it empty and not nil", listed)
	}
	for _, name := range []string{"office", "Éb", "lab", "DMZ", "éa", "Attic"} {
		registry.mustCreate(test, name, false)
	}
	listed := registry.mustList(test)
	names := make([]string, 0, len(listed))
	for _, zone := range listed {
		names = append(names, zone.Name)
	}
	if want := []string{"Attic", "DMZ", "lab", "office", "éa", "Éb"}; !slices.Equal(names, want) {
		test.Errorf("the zones are listed as %q, want %q", names, want)
	}
}

// AC-1: a zone's name follows the rules of a machine's display name.
func TestNamesFollowTheRulesOfDisplayNames(test *testing.T) {
	registry := newTestRegistry(test)
	zone := registry.mustCreate(test, strings.Repeat("ü", 64), false)
	for _, invalidName := range []string{"", " DMZ", "DMZ\u00a0", "DMZ\u202e", "D\nMZ", "DMZ\ufffd", "DMZ\xff", strings.Repeat("ü", 65)} {
		wantDetail := machines.CheckDisplayName(invalidName)
		_, createError := registry.Create(context.Background(), Creation{Name: invalidName}, testCaller)
		_, changeError := registry.Change(context.Background(), zone.ID, Change{Name: &invalidName}, testCaller)
		// What is invalid is said before that there is no such zone.
		_, unknownError := registry.Change(context.Background(), "nozone", Change{Name: &invalidName}, testCaller)
		for _, refusal := range []error{createError, changeError, unknownError} {
			invalid, isInvalid := errors.AsType[*InvalidNameError](refusal)
			if !isInvalid || invalid.Detail == "" || invalid.Detail != wantDetail {
				test.Errorf("%q: refused with %v, want an *InvalidNameError saying %q", invalidName, refusal, wantDetail)
			}
		}
	}
	if listed := registry.mustList(test); !slices.Equal(listed, []Zone{zone}) || len(registry.auditRecords(test)) != 1 {
		test.Errorf("after refused names the zones are %+v, want only %+v, and one audit entry", listed, zone)
	}
}

// AC-1: creating, changing and deleting a zone are audited with the zone as the
// target under the name it had, a change with the old and new value of what
// changed. Deleting also writes the change of each machine that was in it, and
// renaming writes nothing for them. What changes nothing has no entry.
func TestZonesAreAudited(test *testing.T) {
	registry := newTestRegistry(test)
	zone := registry.mustCreate(test, "DMZ", true)
	otherZone := registry.mustCreate(test, "Lab", false)
	webMachineID, mailMachineID := registry.mustRegister(test, "web.example", zone.ID), registry.mustRegister(test, "mail.example", zone.ID)
	registry.mustRegister(test, "nas.example", otherZone.ID)
	const setupEntryCount = 5

	registry.mustChange(test, zone.ID, Change{Name: new("Perimeter")})
	registry.mustChange(test, zone.ID, Change{Name: new("perimeter"), IsExposed: new(false)})
	for _, nothingNew := range []Change{{}, {Name: new("perimeter")}, {IsExposed: new(false)}, {Name: new("perimeter"), IsExposed: new(false)}} {
		if unchangedZone := registry.mustChange(test, zone.ID, nothingNew); unchangedZone != (Zone{ID: zone.ID, Name: "perimeter", MachineCount: 2}) {
			test.Errorf("after a change to nothing new the zone is %+v", unchangedZone)
		}
	}
	if deleteError := registry.Delete(context.Background(), zone.ID, testCaller); deleteError != nil {
		test.Fatal(deleteError)
	}
	if deleteError := registry.Delete(context.Background(), zone.ID, testCaller); !errors.Is(deleteError, ErrNotFound) {
		test.Errorf("deleting it again returned %v, want ErrNotFound", deleteError)
	}

	oldAndNew := func(oldValue, newValue any) map[string]any { return map[string]any{"old": oldValue, "new": newValue} }
	wantZoneEntry := func(action, targetID, targetName string, details map[string]any) audit.Entry {
		return audit.Entry{
			Action: action, TargetType: "zone", TargetID: targetID, TargetName: targetName,
			Result: audit.ResultSuccess, Details: details,
		}.By(testCaller)
	}
	wantMachineEntry := func(machineID, name string) audit.Entry {
		entry := wantZoneEntry("machine.changed", machineID, name, map[string]any{
			"zone": oldAndNew(map[string]any{"id": zone.ID, "name": "perimeter"}, nil),
		})
		entry.TargetType = "machine"
		return entry
	}
	records := registry.auditRecords(test)
	gotEntries := make([]audit.Entry, 0, len(records))
	for _, record := range records {
		gotEntries = append(gotEntries, record.Entry)
	}
	wantCreationEntries := []audit.Entry{
		wantZoneEntry("zone.created", zone.ID, "DMZ", map[string]any{"exposed": true}),
		wantZoneEntry("zone.created", otherZone.ID, "Lab", map[string]any{"exposed": false}),
	}
	wantLaterEntries := []audit.Entry{
		wantZoneEntry("zone.changed", zone.ID, "DMZ", map[string]any{"name": oldAndNew("DMZ", "Perimeter")}),
		wantZoneEntry("zone.changed", zone.ID, "Perimeter", map[string]any{"name": oldAndNew("Perimeter", "perimeter"), "exposed": oldAndNew(true, false)}),
		wantMachineEntry(webMachineID, "web.example"),
		wantMachineEntry(mailMachineID, "mail.example"),
		wantZoneEntry("zone.deleted", zone.ID, "perimeter", map[string]any{"exposed": false}),
	}
	if len(gotEntries) != setupEntryCount+len(wantLaterEntries) {
		test.Fatalf("%d audit entries, want %d: %+v", len(gotEntries), setupEntryCount+len(wantLaterEntries), gotEntries)
	}
	if !reflect.DeepEqual(gotEntries[:2], wantCreationEntries) {
		test.Errorf("the creations were audited as %+v, want %+v", gotEntries[:2], wantCreationEntries)
	}
	if !reflect.DeepEqual(gotEntries[setupEntryCount:], wantLaterEntries) {
		test.Errorf("audited %+v, want %+v", gotEntries[setupEntryCount:], wantLaterEntries)
	}
}

// AC-1: a change that can't be audited isn't made, and deleting a zone and
// taking its machines out are one change: either both happen or neither.
func TestUnauditedChangesArentMade(test *testing.T) {
	registry := newTestRegistry(test)
	zone := registry.mustCreate(test, "DMZ", true)
	registry.mustRegister(test, "web.example", zone.ID)
	// The entries of machines still work, and those of zones don't, so that a
	// delete fails after it took the machine out.
	_, triggerError := registry.auditDatabase.ExecContext(context.Background(), `
		CREATE TRIGGER refuse_zones BEFORE INSERT ON audit_entries WHEN NEW.target_type = 'zone'
		BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`)
	if triggerError != nil {
		test.Fatal(triggerError)
	}
	checkRefusals := func(when string) {
		test.Helper()
		_, createError := registry.Create(context.Background(), Creation{Name: "Lab"}, testCaller)
		_, changeError := registry.Change(context.Background(), zone.ID, Change{Name: new("Lab")}, testCaller)
		deleteError := registry.Delete(context.Background(), zone.ID, testCaller)
		if createError == nil || changeError == nil || deleteError == nil {
			test.Errorf("%s: creating returned %v, changing %v and deleting %v, want an error of each", when, createError, changeError, deleteError)
		}
		want := []Zone{{ID: zone.ID, Name: "DMZ", IsExposed: true, MachineCount: 1}}
		if listed := registry.mustList(test); !slices.Equal(listed, want) {
			test.Errorf("%s: the zones are %+v, want %+v as before", when, listed, want)
		}
	}
	checkRefusals("without entries of zones")
	if closeError := registry.auditDatabase.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	checkRefusals("without any entries")
}
