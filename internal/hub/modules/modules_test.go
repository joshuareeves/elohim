package modules

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"elohim/extensions/agent/diagnostics"
	"elohim/internal/hub/agents"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/screens"
	"elohim/internal/hub/settings"
	"elohim/sdk"
	"elohim/sdk/schema"
)

// Tests for spec m1/module-sdk, task f; AC numbers refer to it, and "settled"
// to its Decision "Settled before building tasks e and f", unless they name
// m1/settings-screens.

// testCaller is whose requests these tests carry out.
var testCaller = audit.Caller{UserID: "mapleid", Username: "maple", SessionID: "maplesessionid", SourceIP: "192.0.2.7"}

const (
	// firstMachineID and secondMachineID are registered on every test registry.
	firstMachineID  = "aaaaaaaaaaaaaaaaaaaaaaaaaa"
	secondMachineID = "bbbbbbbbbbbbbbbbbbbbbbbbbb"
	// moduleText is the title of a fake module, and why it's available.
	moduleText = "text of the module"
)

// testRegistry is a registry over a migrated elohim.db and audit.db in a fresh
// directory, with a dialer that connects to nothing.
type testRegistry struct {
	*Registry
	dialer        *fakeDialer
	auditDatabase *sql.DB
	logs          *strings.Builder
}

// fakeDialer has the connections, reports and answers that a test gives it.
type fakeDialer struct {
	connections map[string]machines.Connection
	reports     map[string]agents.ModuleReport
	// sent are the machines SendModules was called for, in order.
	sent []string
	// run answers RunCapability, which counts its calls in runCount.
	run      func(ctx context.Context, input json.RawMessage) (agents.CapabilityResult, error)
	runCount int
	events   []agents.ModuleEvent
}

func (dialer *fakeDialer) Connections() map[string]machines.Connection { return dialer.connections }

func (dialer *fakeDialer) ModuleReport(machineID string) (agents.ModuleReport, bool) {
	report, isFound := dialer.reports[machineID]
	return report, isFound
}

func (dialer *fakeDialer) SendModules(machineID string) { dialer.sent = append(dialer.sent, machineID) }

func (dialer *fakeDialer) RunCapability(ctx context.Context, _, _, _ string, input json.RawMessage) (agents.CapabilityResult, error) {
	dialer.runCount++
	return dialer.run(ctx, input)
}

func (dialer *fakeDialer) ModuleEvents(string) ([]agents.ModuleEvent, uint64) {
	return dialer.events, 0
}

func newTestRegistry(test *testing.T) testRegistry {
	test.Helper()
	testContext := context.Background()
	directory := test.TempDir()
	mainDatabase := openDatabase(test, filepath.Join(directory, "elohim.db"))
	migrateError := database.MigrateMain(testContext, mainDatabase, database.MainMigrations(), "v0.1.0", filepath.Join(directory, "snapshots"), slog.New(slog.DiscardHandler))
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	auditDatabase := openDatabase(test, filepath.Join(directory, "audit.db"))
	if migrateAuditError := database.MigrateAudit(testContext, auditDatabase, database.AuditMigrations(), slog.New(slog.DiscardHandler)); migrateAuditError != nil {
		test.Fatal(migrateAuditError)
	}
	for port, machineID := range []string{firstMachineID, secondMachineID} {
		_, insertError := mainDatabase.ExecContext(testContext,
			"INSERT INTO machines (id, display_name, address, port, token_hash, token_expires_at) VALUES (?, ?, 'host.example', ?, x'00', 0)",
			machineID, fmt.Sprintf("Host %c", machineID[0]), port+1)
		if insertError != nil {
			test.Fatal(insertError)
		}
	}
	dialer := &fakeDialer{connections: map[string]machines.Connection{}, reports: map[string]agents.ModuleReport{}}
	logs := &strings.Builder{}
	return testRegistry{
		Registry: NewRegistry(mainDatabase, audit.New(auditDatabase), dialer, slog.New(slog.NewJSONHandler(logs, nil))),
		dialer:   dialer, auditDatabase: auditDatabase, logs: logs,
	}
}

func openDatabase(test *testing.T, path string) *sql.DB {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := pool.Close(); closeError != nil {
			test.Errorf("closing %s: %v", path, closeError)
		}
	})
	return pool
}

// noteSchema is a config schema with one field, a string of at most 5
// characters.
const noteSchema = `{"type":"object","additionalProperties":false,"properties":{"note":{"type":"string","maxLength":5}}}`

// fakeModule returns a module as an agent's report has it, available, with this
// config schema, a read-only capability look and one that isn't, act.
func fakeModule(test *testing.T, moduleID, configSchema string) agents.ReportedModule {
	test.Helper()
	anyObject := json.RawMessage(`{"type":"object"}`)
	contract, checkError := schema.CheckDescription(sdk.Description{
		ID: moduleID, Title: moduleText, Version: "1", ConfigSchema: json.RawMessage(configSchema),
		Capabilities: []sdk.Capability{
			{Name: "look", InputSchema: anyObject, OutputSchema: anyObject, ReadOnly: true},
			{Name: "act", InputSchema: anyObject, OutputSchema: anyObject},
		},
	})
	if checkError != nil {
		test.Fatal(checkError)
	}
	return agents.ReportedModule{
		ID: moduleID, Title: moduleText, Version: "1", ConfigSchema: json.RawMessage(configSchema),
		Available: true, AvailabilityReason: moduleText, Contract: contract,
	}
}

// connect has the machine up, with an agent that reports these modules now.
func (registry testRegistry) connect(machineID string, reported ...agents.ReportedModule) {
	registry.dialer.connections[machineID] = machines.Connection{Status: machines.ConnectionUp}
	registry.dialer.reports[machineID] = agents.ModuleReport{Modules: reported}
}

// changeReport changes the machine's report.
func (registry testRegistry) changeReport(machineID string, change func(report *agents.ModuleReport)) {
	report := registry.dialer.reports[machineID]
	change(&report)
	registry.dialer.reports[machineID] = report
}

