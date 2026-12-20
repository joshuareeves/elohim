package machines

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"slices"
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
	registry.mustRegister(test, "taken.example.com", 7475, "Taken")
	for name, testCase := range map[string]struct {
		change     Change
		wantFields []Field
	}{
		"empty name":        {Change{DisplayName: new(""), ChipColor: new(ChipColor("teal"))}, []Field{FieldDisplayName}},
		"name with control": {Change{DisplayName: new("NAS\u202e")}, []Field{FieldDisplayName}},
		"unknown color":     {Change{DisplayName: new("Other"), ChipColor: new(ChipColor("red"))}, []Field{FieldChipColor}},
		"unknown icon":      {Change{ChipColor: new(ChipColor("teal")), IconOverride: &IconChange{Icon: "toaster"}}, []Field{FieldIconOverride}},
		"malformed address": {Change{Address: new("nas_example"), DisplayName: new("Other")}, []Field{FieldAddress}},
		"multicast address": {Change{Address: new("224.0.0.1")}, []Field{FieldAddress}},
		"empty address":     {Change{Address: new("")}, []Field{FieldAddress}},
		"port 0":            {Change{Address: new("other.example"), Port: new(0)}, []Field{FieldPort}},
		"port too high":     {Change{Port: new(65536)}, []Field{FieldPort}},
		// The address is another machine's: what is invalid is said first.
		"invalid and taken": {Change{Address: new("taken.example.com"), DisplayName: new("")}, []Field{FieldDisplayName}},
		"empty icon":        {Change{IconOverride: &IconChange{}}, []Field{FieldIconOverride}},
		"everything": {
			Change{Address: new("-"), Port: new(-1), DisplayName: new(" "), ChipColor: new(ChipColor("")), IconOverride: &IconChange{Icon: "NAS"}},
			[]Field{FieldAddress, FieldPort, FieldDisplayName, FieldChipColor, FieldIconOverride},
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
	takenAddress := Change{Address: new("Taken.example.com"), DisplayName: new("Other")}
	if changeError := registry.Change(context.Background(), machineID, takenAddress, testSourceIP); !errors.Is(changeError, ErrAddressTaken) {
		test.Errorf("a change to another machine's address returned %v, want ErrAddressTaken", changeError)
	}
	rename := Change{Address: new("other.example.com"), DisplayName: new("Other")}
	for _, unknownID := range []string{strings.Repeat("a", 26), "", "nas"} {
		if changeError := registry.Change(context.Background(), unknownID, rename, testSourceIP); !errors.Is(changeError, ErrNotFound) {
			test.Errorf("Change of %q returned %v, want ErrNotFound", unknownID, changeError)
		}
	}
	if records := registry.auditRecords(test); len(records) != 2 {
		test.Errorf("%d audit entries, want only those of the two registrations", len(records))
	}
	if closeError := registry.auditDatabase.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	if changeError := registry.Change(context.Background(), machineID, rename, testSourceIP); changeError == nil {
		test.Error("a change that can't be audited succeeded")
	}
	if len(registry.dialer.wokenMachineIDs) != 2 {
		test.Errorf("the dialer was woken for %v, want only for the two registrations", registry.dialer.wokenMachineIDs)
	}
	if machine := registry.mustList(test)[0]; machine.Address != "nas.example.com" || machine.Port != 7475 || machine.DisplayName != "NAS" || machine.ChipColor != "aqua" || machine.IconOverride != "" {
		test.Errorf("after refused changes the machine is %+v, want it as it was", machine)
	}
}

// AC-2: an address and port are changed in stored form, under the rules of a
// registration. The dialer is woken for each change of them, once it's
// committed, and for nothing else; a machine's own address, also in another
// spelling, is neither a change nor a conflict.
func TestChangeOfTheAddressWakesTheDialer(test *testing.T) {
	registry := newTestRegistry(test)
	machineID := registry.mustRegister(test, "nas.example.com", 7475, "NAS").MachineID
	registry.mustRegister(test, "pi.example.com", 7475, "Pi")
	registry.dialer.wokenMachineIDs = nil
	var addressesAtWakes []string
	registry.dialer.onWake = func() {
		machine, getError := registry.Get(context.Background(), machineID, "")
		if getError != nil {
			test.Error(getError)
		}
		addressesAtWakes = append(addressesAtWakes, machine.Address)
	}
	wantAudit := make([]map[string]any, 0, 3)
	for _, step := range []struct {
		change      Change
		wantAddress string
		wantPort    int
		// wantAudit is nil for a change that changes nothing.
		wantAudit map[string]any
		wantWakes int
	}{
		{Change{Address: new("NAS.example.com"), Port: new(7475)}, "nas.example.com", 7475, nil, 0},
		{Change{Address: new("::ffff:192.0.2.10")}, "192.0.2.10", 7475, map[string]any{
			"address": map[string]any{"old": "nas.example.com", "new": "192.0.2.10"},
		}, 1},
		{Change{Address: new("192.0.2.10"), Port: new(7475), DisplayName: new("NAS")}, "192.0.2.10", 7475, nil, 1},
		{Change{DisplayName: new("Attic NAS")}, "192.0.2.10", 7475, map[string]any{
			"displayName": map[string]any{"old": "NAS", "new": "Attic NAS"},
		}, 1},
		// The other machine's address, at another port.
		{Change{Address: new("PI.example.com"), Port: new(65535)}, "pi.example.com", 65535, map[string]any{
			"address": map[string]any{"old": "192.0.2.10", "new": "pi.example.com"}, "port": map[string]any{"old": 7475.0, "new": 65535.0},
		}, 2},
	} {
		machine := registry.mustChange(test, machineID, step.change)
		if machine.Address != step.wantAddress || machine.Port != step.wantPort {
			test.Errorf("the machine is at %s port %d, want %s port %d", machine.Address, machine.Port, step.wantAddress, step.wantPort)
		}
		if wakes := len(registry.dialer.wokenMachineIDs); wakes != step.wantWakes {
			test.Errorf("at %s port %d the dialer has been woken %d times, want %d", step.wantAddress, step.wantPort, wakes, step.wantWakes)
		}
		if step.wantAudit != nil {
			wantAudit = append(wantAudit, step.wantAudit)
		}
	}
	for _, wokenID := range registry.dialer.wokenMachineIDs {
		if wokenID != machineID {
			test.Errorf("the dialer was woken for %s, want the changed machine %s", wokenID, machineID)
		}
	}
	if want := []string{"192.0.2.10", "pi.example.com"}; !slices.Equal(addressesAtWakes, want) {
		test.Errorf("at the wake-ups the stored addresses were %v, want the new ones %v", addressesAtWakes, want)
	}
	records := registry.auditRecords(test)[2:]
	gotAudit := make([]map[string]any, 0, len(records))
	for _, record := range records {
		gotAudit = append(gotAudit, record.Details)
	}
	if !reflect.DeepEqual(gotAudit, wantAudit) {
		test.Errorf("audited %v, want %v", gotAudit, wantAudit)
	}
}

// AC-2: what the dialer saw of a machine at another address than it has now
// counts for nothing, not even in the moment before the dialer notices the
// change: the machine is down, and no update of its agent can be requested.
func TestStatusAtAnotherAddressCountsForNothing(test *testing.T) {
	for name, dialedAt := range map[string]string{"another address": "192.0.2.11:7475", "another port": "192.0.2.10:7476"} {
		registry := newTestRegistry(test)
		machineID := registry.mustRegister(test, "192.0.2.10", 7475, "NAS").MachineID
		registry.presentCurrentCertificate(test, machineID)
		registry.reportVersion(test, machineID, "v0.1.0")
		for status, wantState := range map[ConnectionStatus]State{
			ConnectionUp: StateUp, ConnectionCertificateRejected: StateCertificateRejected, ConnectionIncompatible: StateIncompatible,
			ConnectionCertificateExpired: StateCertificateExpired,
		} {
			registry.dialer.connections[machineID] = status
			registry.dialer.dialedAt = nil
			if state := registry.mustList(test)[0].State; state != wantState {
				test.Errorf("%s at its own address the machine is %s, want %s", status, state, wantState)
			}
			registry.dialer.dialedAt = map[string]netip.AddrPort{machineID: netip.MustParseAddrPort(dialedAt)}
			if state := registry.mustList(test)[0].State; state != StateDown {
				test.Errorf("%s at %s the machine is %s, want down", status, name, state)
			}
		}
		registry.dialer.connections[machineID] = ConnectionUp
		requestError := registry.RequestUpdate(context.Background(), machineID, testOffer("0.3.0"), testSourceIP)
		if refused, isRefused := errors.AsType[*UpdateRefusedError](requestError); !isRefused || refused.Refusal != RefusalNotUp {
			test.Errorf("up at %s: the update's request returned %v, want it refused since the machine isn't up", name, requestError)
		}
	}
}
