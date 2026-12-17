package screens

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func newTestValidator(test *testing.T) *Validator {
	test.Helper()
	validator, newError := NewValidator()
	if newError != nil {
		test.Fatalf("compiling the screen schema: %v", newError)
	}
	return validator
}

// diagnosticsModule is what the fixture module declares in Describe.
var diagnosticsModule = Module{
	ID:           "diagnostics",
	Capabilities: map[string]struct{}{"echo": {}, "self_test": {}},
	Events:       map[string]struct{}{"test_event": {}},
}

// declarationWithPanels returns a one-section screen declaration holding
// panels, each a panel's JSON.
func declarationWithPanels(panels ...string) []byte {
	return fmt.Appendf(nil, `{"id": "fixture_module", "title": "Fixture", "sections": [
		{"id": "main", "title": "Main", "panels": [%s]}]}`, strings.Join(panels, ","))
}

// panelBoundTo returns a stat panel's JSON with the given binding JSON.
func panelBoundTo(id, binding string) string {
	return fmt.Sprintf(`{"id": %q, "type": "stat", "binding": %s, "layout": {"span": 4}}`, id, binding)
}

// panelFollowing returns a stat panel's JSON with the given binding and live
// topic JSON.
func panelFollowing(id, binding, live string) string {
	return fmt.Sprintf(`{"id": %q, "type": "stat", "binding": %s, "live": %s, "layout": {"span": 4}}`, id, binding, live)
}

// ownCapability is a binding within the fixture module's scope.
const ownCapability = `{"kind": "capability", "module": "diagnostics", "capability": "echo", "machine": {"route": "machineId"}}`

// moduleRejection validates a module declaration and returns only the error.
func moduleRejection(validator *Validator, declaration []byte) error {
	_, validateError := validator.ValidateModule(declaration, diagnosticsModule)
	return validateError
}

// checkRejected fails the test unless validateError is a rejection whose
// reason contains wantReason.
func checkRejected(test *testing.T, validateError error, wantReason string) {
	test.Helper()
	if validateError == nil {
		test.Fatalf("the declaration was accepted, want it rejected with %q", wantReason)
	}
	if !strings.Contains(validateError.Error(), wantReason) {
		test.Errorf("rejected with:\n%v\nwant a reason containing %q", validateError, wantReason)
	}
}

// AC-7, AC-9: a module declaration that binds only to the module's own
// capabilities, metrics and events, on the route's machine, with public
// panel types, is accepted, and what's returned to serve is the same
// document re-encoded.
func TestValidModuleDeclarationIsAccepted(test *testing.T) {
	declaration, readError := os.ReadFile("testdata/diagnostics.json")
	if readError != nil {
		test.Fatal(readError)
	}
	validated, validateError := newTestValidator(test).ValidateModule(declaration, diagnosticsModule)
	if validateError != nil {
		test.Fatalf("the fixture module declaration was rejected:\n%v", validateError)
	}
	var sent, served any
	if decodeError := json.Unmarshal(declaration, &sent); decodeError != nil {
		test.Fatal(decodeError)
	}
	if decodeError := json.Unmarshal(validated, &served); decodeError != nil {
		test.Fatalf("the validated declaration isn't JSON: %v", decodeError)
	}
	if !reflect.DeepEqual(sent, served) {
		test.Errorf("the validated declaration differs from the one sent:\n%s", validated)
	}
}