func (registry testRegistry) setDeveloperMode(test *testing.T, isDeveloperMode bool) {
	test.Helper()
	store := settings.NewStore(registry.mainDatabase, registry.auditLog, settings.Addresses{}, nil)
	if _, updateError := store.Update(context.Background(), settings.Update{DeveloperMode: &isDeveloperMode}, registry.Registry, testCaller); updateError != nil {
		test.Fatal(updateError)
	}
}

func (registry testRegistry) save(machineID, moduleID string, isEnabled bool, config string) (Module, error) {
	change := Change{IsEnabled: &isEnabled}
	if config != "" {
		change.Config = json.RawMessage(config)
	}
	return registry.Save(context.Background(), machineID, moduleID, change, testCaller)
}

func (registry testRegistry) mustSave(test *testing.T, machineID, moduleID string, isEnabled bool, config string) Module {
	test.Helper()
	saved, saveError := registry.save(machineID, moduleID, isEnabled, config)
	if saveError != nil {
		test.Fatal(saveError)
	}
	return saved
}

func (registry testRegistry) mustList(test *testing.T, machineID string) []Module {
	test.Helper()
	listed, listError := registry.List(context.Background(), machineID)
	if listError != nil {
		test.Fatal(listError)
	}
	return listed
}

// settingsToSend returns what the dialer would send the machine's agent now, as
// "id revision config" each.
func (registry testRegistry) settingsToSend(test *testing.T, machineID string) []string {
	test.Helper()
	enabled, readError := NewSettingsSource(registry.mainDatabase).ModuleSettings(context.Background(), machineID, registry.dialer.reports[machineID])
	if readError != nil {
		test.Fatal(readError)
	}
	texts := make([]string, 0, len(enabled))
	for _, setting := range enabled {
		texts = append(texts, fmt.Sprintf("%s %d %s", setting.ID, setting.Revision, setting.Config))
	}
	return texts
}

// audited returns the audit log from the entry after skipped on, as
// "action machine-name result details" each, checking what every entry has.
func (registry testRegistry) audited(test *testing.T, skipped int) []string {
	test.Helper()
	records, readError := registry.auditLog.Read(context.Background(), 0, audit.MaxPageSize)
	if readError != nil {
		test.Fatal(readError)
	}
	texts := make([]string, 0, len(records))
	for _, record := range records {
		if record.ActorType != audit.ActorUser || record.ActorID != testCaller.UserID || record.ActorName != testCaller.Username ||
			record.SessionID != testCaller.SessionID || record.SourceIP != testCaller.SourceIP {
			test.Errorf("audit entry %+v, want it by %+v", record, testCaller)
		}
		if strings.HasPrefix(record.Action, "module.") && (record.TargetType != "machine" || record.TargetName != fmt.Sprintf("Host %c", record.TargetID[0])) {
			test.Errorf("audit entry %+v, want the machine as its target, by ID and name", record)
		}
		details, encodeError := json.Marshal(record.Details)
		if encodeError != nil {
			test.Fatal(encodeError)
		}
		texts = append(texts, fmt.Sprintf("%s %s %s %s", record.Action, record.TargetName, record.Result, details))
	}
	return texts[skipped:]
}

