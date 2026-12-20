package machines

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"elohim/internal/hub/audit"
)

// Tests for spec m1/host-screens; AC numbers refer to it.

// mustChange makes change and returns the machine after it.
func (registry testRegistry) mustChange(test *testing.T, machineID string, change Change) Machine {
	test.Helper()
	if changeError := registry.Change(context.Background(), machineID, change, testSourceIP); changeError != nil {
		test.Fatal(changeError)
	}
	machine, getError := registry.Get(context.Background(), machineID, "")
	if getError != nil {
		test.Fatal(getError)
	}
	return machine
}

// AC-2: a change changes what it names and leaves the rest, and one audit
// entry has every field that changed with its old and new value. One that
// changes nothing has none.
func TestChangeIsStoredAndAudited(test *testing.T) {
	registry := newTestRegistry(test)
	machineID := registry.mustRegister(test, "nas.example.com", 7475, "NAS").MachineID
	registry.mustRegister(test, "pi.example.com", 7475, "Pi")
	registry.reportVersion(test, machineID, "v0.1.0")

	before, getError := registry.Get(context.Background(), machineID, "")
	if getError != nil {
		test.Fatal(getError)
	}
	changed := registry.mustChange(test, machineID, Change{
		DisplayName: new("Büro NAS"), ChipColor: new(ChipColor("teal")), IconOverride: &IconChange{Icon: IconNAS},
	})
	want := before
	want.DisplayName, want.ChipColor, want.Icon, want.IconOverride = "Büro NAS", "teal", IconNAS, IconNAS
	if !reflect.DeepEqual(changed, want) {
		test.Errorf("after the change the machine is %+v, want %+v", changed, want)
	}
	if other := registry.mustList(test)[1]; other.DisplayName != "Pi" || other.ChipColor != "violet" || other.IconOverride != "" {
		test.Errorf("the change reached another machine: %+v", other)
	}

	renamed := registry.mustChange(test, machineID, Change{DisplayName: new("Attic NAS"), ChipColor: new(ChipColor("teal"))})
	if renamed.DisplayName != "Attic NAS" || renamed.ChipColor != "teal" || renamed.IconOverride != IconNAS {
		test.Errorf("after a rename the machine is %+v, want only its name changed", renamed)
	}
	if cleared := registry.mustChange(test, machineID, Change{IconOverride: &IconChange{ClearsOverride: true}}); cleared.IconOverride != "" ||
		cleared.Icon != IconLinuxServer || cleared.DisplayName != "Attic NAS" {
		test.Errorf("without its override the machine is %+v, want the guessed icon", cleared)
	}
	for _, nothingNew := range []Change{
		{}, {DisplayName: new("Attic NAS"), ChipColor: new(ChipColor("teal")), IconOverride: &IconChange{ClearsOverride: true}},
	} {
		registry.mustChange(test, machineID, nothingNew)
	}

	records := registry.auditRecords(test)[2:]
	wanted := []struct {
		name    string
		details map[string]any
	}{
		{"NAS", map[string]any{
			"displayName": map[string]any{"old": "NAS", "new": "Büro NAS"}, "chipColor": map[string]any{"old": "aqua", "new": "teal"},
			"iconOverride": map[string]any{"old": nil, "new": "nas"},
		}},
		{"Büro NAS", map[string]any{"displayName": map[string]any{"old": "Büro NAS", "new": "Attic NAS"}}},
		{"Attic NAS", map[string]any{"iconOverride": map[string]any{"old": "nas", "new": nil}}},
	}
	if len(records) != len(wanted) {
		test.Fatalf("%d audit entries for the changes, want %d: %+v", len(records), len(wanted), records)
	}
	for recordIndex, want := range wanted {
		wantEntry := audit.Entry{
			ActorType: audit.ActorAnonymous, Action: "machine.changed", TargetType: "machine", TargetID: machineID, TargetName: want.name,
			Result: audit.ResultSuccess, SourceIP: testSourceIP, Details: want.details,
		}
		if got := records[recordIndex].Entry; !reflect.DeepEqual(got, wantEntry) {
			test.Errorf("entry %d is %+v, want %+v", recordIndex, got, wantEntry)
		}
	}
}

// AC-2: a change with an invalid value, of a machine that doesn't exist, or
// that can't be audited, changes nothing.
func TestRefusedChangesChangeNothing(test *testing.T) {
	registry := newTestRegistry(test)
	machineID := registry.mustRegister(test, "nas.example.com", 7475, "NAS").MachineID
	for name, testCase := range map[string]struct {
		change     Change
		wantFields []Field
	}{
		"empty name":        {Change{DisplayName: new(""), ChipColor: new(ChipColor("teal"))}, []Field{FieldDisplayName}},
		"name with control": {Change{DisplayName: new("NAS\u202e")}, []Field{FieldDisplayName}},
		"unknown color":     {Change{DisplayName: new("Other"), ChipColor: new(ChipColor("red"))}, []Field{FieldChipColor}},
		"unknown icon":      {Change{ChipColor: new(ChipColor("teal")), IconOverride: &IconChange{Icon: "toaster"}}, []Field{FieldIconOverride}},
		"empty icon":        {Change{IconOverride: &IconChange{}}, []Field{FieldIconOverride}},
		"everything": {
			Change{DisplayName: new(" "), ChipColor: new(ChipColor("")), IconOverride: &IconChange{Icon: "NAS"}},
			[]Field{FieldDisplayName, FieldChipColor, FieldIconOverride},
		},
	} {
		changeError := registry.Change(context.Background(), machineID, testCase.change, testSourceIP)
		invalid, isInvalid := errors.AsType[*InvalidInputError](changeError)
		if !isInvalid {
			test.Errorf("%s: Change returned %v, want an *InvalidInputError", name, changeError)
			continue
		}
		gotFields := make([]Field, 0, len(invalid.Fields))
		for _, field := range invalid.Fields {
			gotFields = append(gotFields, field.Field)
		}
		if !equalFields(gotFields, testCase.wantFields) {
			test.Errorf("%s: invalid fields %v, want %v", name, gotFields, testCase.wantFields)
		}
	}
	rename := Change{DisplayName: new("Other")}
	for _, unknownID := range []string{strings.Repeat("a", 26), "", "nas"} {
		if changeError := registry.Change(context.Background(), unknownID, rename, testSourceIP); !errors.Is(changeError, ErrNotFound) {
			test.Errorf("Change of %q returned %v, want ErrNotFound", unknownID, changeError)
		}
	}
	if records := registry.auditRecords(test); len(records) != 1 {
		test.Errorf("%d audit entries, want only the registration's", len(records))
	}
	if closeError := registry.auditDatabase.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	if changeError := registry.Change(context.Background(), machineID, rename, testSourceIP); changeError == nil {
		test.Error("a change that can't be audited succeeded")
	}
	if machine := registry.mustList(test)[0]; machine.DisplayName != "NAS" || machine.ChipColor != "aqua" || machine.IconOverride != "" {
		test.Errorf("after refused changes the machine is %+v, want it as it was", machine)
	}
}