// AC-7: the runtime validator rejects a module declaration that doesn't
// match the schema, or is too large or malformed, with the reason.
func TestModuleDeclarationsBreakingTheFormatAreRejected(test *testing.T) {
	validPanel := fmt.Sprintf(`{"id": "echo", "type": "form", "binding": %s, "layout": {"span": 6}}`, ownCapability)
	cases := []struct {
		name        string
		declaration []byte
		wantReason  string
	}{
		{"not JSON", []byte(`{"id": "fixture_module",`), "isn't valid JSON"},
		{"trailing data", append(declarationWithPanels(validPanel), []byte(`{}`)...), "isn't valid JSON"},
		{"too large", append(declarationWithPanels(validPanel), make([]byte, maxDeclarationSize)...), "over the 262144-byte limit"},
		{"no sections", []byte(`{"id": "fixture_module", "title": "Fixture", "sections": []}`), "doesn't match the screen schema"},
		{"unknown screen field", []byte(`{"id": "fixture_module", "title": "Fixture", "script": "alert(1)", "sections": []}`), "doesn't match the screen schema"},
		{"upper-case ID", declarationWithPanels(`{"id": "Echo", "type": "stat", "layout": {"span": 4}}`), "doesn't match the screen schema"},
		{"unknown panel type", declarationWithPanels(`{"id": "gauge", "type": "gauge", "layout": {"span": 4}}`), "doesn't match the screen schema"},
		{"no layout", declarationWithPanels(`{"id": "stat", "type": "stat"}`), "doesn't match the screen schema"},
		{"span over 12", declarationWithPanels(`{"id": "stat", "type": "stat", "layout": {"span": 13}}`), "doesn't match the screen schema"},
		{"unknown binding kind", declarationWithPanels(panelBoundTo("shell", `{"kind": "shell", "command": "reboot"}`)), "doesn't match the screen schema"},
		{
			"a live topic as the binding",
			declarationWithPanels(panelBoundTo("live", `{"kind": "live", "topic": "moduleEvents", "machine": {"route": "machineId"}, "module": "diagnostics"}`)),
			"doesn't match the screen schema",
		},
		{
			"a live topic without a binding",
			declarationWithPanels(`{"id": "heartbeat", "type": "stat", "live": {"topic": "metricSamples", "machine": {"route": "machineId"}, "series": ["diagnostics.heartbeat"]}, "layout": {"span": 4}}`),
			"doesn't match the screen schema",
		},
		{
			"a capability without a machine",
			declarationWithPanels(panelBoundTo("echo", `{"kind": "capability", "module": "diagnostics", "capability": "echo"}`)),
			"doesn't match the screen schema",
		},
		{
			"a fixed machine ID breaking the machine ID pattern",
			declarationWithPanels(panelBoundTo("cpu", `{"kind": "metrics", "machine": {"value": "../other"}, "series": ["diagnostics.heartbeat"]}`)),
			"doesn't match the screen schema",
		},
		{
			"capability of the reserved core module",
			declarationWithPanels(panelBoundTo("core", `{"kind": "capability", "module": "core", "capability": "echo", "machine": {"route": "machineId"}}`)),
			"doesn't match the screen schema",
		},
		{
			"series without a namespace",
			declarationWithPanels(panelBoundTo("series", `{"kind": "metrics", "machine": {"route": "machineId"}, "series": ["round_trip_seconds"]}`)),
			"doesn't match the screen schema",
		},
		{"duplicate panel IDs", declarationWithPanels(validPanel, validPanel), `panel "echo": another panel has the same ID`},
		{
			"duplicate section IDs",
			fmt.Appendf(nil, `{"id": "fixture_module", "title": "Fixture", "sections": [
				{"id": "main", "title": "One", "panels": [%s]},
				{"id": "main", "title": "Two", "panels": [{"id": "other", "type": "stat", "layout": {"span": 4}}]}]}`, validPanel),
			`section "main": another section has the same ID`,
		},
	}
	validator := newTestValidator(test)
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			checkRejected(test, moduleRejection(validator, testCase.declaration), testCase.wantReason)
		})
	}
}

// AC-7: a module whose own ID is invalid or reserved is rejected before its
// declaration is looked at.
func TestModulesWithInvalidIDsAreRejected(test *testing.T) {
	declaration, readError := os.ReadFile("testdata/diagnostics.json")
	if readError != nil {
		test.Fatal(readError)
	}
	validator := newTestValidator(test)
	for _, moduleID := range []string{"", "core", "Diagnostics", "diagnostics.extra", strings.Repeat("a", 33)} {
		test.Run(moduleID, func(test *testing.T) {
			module := diagnosticsModule
			module.ID = moduleID
			_, validateError := validator.ValidateModule(declaration, module)
			checkRejected(test, validateError, "the module ID isn't valid")
		})
	}
}