func checkEqual(test *testing.T, what string, got, want []string) {
	test.Helper()
	if !slices.Equal(got, want) {
		test.Errorf("%s:\n%s\nwant:\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// AC-8: the list has every module the agent reports, with its availability and
// what the hub has set for it, and is empty, not nil, before there is a report.
func TestListHasWhatIsReportedAndWhatIsSet(test *testing.T) {
	registry := newTestRegistry(test)
	if listed := registry.mustList(test, firstMachineID); listed == nil || len(listed) != 0 {
		test.Errorf("listed %+v without a report, want an empty list", listed)
	}
	unavailable := fakeModule(test, "absent", noteSchema)
	unavailable.Available = false
	registry.connect(firstMachineID, unavailable, fakeModule(test, "docker", noteSchema))
	registry.mustSave(test, firstMachineID, "docker", true, `{"note":"hi"}`)

	listed := registry.mustList(test, firstMachineID)
	want := []Module{
		{
			ID: "absent", Title: moduleText, Version: "1", ConfigSchema: json.RawMessage(noteSchema), AvailabilityReason: moduleText,
			Config: json.RawMessage(`{}`), State: StateDisabled,
		},
		{
			ID: "docker", Title: moduleText, Version: "1", ConfigSchema: json.RawMessage(noteSchema), AvailabilityReason: moduleText,
			IsAvailable: true, IsEnabled: true, Config: json.RawMessage(`{"note":"hi"}`), State: StatePending,
		},
	}
	if !reflect.DeepEqual(listed, want) {
		test.Errorf("listed %+v, want %+v", listed, want)
	}
	if other := registry.mustList(test, secondMachineID); len(other) != 0 {
		test.Errorf("the other machine has %+v, want nothing of the first one's", other)
	}
}

// declarationProblem is what a fake report says is wrong with a module's panels.
const declarationProblem = "text of the validator"

// Settled: the states in the API, each decided from what is stored and what the
// agent reports.
func TestStates(test *testing.T) {
	running := func(revision uint64) []agents.ModuleStatus {
		return []agents.ModuleStatus{{ID: "docker", State: agents.ModuleStateRunning, Revision: revision}}
	}
	cases := map[string]struct {
		change     func(report *agents.ModuleReport)
		isDisabled bool
		wantState  State
		wantReason StateReason
	}{
		"disabled, though the agent still runs it": {
			change: func(report *agents.ModuleReport) { report.Statuses = running(1) }, isDisabled: true, wantState: StateDisabled,
		},
		"no status yet": {change: func(*agents.ModuleReport) {}, wantState: StatePending},
		"running with older settings": {
			change: func(report *agents.ModuleReport) { report.Statuses = running(7) }, wantState: StatePending,
		},
		"being configured": {
			change: func(report *agents.ModuleReport) {
				report.Statuses = []agents.ModuleStatus{{ID: "docker", State: agents.ModuleStateConfiguring, Revision: 1}}
			}, wantState: StatePending,
		},
		"running": {change: func(report *agents.ModuleReport) { report.Statuses = running(1) }, wantState: StateRunning},
		"failed on the agent": {
			change: func(report *agents.ModuleReport) {
				report.Statuses = []agents.ModuleStatus{{ID: "docker", State: agents.ModuleStateFailed, Failure: agents.ModuleFailureTimedOut, Revision: 1}}
			}, wantState: StateFailed, wantReason: "timedOut",
		},
		"not reported any more": {
			change: func(report *agents.ModuleReport) { report.Modules, report.Statuses = nil, running(1) }, wantState: StateUnavailable,
		},
		"a description the hub refused": {
			change: func(report *agents.ModuleReport) {
				report.Modules = nil
				report.Refused = []agents.RefusedModule{{ID: "docker", Reason: agents.ModuleRefusalDescriptionInvalid}}
			}, wantState: StateUnavailable, wantReason: StateReasonDescribeInvalid,
		},
		"a description the agent refused": {
			change: func(report *agents.ModuleReport) {
				report.Modules = nil
				report.Statuses = []agents.ModuleStatus{{ID: "docker", State: agents.ModuleStateFailed, Failure: agents.ModuleFailureDescribeInvalid}}
			}, wantState: StateUnavailable, wantReason: StateReasonDescribeInvalid,
		},
		"a refused description of a disabled module": {
			change: func(report *agents.ModuleReport) {
				report.Modules = nil
				report.Refused = []agents.RefusedModule{{ID: "docker", Reason: agents.ModuleRefusalDescriptionInvalid}}
			}, isDisabled: true, wantState: StateDisabled, wantReason: StateReasonDescribeInvalid,
		},
		"a stored config that no longer fits": {
			change: func(report *agents.ModuleReport) {
				report.Modules = []agents.ReportedModule{fakeModule(test, "docker", `{"type":"object","additionalProperties":false}`)}
				report.Statuses = running(1)
			}, wantState: StateFailed, wantReason: StateReasonConfigInvalid,
		},
		"not available any more, but running": {
			change: func(report *agents.ModuleReport) {
				report.Modules[0].Available = false
				report.Statuses = running(1)
			}, wantState: StateRunning,
		},
		// m1/settings-screens AC-2, settled: an invalid declaration stops
		// nothing, and is the reason only where there is no other.
		"an invalid declaration, not confirmed yet": {
			change:    func(report *agents.ModuleReport) { report.Modules[0].DeclarationProblem = declarationProblem },
			wantState: StatePending, wantReason: StateReasonDeclarationInvalid,
		},
		"an invalid declaration, running": {
			change: func(report *agents.ModuleReport) {
				report.Modules[0].DeclarationProblem = declarationProblem
				report.Statuses = running(1)
			}, wantState: StateRunning, wantReason: StateReasonDeclarationInvalid,
		},
		"an invalid declaration of a disabled module": {
			change:     func(report *agents.ModuleReport) { report.Modules[0].DeclarationProblem = declarationProblem },
			isDisabled: true, wantState: StateDisabled,
		},
		"an invalid declaration of a module that failed": {
			change: func(report *agents.ModuleReport) {
				report.Modules[0].DeclarationProblem = declarationProblem
				report.Statuses = []agents.ModuleStatus{{ID: "docker", State: agents.ModuleStateFailed, Failure: agents.ModuleFailureCrashed, Revision: 1}}
			}, wantState: StateFailed, wantReason: "crashed",
		},
		"an invalid declaration beside a config that no longer fits": {
			change: func(report *agents.ModuleReport) {
				report.Modules = []agents.ReportedModule{fakeModule(test, "docker", `{"type":"object","additionalProperties":false}`)}
				report.Modules[0].DeclarationProblem = declarationProblem
			}, wantState: StateFailed, wantReason: StateReasonConfigInvalid,
		},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			registry := newTestRegistry(test)
			registry.connect(firstMachineID, fakeModule(test, "docker", noteSchema))
			if !testCase.isDisabled {
				registry.mustSave(test, firstMachineID, "docker", true, `{"note":"hi"}`)
			}
			registry.changeReport(firstMachineID, testCase.change)
			listed := registry.mustList(test, firstMachineID)
			if len(listed) != 1 || listed[0].State != testCase.wantState || listed[0].StateReason != testCase.wantReason || listed[0].IsStale {
				test.Fatalf("listed %+v, want docker %s with the reason %q, not stale", listed, testCase.wantState, testCase.wantReason)
			}
			wantProblem := ""
			if testCase.wantReason == StateReasonDeclarationInvalid {
				wantProblem = declarationProblem
			}
			if listed[0].DeclarationProblem != wantProblem {
				test.Errorf("the declaration's problem is %q, want %q", listed[0].DeclarationProblem, wantProblem)
			}
			registry.changeReport(firstMachineID, func(report *agents.ModuleReport) { report.Stale = true })
			if stale := registry.mustList(test, firstMachineID)[0]; !stale.IsStale || stale.State != testCase.wantState {
				test.Errorf("after a disconnect %+v, want it stale and otherwise as before", stale)
			}
		})
	}
}

// AC-8: a save is stored, audited without the config, and sent to the machine's
// agent, which gets the new revision with it.
func TestSaveStoresAuditsAndSends(test *testing.T) {
	registry := newTestRegistry(test)
	registry.connect(firstMachineID, fakeModule(test, "docker", noteSchema))
	registry.connect(secondMachineID, fakeModule(test, "docker", noteSchema))

	saved := registry.mustSave(test, firstMachineID, "docker", true, `{"note":"hi"}`)
	if !saved.IsEnabled || string(saved.Config) != `{"note":"hi"}` || saved.State != StatePending {
		test.Errorf("saved %+v, want it enabled and pending", saved)
	}
	checkEqual(test, "sent", registry.settingsToSend(test, firstMachineID), []string{`docker 1 {"note":"hi"}`})

	// Without a config the stored one stays.
	registry.mustSave(test, firstMachineID, "docker", false, "")
	checkEqual(test, "sent once disabled", registry.settingsToSend(test, firstMachineID), nil)
	registry.mustSave(test, firstMachineID, "docker", true, "")
	registry.mustSave(test, firstMachineID, "docker", true, `{"note":"ho"}`)
	registry.mustSave(test, firstMachineID, "docker", false, `{"note":"hu"}`)
	registry.mustSave(test, firstMachineID, "docker", true, "")
	checkEqual(test, "sent in the end", registry.settingsToSend(test, firstMachineID), []string{`docker 6 {"note":"hu"}`})
	checkEqual(test, "sent to the other machine", registry.settingsToSend(test, secondMachineID), nil)

	checkEqual(test, "signals", registry.dialer.sent, slices.Repeat([]string{firstMachineID}, 6))
	checkEqual(test, "audited", registry.audited(test, 0), []string{
		`module.configured Host a success {"module":"docker"}`,
		`module.enabled Host a success {"module":"docker"}`,
		`module.disabled Host a success {"module":"docker"}`,
		`module.enabled Host a success {"module":"docker"}`,
		`module.configured Host a success {"module":"docker"}`,
		`module.configured Host a success {"module":"docker"}`,
		`module.disabled Host a success {"module":"docker"}`,
		`module.enabled Host a success {"module":"docker"}`,
	})
}

// Settled before tasks c and e: saving an enabled module again, though nothing
// changed, raises its revision, which has the agent retry a failed one. A save
// that leaves a disabled module as it is writes, audits and sends nothing.
func TestSavingAgainRetriesAnEnabledModuleOnly(test *testing.T) {
	registry := newTestRegistry(test)
	registry.connect(firstMachineID, fakeModule(test, "docker", noteSchema))
	for _, config := range []string{"", `{}`} {
		if saved := registry.mustSave(test, firstMachineID, "docker", false, config); saved.State != StateDisabled || string(saved.Config) != `{}` {
			test.Errorf("saved %+v, want it disabled without a config", saved)
		}
	}
	var rowCount int
	if scanError := registry.mainDatabase.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM machine_modules").Scan(&rowCount); scanError != nil {
		test.Fatal(scanError)
	}
	if audited := registry.audited(test, 0); rowCount != 0 || len(audited) != 0 || len(registry.dialer.sent) != 0 {
		test.Errorf("%d rows, audited %v, sent to %v; want nothing of saves that change nothing", rowCount, audited, registry.dialer.sent)
	}

	registry.mustSave(test, firstMachineID, "docker", true, `{"note":"hi"}`)
	registry.mustSave(test, firstMachineID, "docker", true, "")
	registry.mustSave(test, firstMachineID, "docker", true, `{"note":"hi"}`)
	checkEqual(test, "sent", registry.settingsToSend(test, firstMachineID), []string{`docker 3 {"note":"hi"}`})
	checkEqual(test, "audited", registry.audited(test, 2), slices.Repeat([]string{`module.configured Host a success {"module":"docker"}`}, 2))
	if len(registry.dialer.sent) != 3 {
		test.Errorf("sent to %v, want the machine after each save", registry.dialer.sent)
	}
}

// m1/settings-screens AC-9, settled: a change that doesn't say whether the module
// is enabled leaves that as it's stored when it's saved. An empty one has the
// agent retry an enabled module, and does nothing to a disabled one.
func TestASaveKeepsWhatItDoesNotSay(test *testing.T) {
	registry := newTestRegistry(test)
	registry.connect(firstMachineID, fakeModule(test, "docker", noteSchema))
	save := func(config string) Module {
		test.Helper()
		change := Change{}
		if config != "" {
			change.Config = json.RawMessage(config)
		}
		saved, saveError := registry.Save(context.Background(), firstMachineID, "docker", change, testCaller)
		if saveError != nil {
			test.Fatal(saveError)
		}
		return saved
	}
	if saved := save(""); saved.IsEnabled || len(registry.audited(test, 0)) != 0 || len(registry.dialer.sent) != 0 {
		test.Errorf("saved %+v, audited %v; want nothing of an empty change to a disabled module", saved, registry.audited(test, 0))
	}
	if saved := save(`{"note":"off"}`); saved.IsEnabled || string(saved.Config) != `{"note":"off"}` {
		test.Errorf("saved %+v, want the config of a module that stays disabled", saved)
	}
	registry.mustSave(test, firstMachineID, "docker", true, "")
	auditedBefore, sentBefore := len(registry.audited(test, 0)), len(registry.dialer.sent)
	if saved := save(""); !saved.IsEnabled {
		test.Errorf("saved %+v, want it still enabled", saved)
	}
	if saved := save(`{"note":"on"}`); !saved.IsEnabled || string(saved.Config) != `{"note":"on"}` {
		test.Errorf("saved %+v, want the config of a module that stays enabled", saved)
	}
	checkEqual(test, "sent", registry.settingsToSend(test, firstMachineID), []string{`docker 4 {"note":"on"}`})
	checkEqual(test, "audited", registry.audited(test, auditedBefore), slices.Repeat([]string{`module.configured Host a success {"module":"docker"}`}, 2))
	if sentCount := len(registry.dialer.sent) - sentBefore; sentCount != 2 {
		test.Errorf("signalled the agent %d times, want 2", sentCount)
	}
}