// A rejection's reason quotes what the module sent, and goes to the API, so
// it's bounded however much was sent.
func TestRejectionReasonsAreBounded(test *testing.T) {
	declaration, readError := os.ReadFile("testdata/diagnostics.json")
	if readError != nil {
		test.Fatal(readError)
	}
	module := diagnosticsModule
	module.ID = strings.Repeat("é", 1<<20)
	_, validateError := newTestValidator(test).ValidateModule(declaration, module)
	checkRejected(test, validateError, "the module ID isn't valid")
	if reason := validateError.Error(); len(reason) > maxReasonSize || !strings.HasSuffix(reason, "(cut)") || !utf8.ValidString(reason) {
		test.Errorf("the reason is %d bytes, want at most %d, valid UTF-8 and marked as cut", len(reason), maxReasonSize)
	}
}

// AC-9: a module declaration binding to, or following, anything outside its
// own capabilities, metrics namespace or events, or on any machine but the
// route's, is rejected, as is one using an internal panel type.
func TestModuleBindingsOutsideTheModulesScopeAreRejected(test *testing.T) {
	cases := []struct {
		name, panel, wantReason string
	}{
		{
			"an API operation",
			panelBoundTo("version", `{"kind": "api", "operation": "getVersion"}`),
			`binds to API operation "getVersion": a module binds only to its own capabilities, metrics and events`,
		},
		{
			// One parse is authoritative: a later "binding" key can't hide
			// behind an in-scope one, as encoding/json and JSON.parse would
			// both read the last.
			"a second binding key after an in-scope one",
			fmt.Sprintf(`{"id": "twice", "type": "stat", "binding": %s, "binding": {"kind": "api", "operation": "getVersion"}, "layout": {"span": 4}}`, ownCapability),
			`the name "binding" appears twice in one object`,
		},
		{
			"another module's capability",
			panelBoundTo("restart", `{"kind": "capability", "module": "docker", "capability": "echo", "machine": {"route": "machineId"}}`),
			`binds to a capability of module "docker", not its own`,
		},
		{
			"a capability the module doesn't declare",
			panelBoundTo("reboot", `{"kind": "capability", "module": "diagnostics", "capability": "reboot", "machine": {"route": "machineId"}}`),
			`binds to capability "reboot", which the module doesn't declare`,
		},
		{
			"a capability on a fixed machine",
			panelBoundTo("echo", `{"kind": "capability", "module": "diagnostics", "capability": "echo", "machine": {"value": "other-machine"}}`),
			"binds to a fixed machine: a module's screen takes the machine from the page's route",
		},
		{
			"own metrics of a fixed machine",
			panelBoundTo("heartbeat", `{"kind": "metrics", "machine": {"value": "other-machine"}, "series": ["diagnostics.heartbeat"]}`),
			"binds to a fixed machine",
		},
		{
			"core metrics",
			panelBoundTo("cpu", `{"kind": "metrics", "machine": {"route": "machineId"}, "series": ["core.cpu_usage_ratio"]}`),
			`binds to series "core.cpu_usage_ratio", outside the module's own namespace "diagnostics"`,
		},
		{
			"another module's metrics among its own",
			panelBoundTo("mixed", `{"kind": "metrics", "machine": {"route": "machineId"}, "series": ["diagnostics.heartbeat", "docker.container_cpu_ratio"]}`),
			`binds to series "docker.container_cpu_ratio", outside the module's own namespace "diagnostics"`,
		},
		{
			"live samples of core metrics",
			panelFollowing("uptime", ownCapability, `{"topic": "metricSamples", "machine": {"route": "machineId"}, "series": ["core.uptime_seconds"]}`),
			`follows series "core.uptime_seconds", outside the module's own namespace "diagnostics"`,
		},
		{
			"machine state",
			panelFollowing("state", ownCapability, `{"topic": "machineState", "machine": {"route": "machineId"}}`),
			"follows machine state, which only core screens may",
		},
		{
			"another module's events",
			panelFollowing("events", ownCapability, `{"topic": "moduleEvents", "machine": {"route": "machineId"}, "module": "docker"}`),
			`follows the events of module "docker", not its own`,
		},
		{
			"every module's events",
			panelFollowing("events", ownCapability, `{"topic": "moduleEvents", "machine": {"route": "machineId"}}`),
			"follows the events of every module",
		},
		{
			"an event the module doesn't declare",
			panelFollowing("events", ownCapability, `{"topic": "moduleEvents", "machine": {"route": "machineId"}, "module": "diagnostics", "event": "container_died"}`),
			`follows event "container_died", which the module doesn't declare`,
		},
		{
			"own events of a fixed machine",
			panelFollowing("events", ownCapability, `{"topic": "moduleEvents", "machine": {"value": "other-machine"}, "module": "diagnostics"}`),
			"follows a fixed machine: a module's screen takes the machine from the page's route",
		},
		{
			"an internal panel type",
			`{"id": "tiles", "type": "hostTiles", "layout": {"span": 12}}`,
			`uses panel type "hostTiles", which only core screens may use`,
		},
	}
	validator := newTestValidator(test)
	ownPanel := panelBoundTo("own", ownCapability)
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			// One out-of-scope panel among valid ones rejects the whole
			// declaration, rather than serving the rest.
			declaration := declarationWithPanels(ownPanel, testCase.panel)
			checkRejected(test, moduleRejection(validator, declaration), testCase.wantReason)
		})
	}
}