// AC-8, settled: what is needed to enable a module, save an enabled one again
// and change a config; what is refused changes nothing. Disabling needs none of
// it, whatever became of the machine and the module.
func TestWhatASaveNeeds(test *testing.T) {
	cases := map[string]struct {
		change func(test *testing.T, registry testRegistry)
		// want is why enabling, saving again and changing the config are
		// refused; "" for allowed.
		wantEnabling, wantSavingAgain, wantConfiguring string
	}{
		"nothing is wrong": {change: func(*testing.T, testRegistry) {}},
		"the machine is down": {
			change: func(_ *testing.T, registry testRegistry) {
				delete(registry.dialer.connections, firstMachineID)
				registry.changeReport(firstMachineID, func(report *agents.ModuleReport) { report.Stale = true })
			}, wantEnabling: "machineNotUp", wantSavingAgain: "machineNotUp", wantConfiguring: "machineNotUp",
		},
		"connected, but not up": {
			change: func(_ *testing.T, registry testRegistry) {
				registry.dialer.connections[firstMachineID] = machines.Connection{Status: machines.ConnectionEstablished}
			}, wantEnabling: "machineNotUp", wantSavingAgain: "machineNotUp", wantConfiguring: "machineNotUp",
		},
		"the report is from the last connection": {
			change: func(_ *testing.T, registry testRegistry) {
				registry.changeReport(firstMachineID, func(report *agents.ModuleReport) { report.Stale = true })
			}, wantEnabling: "moduleNotReported", wantSavingAgain: "moduleNotReported", wantConfiguring: "moduleNotReported",
		},
		"the agent stopped reporting the module": {
			change:       func(_ *testing.T, registry testRegistry) { registry.connect(firstMachineID) },
			wantEnabling: "moduleNotReported", wantSavingAgain: "moduleNotReported", wantConfiguring: "moduleNotReported",
		},
		"the module isn't available": {
			change: func(_ *testing.T, registry testRegistry) {
				registry.changeReport(firstMachineID, func(report *agents.ModuleReport) { report.Modules[0].Available = false })
			}, wantEnabling: "moduleNotAvailable",
		},
		"the stored config no longer fits": {
			change: func(test *testing.T, registry testRegistry) {
				registry.connect(firstMachineID, fakeModule(test, "docker", `{"type":"object","required":["name"],"properties":{"name":{},"note":{}}}`))
			}, wantEnabling: "config", wantSavingAgain: "config", wantConfiguring: "config",
		},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			for _, isEnabledBefore := range []bool{false, true} {
				registry := newTestRegistry(test)
				registry.connect(firstMachineID, fakeModule(test, "docker", noteSchema))
				registry.mustSave(test, firstMachineID, "docker", isEnabledBefore, `{"note":"hi"}`)
				testCase.change(test, registry)
				auditedBefore := len(registry.audited(test, 0))

				wantEnabling := testCase.wantEnabling
				if isEnabledBefore {
					wantEnabling = testCase.wantSavingAgain
				}
				if refusal := refusalOf(registry.save(firstMachineID, "docker", true, "")); refusal != wantEnabling {
					test.Errorf("enabled before: %v; saving it enabled gives %q, want %q", isEnabledBefore, refusal, wantEnabling)
				}
				if refusal := refusalOf(registry.save(firstMachineID, "docker", false, `{"note":"new"}`)); refusal != testCase.wantConfiguring {
					test.Errorf("enabled before: %v; changing its config gives %q, want %q", isEnabledBefore, refusal, testCase.wantConfiguring)
				}
				if testCase.wantConfiguring != "" && wantEnabling != "" {
					module := registry.mustList(test, firstMachineID)[0]
					if module.IsEnabled != isEnabledBefore || string(module.Config) != `{"note":"hi"}` || len(registry.audited(test, auditedBefore)) != 0 || len(registry.dialer.sent) != 1 {
						test.Errorf("after the refusals %+v, want it unchanged, nothing audited and nothing sent", module)
					}
				}
				for _, sameConfig := range []string{"", string(registry.mustList(test, firstMachineID)[0].Config)} {
					if disabled, disableError := registry.save(firstMachineID, "docker", false, sameConfig); disableError != nil || disabled.State != StateDisabled {
						test.Errorf("enabled before: %v; disabling gives %+v, %v; want it disabled", isEnabledBefore, disabled, disableError)
					}
				}
			}
		})
	}
}

// refusalOf returns why a save was refused: its code, "config" for an invalid
// config, or "" if it wasn't.
func refusalOf(_ Module, saveError error) string {
	if refused, isRefused := errors.AsType[*RefusedError](saveError); isRefused {
		return string(refused.Refusal)
	}
	if _, isInvalid := errors.AsType[*InvalidConfigError](saveError); isInvalid {
		return "config"
	}
	if saveError != nil {
		return saveError.Error()
	}
	return ""
}

// AC-8: a config is checked against the module's schema and its size limit. Its
// faults are for the caller, and not in the error's text, which may be logged.
func TestSaveChecksTheConfig(test *testing.T) {
	registry := newTestRegistry(test)
	registry.connect(firstMachineID, fakeModule(test, "docker", noteSchema), fakeModule(test, "large", `{"type":"object"}`))
	_, saveError := registry.save(firstMachineID, "docker", true, `{"note":"too long"}`)
	invalid, isInvalid := errors.AsType[*InvalidConfigError](saveError)
	if !isInvalid || !slices.Equal(invalid.Faults, []schema.Fault{{Pointer: "/note", Text: "Must be at most 5 characters."}}) || strings.Contains(saveError.Error(), "note") {
		test.Errorf("a config that doesn't match gives %v, want an *InvalidConfigError with the fault", saveError)
	}
	configOfSize := func(size int) string {
		return fmt.Sprintf(`{"note":%q}`, strings.Repeat("x", size-len(`{"note":""}`)))
	}
	if refusal := refusalOf(registry.save(firstMachineID, "large", true, configOfSize(sdk.MaximumConfigSize+1))); refusal != "config" {
		test.Errorf("a config over the limit gives %q, want it refused", refusal)
	}
	registry.mustSave(test, firstMachineID, "large", true, configOfSize(sdk.MaximumConfigSize))
}

// m1/settings-screens AC-2, AC-9, settled: a module whose panels are invalid is
// enabled, sent to its agent and run like any other, and what is wrong with them
// is neither logged nor audited.
func TestAnInvalidDeclarationDoesNotStopItsModule(test *testing.T) {
	registry := newTestRegistry(test)
	reported := fakeModule(test, "docker", noteSchema)
	reported.DeclarationProblem = declarationProblem
	registry.connect(firstMachineID, reported)
	saved := registry.mustSave(test, firstMachineID, "docker", true, "")
	if saved.State != StatePending || saved.StateReason != StateReasonDeclarationInvalid || saved.DeclarationProblem != declarationProblem {
		test.Errorf("saved %+v, want it pending with its declaration's problem", saved)
	}
	checkEqual(test, "sent", registry.settingsToSend(test, firstMachineID), []string{`docker 1 {}`})
	registry.changeReport(firstMachineID, func(report *agents.ModuleReport) {
		report.Statuses = []agents.ModuleStatus{{ID: "docker", State: agents.ModuleStateRunning, Revision: 1}}
	})
	registry.dialer.run = func(context.Context, json.RawMessage) (agents.CapabilityResult, error) {
		return agents.CapabilityResult{Result: json.RawMessage(`{}`)}, nil
	}
	if _, runError := registry.run(context.Background(), "act"); runError != nil {
		test.Errorf("running its capability: %v", runError)
	}
	audited := strings.Join(registry.audited(test, 0), "\n")
	if strings.Contains(audited, declarationProblem) || strings.Contains(registry.logs.String(), declarationProblem) {
		test.Errorf("audited %s and logged %s, want nothing of the problem", audited, registry.logs)
	}
}

// withPanels returns the module with a section of its own titled title.
func withPanels(test *testing.T, module agents.ReportedModule, title string) agents.ReportedModule {
	test.Helper()
	validator, compileError := screens.NewValidator()
	if compileError != nil {
		test.Fatal(compileError)
	}
	declaration := fmt.Appendf(nil, `{"section": {"title": %q, "group": "host", "panels": [{"id": "look", "type": "stat", "layout": {"span": 4},
		"binding": {"kind": "capability", "module": %q, "capability": "look", "machine": {"route": "machineId"}}}]}}`, title, module.ID)
	scope := screens.Module{ID: module.ID, Capabilities: map[string]screens.Capability{"look": {ReadOnly: true}}}
	var validateError error
	if module.Panels, validateError = validator.ValidateModule(declaration, scope); validateError != nil {
		test.Fatal(validateError)
	}
	return module
}

// servedTitles returns the titles of the sections that modules add to the
// machine's host screen, in order.
func (registry testRegistry) servedTitles(test *testing.T, machineID string) []string {
	test.Helper()
	panels, panelsError := registry.Panels(context.Background(), machineID)
	if panelsError != nil {
		test.Fatal(panelsError)
	}
	var served struct {
		Sections []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"sections"`
	}
	if decodeError := json.Unmarshal(screens.HostScreen(panels), &served); decodeError != nil {
		test.Fatal(decodeError)
	}
	var titles []string
	for _, section := range served.Sections {
		if strings.Contains(section.ID, "--") {
			titles = append(titles, section.Title)
		}
	}
	return titles
}

// m1/settings-screens AC-2, settled: a machine's screen has the panels of the
// modules that are enabled on it, by ID, as its agent last described them, up or
// not and also those that can't run there now. Whatever changes, the next read is of what holds then: a module disabled
// on one machine or by the end of developer mode, a new description, one without
// panels, a refused or missing one, a machine that disconnects or is removed, and
// a hub that restarted.
func TestPanelsFollowWhatIsEnabledAndReported(test *testing.T) {
	registry := newTestRegistry(test)
	registry.setDeveloperMode(test, true)
	first := []agents.ReportedModule{
		withPanels(test, fakeModule(test, "backup", noteSchema), "Backup"),
		withPanels(test, fakeModule(test, "diagnostics", noteSchema), "Diagnostics"),
		withPanels(test, fakeModule(test, "docker", noteSchema), "Docker"),
	}
	check := func(when, machineID string, want ...string) {
		test.Helper()
		checkEqual(test, when, registry.servedTitles(test, machineID), want)
	}
	registry.connect(firstMachineID, first...)
	registry.connect(secondMachineID, first...)
	check("while none is enabled", firstMachineID)
	registry.mustSave(test, firstMachineID, "docker", true, "")
	registry.mustSave(test, firstMachineID, "diagnostics", true, "")
	registry.mustSave(test, secondMachineID, "backup", true, "")
	check("enabled on the first machine", firstMachineID, "Diagnostics", "Docker")
	check("enabled on the second machine", secondMachineID, "Backup")

	delete(registry.dialer.connections, firstMachineID)
	registry.changeReport(firstMachineID, func(report *agents.ModuleReport) { report.Stale = true })
	check("of a machine that disconnected", firstMachineID, "Diagnostics", "Docker")
	registry.connect(firstMachineID, first...)
	registry.changeReport(firstMachineID, func(report *agents.ModuleReport) { // a copy, so that first stays as it is
		report.Modules = slices.Clone(report.Modules)
		report.Modules[2].Available = false
	})
	check("of one that can't run there now", firstMachineID, "Diagnostics", "Docker")

	registry.setDeveloperMode(test, false)
	check("once developer mode is off", firstMachineID, "Docker")
	registry.mustSave(test, secondMachineID, "backup", false, "")
	check("once it's disabled", secondMachineID)

	registry.connect(firstMachineID, withPanels(test, fakeModule(test, "docker", noteSchema), "Containers"))
	check("of a new description", firstMachineID, "Containers")
	registry.connect(firstMachineID, fakeModule(test, "docker", noteSchema))
	check("of one without valid panels", firstMachineID)
	registry.connect(firstMachineID)
	check("of a module that isn't reported any more", firstMachineID)
	delete(registry.dialer.reports, firstMachineID)
	check("before the first report", firstMachineID)
	for _, unknownID := range []string{"", "../host", "cccccccccccccccccccccccccc"} {
		registry.connect(unknownID, first...)
		check("of an unknown machine", unknownID)
	}
}

// Only a defect leaves diagnostics enabled while developer mode is off; its
// panels aren't served even then.
func TestPanelsOfAModuleThatIsNotOfferedAreNotServed(test *testing.T) {
	registry := newTestRegistry(test)
	registry.setDeveloperMode(test, true)
	registry.connect(firstMachineID, withPanels(test, fakeModule(test, "diagnostics", noteSchema), "Diagnostics"))
	registry.mustSave(test, firstMachineID, "diagnostics", true, "")
	if _, writeError := registry.mainDatabase.ExecContext(context.Background(), "UPDATE settings SET developer_mode = 0"); writeError != nil {
		test.Fatal(writeError)
	}
	checkEqual(test, "served", registry.servedTitles(test, firstMachineID), nil)
}

// m1/settings-screens AC-7, settled: the count is of the stored setting, whatever
// the machines' agents report and also of machines that are down, and it's what
// turning developer mode off changes.
func TestEnabledMachineCount(test *testing.T) {
	registry := newTestRegistry(test)
	checkCount := func(moduleID string, want int) {
		test.Helper()
		if count, countError := registry.EnabledMachineCount(context.Background(), moduleID); countError != nil || count != want {
			test.Errorf("%s is enabled on %d machines, %v; want %d", moduleID, count, countError, want)
		}
	}
	checkCount("diagnostics", 0)
	registry.setDeveloperMode(test, true)
	for _, machineID := range []string{firstMachineID, secondMachineID} {
		registry.connect(machineID, fakeModule(test, "diagnostics", noteSchema), fakeModule(test, "docker", noteSchema))
		registry.mustSave(test, machineID, "diagnostics", true, "")
	}
	registry.mustSave(test, firstMachineID, "docker", true, "")
	registry.mustSave(test, secondMachineID, "docker", false, `{"note":"hi"}`)
	clear(registry.dialer.connections)
	clear(registry.dialer.reports)
	checkCount("diagnostics", 2)
	checkCount("docker", 1)
	checkCount("nothing", 0)

	registry.setDeveloperMode(test, false)
	checkCount("diagnostics", 0)
	checkCount("docker", 1)
}

// AC-8: nothing is stored that couldn't be audited, whichever its action.
func TestASaveThatIsNotAuditedIsNotStored(test *testing.T) {
	registry := newTestRegistry(test)
	registry.connect(firstMachineID, fakeModule(test, "docker", noteSchema))
	registry.mustSave(test, firstMachineID, "docker", true, "")
	registry.breakAuditLog(test)
	for _, isEnabled := range []bool{true, false} {
		if _, saveError := registry.save(firstMachineID, "docker", isEnabled, ""); saveError == nil {
			test.Errorf("saving it enabled: %v succeeded without an audit entry", isEnabled)
		}
	}
	checkEqual(test, "sent", registry.settingsToSend(test, firstMachineID), []string{`docker 1 {}`})
	if len(registry.dialer.sent) != 1 {
		test.Errorf("sent to %v, want only the first save's signal", registry.dialer.sent)
	}
}

// breakAuditLog makes every later append to the audit log fail.
func (registry testRegistry) breakAuditLog(test *testing.T) {
	test.Helper()
	if _, dropError := registry.auditDatabase.ExecContext(context.Background(), "DROP TABLE audit_entries"); dropError != nil {
		test.Fatal(dropError)
	}
}

// Settled: the set sent to an agent has the enabled modules that it reports, not
// one it stopped reporting nor one whose stored config no longer fits, and a
// module that says it isn't available any more stays in it.
func TestTheSetSentToAnAgent(test *testing.T) {
	registry := newTestRegistry(test)
	moduleIDs := []string{"disabled", "enabled", "misfit", "missing", "unavailable"}
	reported := make([]agents.ReportedModule, 0, len(moduleIDs))
	for _, moduleID := range moduleIDs {
		reported = append(reported, fakeModule(test, moduleID, noteSchema))
	}
	registry.connect(firstMachineID, reported...)
	for _, moduleID := range moduleIDs {
		registry.mustSave(test, firstMachineID, moduleID, moduleID != "disabled", `{"note":"hi"}`)
	}
	unavailable := fakeModule(test, "unavailable", noteSchema)
	unavailable.Available = false
	registry.connect(firstMachineID,
		fakeModule(test, "disabled", noteSchema), fakeModule(test, "enabled", noteSchema),
		fakeModule(test, "misfit", `{"type":"object","additionalProperties":false}`), unavailable)
	checkEqual(test, "sent", registry.settingsToSend(test, firstMachineID), []string{`enabled 1 {"note":"hi"}`, `unavailable 1 {"note":"hi"}`})

	missing := registry.mustList(test, firstMachineID)[3]
	if missing.ID != "missing" || missing.State != StateUnavailable || string(missing.Config) != `{"note":"hi"}` {
		test.Errorf("the module that isn't reported any more is %+v, want it listed as unavailable", missing)
	}
	if sent, readError := NewSettingsSource(registry.mainDatabase).ModuleSettings(context.Background(), "unknown", agents.ModuleReport{}); readError != nil || len(sent) != 0 {
		test.Errorf("a machine that isn't registered is sent %v, %v; want nothing", sent, readError)
	}
}

// Settled: removing a machine removes its rows, and no other machine's.
func TestRemovingAMachineRemovesItsModules(test *testing.T) {
	registry := newTestRegistry(test)
	for _, machineID := range []string{firstMachineID, secondMachineID} {
		registry.connect(machineID, fakeModule(test, "docker", noteSchema))
		registry.mustSave(test, machineID, "docker", true, "")
	}
	if _, deleteError := registry.mainDatabase.ExecContext(context.Background(), "DELETE FROM machines WHERE id = ?", firstMachineID); deleteError != nil {
		test.Fatal(deleteError)
	}
	var left string
	if scanError := registry.mainDatabase.QueryRowContext(context.Background(), "SELECT GROUP_CONCAT(machine_id) FROM machine_modules").Scan(&left); scanError != nil {
		test.Fatal(scanError)
	}
	if left != secondMachineID {
		test.Errorf("rows left of %s, want only the other machine's", left)
	}
}

// AC-13: the one module that only developer mode offers is the diagnostics module
// that agents have. The hub has its own constant, as it doesn't depend on
// modules; only this test does.
func TestTheDeveloperModuleIsDiagnostics(test *testing.T) {
	if developerModuleID != diagnostics.ModuleID {
		test.Errorf("developer mode offers %q, want the diagnostics module, %q", developerModuleID, diagnostics.ModuleID)
	}
}

// AC-13, settled: diagnostics is offered only while developer mode is on, which
// it isn't on a new hub: the list omits it, and enabling, configuring and
// running it are refused. No other module is affected.
func TestDiagnosticsIsOfferedOnlyInDeveloperMode(test *testing.T) {
	registry := newTestRegistry(test)
	registry.connect(firstMachineID, fakeModule(test, "diagnostics", noteSchema), fakeModule(test, "docker", noteSchema))
	listedIDs := func() []string {
		listed := registry.mustList(test, firstMachineID)
		moduleIDs := make([]string, 0, len(listed))
		for _, module := range listed {
			moduleIDs = append(moduleIDs, module.ID)
		}
		return moduleIDs
	}
	checkEqual(test, "listed on a new hub", listedIDs(), []string{"docker"})
	if refusal := refusalOf(registry.save(firstMachineID, "diagnostics", true, "")); refusal != "developerModeOff" {
		test.Errorf("enabling it gives %q, want developerModeOff", refusal)
	}
	if refusal := refusalOf(registry.save(firstMachineID, "diagnostics", false, `{"note":"hi"}`)); refusal != "developerModeOff" {
		test.Errorf("configuring it gives %q, want developerModeOff", refusal)
	}
	_, runError := registry.RunCapability(context.Background(), firstMachineID, "diagnostics", "look", json.RawMessage(`{}`), testCaller, true)
	if refused, isRefused := errors.AsType[*RefusedError](runError); !isRefused || refused.Refusal != RefusalDeveloperModeOff || registry.dialer.runCount != 0 {
		test.Errorf("running it gives %v, want developerModeOff before any call", runError)
	}
	registry.mustSave(test, firstMachineID, "docker", true, "")

	registry.setDeveloperMode(test, true)
	checkEqual(test, "listed in developer mode", listedIDs(), []string{"diagnostics", "docker"})
	registry.mustSave(test, firstMachineID, "diagnostics", true, "")
	checkEqual(test, "sent in developer mode", registry.settingsToSend(test, firstMachineID), []string{`diagnostics 1 {}`, `docker 1 {}`})

	// Only a defect leaves a row enabled while it's off; the set and the list
	// are without it even then.
	if _, writeError := registry.mainDatabase.ExecContext(context.Background(), "UPDATE settings SET developer_mode = 0"); writeError != nil {
		test.Fatal(writeError)
	}
	checkEqual(test, "sent", registry.settingsToSend(test, firstMachineID), []string{`docker 1 {}`})
	checkEqual(test, "listed", listedIDs(), []string{"docker"})
	// Disabling it always works, first as a change and then as none, and the
	// answer has its entry, though the list doesn't.
	for range 2 {
		if disabled := registry.mustSave(test, firstMachineID, "diagnostics", false, ""); disabled.ID != "diagnostics" || disabled.Title != moduleText || disabled.State != StateDisabled {
			test.Errorf("disabling it gives %+v, want its entry, disabled", disabled)
		}
	}
}

// AC-13, settled: turning developer mode off disables diagnostics on every
// machine that has it, down ones too, keeps its config, audits each with the
// reason and tells their agents. Turning it on enables nothing.
func TestTurningDeveloperModeOffDisablesDiagnosticsEverywhere(test *testing.T) {
	registry := newTestRegistry(test)
	registry.setDeveloperMode(test, true)
	for _, machineID := range []string{firstMachineID, secondMachineID} {
		registry.connect(machineID, fakeModule(test, "diagnostics", noteSchema), fakeModule(test, "docker", noteSchema))
		registry.mustSave(test, machineID, "docker", true, "")
		registry.mustSave(test, machineID, "diagnostics", true, `{"note":"hi"}`)
	}
	delete(registry.dialer.connections, secondMachineID)
	registry.dialer.sent = nil
	auditedBefore := len(registry.audited(test, 0))

	registry.setDeveloperMode(test, false)
	audited := registry.audited(test, auditedBefore)
	slices.Sort(audited)
	checkEqual(test, "audited", audited, []string{
		`module.disabled Host a success {"module":"diagnostics","reason":"developerModeOff"}`,
		`module.disabled Host b success {"module":"diagnostics","reason":"developerModeOff"}`,
		`setting.changed developerMode success {"new":false,"old":true}`,
	})
	slices.Sort(registry.dialer.sent)
	checkEqual(test, "signals", registry.dialer.sent, []string{firstMachineID, secondMachineID})
	checkEqual(test, "sent", registry.settingsToSend(test, firstMachineID), []string{`docker 1 {}`})

	registry.setDeveloperMode(test, true)
	checkEqual(test, "sent once it's on again", registry.settingsToSend(test, firstMachineID), []string{`docker 1 {}`})
	if diagnostics := registry.mustList(test, firstMachineID)[0]; diagnostics.IsEnabled || string(diagnostics.Config) != `{"note":"hi"}` {
		test.Errorf("diagnostics is %+v, want it disabled with its config kept", diagnostics)
	}
	registry.mustSave(test, firstMachineID, "diagnostics", true, "")
	checkEqual(test, "sent once it's enabled again", registry.settingsToSend(test, firstMachineID), []string{`diagnostics 3 {"note":"hi"}`, `docker 1 {}`})
}

// AC-13: developer mode stays on, and diagnostics enabled, if disabling it
// can't be audited: it's one transaction.
func TestDeveloperModeStaysOnIfDisablingCannotBeAudited(test *testing.T) {
	registry := newTestRegistry(test)
	registry.setDeveloperMode(test, true)
	registry.connect(firstMachineID, fakeModule(test, "diagnostics", noteSchema))
	registry.mustSave(test, firstMachineID, "diagnostics", true, "")
	registry.dialer.sent = nil
	// Lets the setting's entry pass, and no module's.
	_, triggerError := registry.auditDatabase.ExecContext(context.Background(), `
		CREATE TRIGGER refuse_module_entries BEFORE INSERT ON audit_entries WHEN NEW.action = 'module.disabled'
		BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	if triggerError != nil {
		test.Fatal(triggerError)
	}
	store := settings.NewStore(registry.mainDatabase, registry.auditLog, settings.Addresses{}, nil)
	if _, updateError := store.Update(context.Background(), settings.Update{DeveloperMode: new(false)}, registry.Registry, testCaller); updateError == nil {
		test.Error("developer mode was turned off without an audit entry for the disabled module")
	}
	checkEqual(test, "sent", registry.settingsToSend(test, firstMachineID), []string{`diagnostics 1 {}`})
	if len(registry.dialer.sent) != 0 {
		test.Errorf("sent to %v, want no signal", registry.dialer.sent)
	}
}