// AC-7: every problem is reported, not just the first, so an author can fix
// them in one pass.
func TestEveryProblemInADeclarationIsReported(test *testing.T) {
	declaration := declarationWithPanels(
		panelBoundTo("version", `{"kind": "api", "operation": "getVersion"}`),
		panelFollowing("state", ownCapability, `{"topic": "machineState", "machine": {"route": "machineId"}}`),
	)
	validateError := moduleRejection(newTestValidator(test), declaration)
	checkRejected(test, validateError, `panel "version": binds to API operation`)
	checkRejected(test, validateError, `panel "state": follows machine state`)
}

// AC-7: core declarations bind to operations api/openapi.yaml defines and to
// known core series, and may name a fixed machine; anything else fails task
// check.
func TestCoreBindingsMustNameRealOperationsAndCoreSeries(test *testing.T) {
	validator := newTestValidator(test)
	operations := openAPIOperations(test)

	valid := declarationWithPanels(
		panelBoundTo("version", `{"kind": "api", "operation": "getVersion", "parameters": {"verbose": {"value": "no"}}}`),
		panelBoundTo("memory", `{"kind": "metrics", "machine": {"value": "fixed-machine"}, "series": ["core.memory_used_bytes", "core.memory_free_bytes"]}`),
		panelFollowing("temperature",
			`{"kind": "metrics", "machine": {"route": "machineId"}, "series": ["core.temperature_celsius"]}`,
			`{"topic": "metricSamples", "machine": {"route": "machineId"}, "series": ["core.temperature_celsius"]}`),
		panelFollowing("state", `{"kind": "api", "operation": "getVersion"}`, `{"topic": "machineState", "machine": {"value": "fixed-machine"}}`),
		panelFollowing("events", `{"kind": "api", "operation": "getVersion"}`, `{"topic": "moduleEvents", "machine": {"route": "machineId"}, "module": "diagnostics"}`),
		`{"id": "tiles", "type": "hostTiles", "layout": {"span": 12}}`,
	)
	if validateError := validator.validateCore(valid, operations); validateError != nil {
		test.Fatalf("a valid core declaration was rejected:\n%v", validateError)
	}

	cases := []struct {
		name, panel, wantReason string
	}{
		{
			"a misspelled operation",
			panelBoundTo("version", `{"kind": "api", "operation": "getVersions"}`),
			`binds to API operation "getVersions", which api/openapi.yaml doesn't define`,
		},
		{
			"an unknown core series",
			panelBoundTo("cpu", `{"kind": "metrics", "machine": {"route": "machineId"}, "series": ["core.cpu_usage_percent"]}`),
			`binds to series "core.cpu_usage_percent", which isn't a core series`,
		},
		{
			"live samples of a module's series",
			panelFollowing("heartbeat", `{"kind": "api", "operation": "getVersion"}`, `{"topic": "metricSamples", "machine": {"route": "machineId"}, "series": ["diagnostics.heartbeat"]}`),
			`follows series "diagnostics.heartbeat", which isn't a core series`,
		},
		{
			"a live topic without a binding",
			`{"id": "state", "type": "stat", "live": {"topic": "machineState", "machine": {"value": "fixed-machine"}}, "layout": {"span": 4}}`,
			"doesn't match the screen schema",
		},
		{
			"a module capability",
			panelBoundTo("echo", ownCapability),
			"binds to a module capability: core screens bind to API operations instead",
		},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			checkRejected(test, validator.validateCore(declarationWithPanels(testCase.panel), operations), testCase.wantReason)
		})
	}
}
