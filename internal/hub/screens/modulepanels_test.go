package screens

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"elohim/api"
	"elohim/extensions/agent/diagnostics"
	"elohim/sdk"
	"elohim/sdk/schema"
)

// Tests for spec m1/settings-screens, AC-2 and the declaration in AC-10. AC
// numbers refer to it, and "settled" to its Decision "Settled before building
// task c", unless they name another spec.

// fixturePanels returns the declaration of the fixture module, which uses all
// three places.
func fixturePanels(test *testing.T) []byte {
	test.Helper()
	declaration, readError := os.ReadFile("testdata/diagnostics.json")
	if readError != nil {
		test.Fatal(readError)
	}
	return declaration
}

// servedJSON returns what panels has for the UI, in the form of a declaration.
func servedJSON(test *testing.T, panels ModulePanels) map[string]any {
	test.Helper()
	encoded, encodeError := json.Marshal(map[string]any{"cards": panels.cards, "headerActions": panels.headerActions, "section": panels.section})
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	return decodedObject(test, encoded)
}

func decodedObject(test *testing.T, document []byte) map[string]any {
	test.Helper()
	var members map[string]any
	if decodeError := json.Unmarshal(document, &members); decodeError != nil {
		test.Fatalf("%v in %s", decodeError, document)
	}
	return members
}

// AC-2, settled: a module's panels are served in their places as it declared
// them, but for the module's ID and -- in front of every ID, those of details
// too, the title of the core's group, and the hub's own panel first in the
// section. What it says isn't escaped or rounded on the way.
func TestAModulesPanelsAreServedAsDeclared(test *testing.T) {
	served, validateError := newTestValidator(test).ValidateModule(fixturePanels(test), diagnosticsModule)
	if validateError != nil {
		test.Fatalf("the fixture module's declaration was rejected:\n%v", validateError)
	}
	if card := string(served.cards[0]); !strings.Contains(card, `"title":"Heartbeat <1>"`) || !strings.Contains(card, `"value":0.50`) {
		test.Errorf("the card is served as %s, want its text and numbers as they were", card)
	}

	origin := decodedObject(test, []byte(`{"id": "diagnostics--_origin", "type": "moduleOrigin", "title": "This module", "options": {"module": "diagnostics"},
		"binding": {"kind": "api", "operation": "listMachineModules", "parameters": {"id": {"route": "machineId"}}, "pointer": "/modules", "refetchIntervalSeconds": 15},
		"live": {"topic": "machineState", "machine": {"route": "machineId"}}, "layout": {"span": 12}}`))
	want := string(fixturePanels(test))
	for _, ownID := range []string{"latest-heartbeat", "round-trip", "self-test", "echo", "run", "test-events"} {
		want = strings.Replace(want, fmt.Sprintf(`"id": %q`, ownID), fmt.Sprintf(`"id": "diagnostics--%s"`, ownID), 1)
	}
	wantPanels := decodedObject(test, []byte(want))
	wantSection, _ := wantPanels["section"].(map[string]any)
	wantSection["id"], wantSection["group"] = "diagnostics--section", "Workloads"
	ownPanels, _ := wantSection["panels"].([]any)
	wantSection["panels"] = slices.Insert(ownPanels, 0, any(origin))
	if got := servedJSON(test, served); !reflect.DeepEqual(got, wantPanels) {
		test.Errorf("served\n%v\nwant\n%v", got, wantPanels)
	}
}

// Settled: the hub's own panel in a module's section passes the checks that the
// core's panels do, so its operation exists. Only the hub places it.
func TestTheOriginPanelIsTheHubsOwn(test *testing.T) {
	origin, encodeError := json.Marshal(originPanel("docker"))
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	validator := newTestValidator(test)
	corePanel := strings.Replace(string(origin), "docker--_origin", "origin", 1)
	if validateError := validator.validateCore(declarationWithPanels(corePanel), openAPIOperations(test)); validateError != nil {
		test.Errorf("the panel isn't one that the core could have:\n%v", validateError)
	}
	checkRejected(test, moduleRejection(validator, moduleDeclaration(corePanel)), `uses panel type "moduleOrigin", which only core screens may use`)
}

// panelWithID returns a panel within the fixture module's scope.
func panelWithID(id string) string { return panelBoundTo(id, ownCapability) }

// actionWithID returns a header action within the fixture module's scope.
func actionWithID(id string) string {
	return fmt.Sprintf(`{"id": %q, "type": "headerAction", "title": "Run", "binding": %s, "layout": {"span": 2}}`, id, ownCapability)
}

// panelsWithIDs returns count panels, or header actions, as a JSON list.
func panelsWithIDs(count int, panelOf func(id string) string) string {
	panels := make([]string, 0, count)
	for panelNumber := range count {
		panels = append(panels, panelOf(fmt.Sprintf("panel-%d", panelNumber)))
	}
	return "[" + strings.Join(panels, ",") + "]"
}

// AC-2, settled, and security.md: what a module may put where, how much of it,
// and under which IDs.
func TestModulePanelsKeepTheirPlaces(test *testing.T) {
	banner := fmt.Sprintf(`{"id": "problem", "type": "banner", "options": {"messagePointer": "/problem"}, "binding": %s, "layout": {"span": 12}}`, ownCapability)
	inSection := func(panels string) string {
		return fmt.Sprintf(`{"section": {"title": "Main", "group": "system", "panels": %s}}`, panels)
	}
	hourly := `{"id": "hourly", "type": "stat", "binding": {"kind": "metrics", "machine": {"route": "machineId"}, "series": ["diagnostics.heartbeat"], "range": "1h"}, "layout": {"span": 4}}`
	longestID := "a" + strings.Repeat("b", 29)
	validator := newTestValidator(test)
	for name, declaration := range map[string]string{
		"a banner in the section":            inSection("[" + banner + "]"),
		"a form as a card":                   fmt.Sprintf(`{"cards": [{"id": "run", "type": "form", "options": {"schema": {"type": "object", "properties": {}}}, "binding": %s, "layout": {"span": 4}}]}`, ownCapability),
		"as many cards as allowed":           fmt.Sprintf(`{"cards": %s}`, panelsWithIDs(3, panelWithID)),
		"as many header actions as allowed":  fmt.Sprintf(`{"headerActions": %s}`, panelsWithIDs(2, actionWithID)),
		"as many of its section's panels":    inSection(panelsWithIDs(63, panelWithID)),
		"an ID as long as allowed":           inSection("[" + panelWithID(longestID) + "]"),
		"a range of its own in the section":  inSection("[" + hourly + "]"),
		"an ID of the core's":                inSection("[" + panelWithID("current-values") + "]"),
		"an ID like one that the hub serves": inSection("[" + panelWithID("docker--section") + "]"),
	} {
		if validateError := moduleRejection(validator, []byte(declaration)); validateError != nil {
			test.Errorf("%s: rejected:\n%v", name, validateError)
		}
	}
	for name, testCase := range map[string]struct{ declaration, wantReason string }{
		"a banner as a card":             {fmt.Sprintf(`{"cards": [%s]}`, banner), `panel "problem": is a banner, which can't be a card on the Overview`},
		"a header action as a card":      {fmt.Sprintf(`{"cards": [%s]}`, actionWithID("run")), `panel "run": is a header action, which only headerActions holds`},
		"a header action in the section": {inSection("[" + actionWithID("run") + "]"), `panel "run": is a header action, which only headerActions holds`},
		"a panel among the actions":      {fmt.Sprintf(`{"headerActions": [%s]}`, panelWithID("value")), `panel "value": is of type "stat", and headerActions holds header actions only`},
		"a card too many":                {fmt.Sprintf(`{"cards": %s}`, panelsWithIDs(4, panelWithID)), "maxItems: got 4, want 3"},
		"a header action too many":       {fmt.Sprintf(`{"headerActions": %s}`, panelsWithIDs(3, actionWithID)), "maxItems: got 3, want 2"},
		"a panel too many":               {inSection(panelsWithIDs(64, panelWithID)), "maxItems: got 64, want 63"},
		"no cards":                       {`{"cards": []}`, "minItems: got 0, want 1"},
		"a section without panels":       {inSection(`[]`), "minItems: got 0, want 1"},
		"a section without a group":      {fmt.Sprintf(`{"section": {"title": "Main", "panels": [%s]}}`, panelWithID("own")), "missing property 'group'"},
		"a group that the core lacks":    {strings.Replace(inSection("["+panelWithID("own")+"]"), "system", "Elohim", 1), "'/section/group'"},
		"a section with an ID":           {strings.Replace(inSection("["+panelWithID("own")+"]"), `"title"`, `"id": "settings", "title"`, 1), "additional properties 'id' not allowed"},
		"a card with a range":            {fmt.Sprintf(`{"cards": [%s]}`, hourly), `panel "hourly": has a range of its own`},
		"an ID too long":                 {inSection("[" + panelWithID(longestID+"c") + "]"), "has an ID of 31 characters, over the limit of 30"},
		"a detail's ID too long":         {inSection("[" + chartOf("chart", `{}`, metricsOf("diagnostics.heartbeat"), detailsMember(detailOf(longestID+"c", metricsOf("diagnostics.heartbeat")))) + "]"), "has an ID of 31 characters, over the limit of 30"},
		"the ID of the hub's own panel":  {inSection("[" + panelWithID("_origin") + "]"), "does not match pattern"},
		"one ID in two places": {
			fmt.Sprintf(`{"cards": [%s], "headerActions": [%s]}`, panelWithID("own"), actionWithID("own")), `panel "own": another panel has the same ID`,
		},
		"the ID of a card's detail": {
			fmt.Sprintf(`{"cards": [%s], "headerActions": [%s]}`, chartOf("chart", `{}`, metricsOf("diagnostics.heartbeat"), detailsMember(detailOf("own", metricsOf("diagnostics.heartbeat")))), actionWithID("own")),
			`panel "own": another panel has the same ID`,
		},
	} {
		test.Run(name, func(test *testing.T) {
			checkRejected(test, moduleRejection(validator, []byte(testCase.declaration)), testCase.wantReason)
		})
	}
}

// Settled: the IDs that the hub gives a module's panels are no core panel's.
func TestCoreIDsAreNotThoseOfModules(test *testing.T) {
	const wantReason = `has "--" in its ID, which only the panels of modules do`
	chart := metricsOf("core.cpu_usage_ratio")
	validator := newTestValidator(test)
	operations := openAPIOperations(test)
	for name, declaration := range map[string][]byte{
		"panel":   declarationWithPanels(panelBoundTo("docker--echo", `{"kind": "api", "operation": "getVersion"}`)),
		"detail":  declarationWithPanels(chartOf("cpu", `{}`, chart, detailsMember(detailOf("docker--echo", chart)))),
		"section": []byte(strings.Replace(string(declarationWithPanels(hostListPanel)), `"id": "main"`, `"id": "docker--section"`, 1)),
	} {
		test.Run(name, func(test *testing.T) {
			checkRejected(test, validator.validateCore(declaration, operations), wantReason)
		})
	}
}

// Settled, and security.md: a module's panels are about the machine of the page:
// a binding, a detail's binding or a live topic that takes it from another
// parameter of the route is refused with that reason.
func TestModulePanelsAreAboutThePagesMachine(test *testing.T) {
	const otherRoute = `{"route": "id"}`
	heartbeat := metricsOf("diagnostics.heartbeat")
	elsewhere := func(panel string) string {
		return strings.Replace(panel, `{"route": "machineId"}`, otherRoute, 1)
	}
	validator := newTestValidator(test)
	for name, testCase := range map[string]struct{ panel, wantVerb string }{
		"metrics":      {elsewhere(panelBoundTo("own", heartbeat)), "binds to"},
		"a capability": {elsewhere(panelBoundTo("own", ownCapability)), "binds to"},
		"events":       {elsewhere(panelBoundTo("own", eventsOf("diagnostics", "test_event"))), "binds to"},
		"a detail":     {chartOf("chart", `{}`, heartbeat, detailsMember(elsewhere(detailOf("own", heartbeat)))), "binds to"},
		"a live topic": {panelFollowing("own", heartbeat, `{"topic": "moduleEvents", "machine": {"route": "id"}, "module": "diagnostics"}`), "follows"},
	} {
		test.Run(name, func(test *testing.T) {
			checkRejected(test, moduleRejection(validator, moduleDeclaration(testCase.panel)),
				fmt.Sprintf(`panel "own": %s the machine of the route parameter "id": a module's panels are about the machine of the page, which is "machineId"`, testCase.wantVerb))
		})
	}
}

// eventsOf returns the JSON of a binding to a module's events.
func eventsOf(moduleID, eventName string) string {
	return fmt.Sprintf(`{"kind": "moduleEvents", "module": %q, "event": %q, "machine": {"route": "machineId"}}`, moduleID, eventName)
}

// Settled: a module's panel binds to the module's own events, to all of them or
// to one that it declares, on the machine of the page. Core screens don't.
func TestPanelsBindToTheModulesOwnEvents(test *testing.T) {
	validator := newTestValidator(test)
	allEvents := `{"kind": "moduleEvents", "module": "diagnostics", "machine": {"route": "machineId"}}`
	for _, binding := range []string{eventsOf("diagnostics", "test_event"), allEvents} {
		if validateError := moduleRejection(validator, moduleDeclaration(panelBoundTo("events", binding))); validateError != nil {
			test.Errorf("a binding to the module's own events was rejected:\n%v", validateError)
		}
	}
	for name, testCase := range map[string]struct{ binding, wantReason string }{
		"another module's":     {eventsOf("docker", "test_event"), `binds to the events of module "docker", not its own`},
		"the agent's own":      {eventsOf("core", "series_limit_reached"), "doesn't match the screen schema"},
		"one it lacks":         {eventsOf("diagnostics", "container_died"), `binds to event "container_died", which the module doesn't declare`},
		"every module's":       {`{"kind": "moduleEvents", "machine": {"route": "machineId"}}`, "doesn't match the screen schema"},
		"of a fixed machine":   {strings.Replace(allEvents, `{"route": "machineId"}`, `{"value": "other-machine"}`, 1), "binds to a fixed machine"},
		"without a machine":    {`{"kind": "moduleEvents", "module": "diagnostics"}`, "doesn't match the screen schema"},
		"of an API's own kind": {strings.Replace(allEvents, `"kind"`, `"operation": "listModuleEvents", "kind"`, 1), "doesn't match the screen schema"},
	} {
		test.Run(name, func(test *testing.T) {
			checkRejected(test, moduleRejection(validator, moduleDeclaration(panelBoundTo("events", testCase.binding))), testCase.wantReason)
		})
	}
	checkRejected(test, validator.validateCore(declarationWithPanels(panelBoundTo("events", allEvents)), openAPIOperations(test)),
		`panel "events": binds to a module's events: core screens bind to API operations instead`)
}

// Settled: a table with a timePointer lists records over time, which have no
// name, state, reason or tiles; one without needs a name.
func TestTablesOfRecordsHaveATime(test *testing.T) {
	tableWith := func(member string) []byte {
		return moduleDeclaration(fmt.Sprintf(`{"id": "events", "type": "table", "options": {"itemName": "events", "idPointer": "/id"%s}, "binding": %s, "layout": {"span": 12}}`,
			member, eventsOf("diagnostics", "test_event")))
	}
	validator := newTestValidator(test)
	for _, member := range []string{`, "timePointer": "/time"`, `, "timePointer": "/time", "emptyMessage": "None.", "columns": []`, `, "namePointer": "/event", "statePointer": "/state"`} {
		if validateError := moduleRejection(validator, tableWith(member)); validateError != nil {
			test.Errorf("a table with%s was rejected:\n%v", member, validateError)
		}
	}
	for member, wantReason := range map[string]string{
		"": "missing property 'namePointer'",
		`, "timePointer": "/time", "namePointer": "/event"`:   "/options/namePointer'",
		`, "timePointer": "/time", "statePointer": "/state"`:  "/options/statePointer'",
		`, "timePointer": "/time", "reasonPointer": "/state"`: "/options/reasonPointer'",
		`, "timePointer": "/time", "tilesAllowed": true`:      "/options/tilesAllowed'",
		`, "timePointer": "time"`:                             "/options/timePointer'",
	} {
		checkRejected(test, moduleRejection(validator, tableWith(member)), wantReason)
	}
}

// Settled: a form declares what it shows of its capability's result, and may
// have no fields.
func TestFormsDeclareTheirResult(test *testing.T) {
	formWith := func(result string) []byte {
		return moduleDeclaration(fmt.Sprintf(`{"id": "run", "type": "form", "options": {"schema": {"type": "object", "properties": {}}, "result": %s}, "binding": %s, "layout": {"span": 6}}`,
			result, ownCapability))
	}
	validator := newTestValidator(test)
	for _, result := range []string{
		`[]`, `[{"label": "Size", "pointer": "/size", "unit": "bytes"}]`,
		`[{"label": "Result", "pointer": "/code", "valueNames": [{"value": true, "name": "Yes"}, {"value": 2, "name": "Two"}, {"value": "x", "name": "X"}]}]`,
	} {
		if validateError := moduleRejection(validator, formWith(result)); validateError != nil {
			test.Errorf("a form with the result %s was rejected:\n%v", result, validateError)
		}
	}
	for result, wantReason := range map[string]string{
		`[{"pointer": "/size"}]`:                                                                            "missing property 'label'",
		`[{"label": "Size", "pointer": "size"}]`:                                                            "does not match pattern",
		`[{"label": "Size", "pointer": "", "to": "/hosts"}]`:                                                "additional properties 'to' not allowed",
		`[{"label": "Size", "pointer": "", "valueNames": [{"value": null, "name": "None"}]}]`:               "/valueNames/0/value'",
		`[` + strings.Repeat(`{"label": "Size", "pointer": ""},`, 16) + `{"label": "Size", "pointer": ""}]`: "maxItems: got 17, want 16",
		`[{"label": "Size", "pointer": "", "valueNames": [` + strings.Repeat(`{"value": 1, "name": "One"},`, 16) + `{"value": 1, "name": "One"}]}]`: "maxItems: got 17, want 16",
		`[{"label": "Size", "pointer": "", "valueNames": [{"value": "` + strings.Repeat("x", 201) + `", "name": "Long"}]}]`:                         "maxLength: got 201, want 200",
	} {
		checkRejected(test, moduleRejection(validator, formWith(result)), wantReason)
	}
}

// Settled, and security.md: a character that hides or reorders text is refused
// wherever a module's document has text, and the reason names the place.
func TestHiddenCharactersAreRefused(test *testing.T) {
	const marker = "@"
	fields := `{"schema": {"type": "object", "properties": {"text": {"type": "string", "title": "@", "description": "@", "default": "@", "enum": ["@"], "pattern": "@"}}},
		"submitLabel": "@", "result": [{"label": "@", "pointer": "/@", "valueNames": [{"value": "@", "name": "@"}]}]}`
	form := fmt.Sprintf(`{"id": "form", "type": "form", "title": "@", "options": %s, "binding": %s, "layout": {"span": 6}}`, fields, ownCapability)
	chart := `{"id": "chart", "type": "chart", "options": {"names": {"diagnostics.heartbeat": "@"}, "labelKey": "kind", "labelValues": [{"value": "@", "name": "@"}], "thresholds": [{"value": 1, "severity": "warning", "label": "@"}]},
		"binding": {"kind": "metrics", "machine": {"route": "machineId"}, "series": ["diagnostics.heartbeat"], "labels": {"kind": "@"}}, "layout": {"span": 6},
		"details": [{"id": "detail", "title": "@", "binding": {"kind": "metrics", "machine": {"route": "machineId"}, "series": ["diagnostics.heartbeat"]}}]}`
	table := fmt.Sprintf(`{"id": "table", "type": "table", "options": {"itemName": "@", "emptyMessage": "@", "idPointer": "/id", "timePointer": "/time", "columns": [{"label": "@", "pointer": "/@"}]},
		"binding": %s, "layout": {"span": 12}}`, eventsOf("diagnostics", "test_event"))
	action := strings.Replace(actionWithID("action"), `"Run"`, `"@"`, 1)
	declaration := fmt.Sprintf(`{"cards": [%s], "headerActions": [%s], "section": {"title": "@", "group": "host", "panels": [%s, %s]}}`, chart, action, form, table)
	validator := newTestValidator(test)
	if validateError := moduleRejection(validator, []byte(declaration)); validateError != nil {
		test.Fatalf("the declaration was rejected without any:\n%v", validateError)
	}
	parts := strings.Split(declaration, marker)
	for partIndex := 1; partIndex < len(parts); partIndex++ {
		before, after := strings.Join(parts[:partIndex], marker), strings.Join(parts[partIndex:], marker)
		checkRejected(test, moduleRejection(validator, []byte(before+`a\u202eb`+after)), "holds the character U+202E, which can't be shown")
	}
	for text, wantCharacter := range map[string]string{`\u200b`: "U+200B", `\n`: "U+000A", `\u2028`: "U+2028", `\ufffd`: "U+FFFD", "\xff": "U+FFFD", `\ud800`: "U+FFFD"} {
		checkRejected(test, moduleRejection(validator, []byte(strings.Replace(declaration, `"title": "@", "group"`, `"title": "`+text+`", "group"`, 1))),
			fmt.Sprintf(`the text at "/section/title" holds the character %s`, wantCharacter))
	}
}

// Settled: the reason for a rejection quotes a module without its hidden
// characters: they are escaped, or spaces. Only the hub's own lines break.
func TestRejectionReasonsHaveNoHiddenCharacters(test *testing.T) {
	validator := newTestValidator(test)
	for _, hidden := range []string{`\u202e`, `\n`, `\u200b`, "\u202e"} {
		reason := moduleRejection(validator, []byte(`{"a`+hidden+`- forged": 1}`)).Error()
		for lineNumber, line := range strings.Split(reason, "\n") {
			if strings.HasPrefix(line, "- forged") || strings.ContainsFunc(line, sdk.IsForbiddenTextCharacter) {
				test.Errorf("line %d of the reason is %q, want nothing hidden in it", lineNumber, line)
			}
		}
	}
	if reason := shownReason(errors.New("first\nsec\u202eond\x00\xff")).Error(); reason != "first\nsec ond  " {
		test.Errorf("the reason is shown as %q", reason)
	}
}

// security.md: every panel type is either one of ARCHITECTURE.md §8's public
// ones or refused to modules, so that a new one is never a module's by accident.
func TestEveryOtherPanelTypeIsInternal(test *testing.T) {
	var document struct {
		Definitions struct {
			PanelType struct {
				Enum []string `json:"enum"`
			}
		} `json:"$defs"`
	}
	if decodeError := json.Unmarshal(api.ScreenSchema(), &document); decodeError != nil {
		test.Fatal(decodeError)
	}
	publicTypes := map[string]struct{}{"summaryStrip": {}, "table": {}, "stat": {}, "chart": {}, "form": {}, "banner": {}, "code": {}, "headerAction": {}}
	if len(document.Definitions.PanelType.Enum) <= len(publicTypes) {
		test.Fatalf("the schema's panel types are %v", document.Definitions.PanelType.Enum)
	}
	for _, panelType := range document.Definitions.PanelType.Enum {
		_, isPublic := publicTypes[panelType]
		if typeError := (moduleRules{module: diagnosticsModule}).checkPanelType(panelType); (typeError == nil) != isPublic {
			test.Errorf("panel type %q: %v, want it public: %v", panelType, typeError, isPublic)
		}
	}
}

// formFields are what a form's fields and a capability's input have in common.
type formFields struct {
	Properties map[string]struct {
		Type      string   `json:"type"`
		MinLength *int     `json:"minLength"`
		MaxLength *int     `json:"maxLength"`
		Minimum   *float64 `json:"minimum"`
		Maximum   *float64 `json:"maximum"`
	} `json:"properties"`
	Required []string `json:"required"`
}

// diagnosticsPanel is what the tests read of a panel that diagnostics declares.
type diagnosticsPanel struct {
	ID      string  `json:"id"`
	Type    string  `json:"type"`
	Binding binding `json:"binding"`
	Live    struct {
		Topic  string   `json:"topic"`
		Event  string   `json:"event"`
		Series []string `json:"series"`
	} `json:"live"`
	Options json.RawMessage `json:"options"`
}

// formOptions is what the tests read of a form's options.
type formOptions struct {
	Schema formFields `json:"schema"`
	// Result is nil for a form that shows its result as JSON.
	Result []struct {
		Label      string `json:"label"`
		Pointer    string `json:"pointer"`
		ValueNames []struct {
			Value any    `json:"value"`
			Name  string `json:"name"`
		} `json:"valueNames"`
	} `json:"result"`
}

// formOptionsOf returns the options of a panel of diagnostics that is a form.
func formOptionsOf(test *testing.T, form diagnosticsPanel) formOptions {
	test.Helper()
	var options formOptions
	if decodeError := json.Unmarshal(form.Options, &options); decodeError != nil {
		test.Fatal(decodeError)
	}
	return options
}

// diagnosticsPanels returns the panels that diagnostics declares, as the hub
// serves them, and its capabilities by name. It fails the test if the hub refuses
// the declaration.
func diagnosticsPanels(test *testing.T) (ModulePanels, map[string]sdk.Capability) {
	test.Helper()
	description, describeError := diagnostics.New(diagnostics.Options{})().Describe(test.Context())
	if describeError != nil {
		test.Fatal(describeError)
	}
	contract, contractError := schema.CheckDescription(description)
	if contractError != nil {
		test.Fatal(contractError)
	}
	scope := Module{ID: description.ID, Capabilities: map[string]Capability{}, Events: contract.Events}
	capabilities := map[string]sdk.Capability{}
	for _, capability := range description.Capabilities {
		scope.Capabilities[capability.Name] = Capability{ReadOnly: capability.ReadOnly}
		capabilities[capability.Name] = capability
	}
	served, validateError := newTestValidator(test).ValidateModule(description.Panels, scope)
	if validateError != nil {
		test.Fatalf("the declaration of diagnostics was rejected:\n%v", validateError)
	}
	return served, capabilities
}

// diagnosticsSection returns the title, the group and the panels of the section
// that diagnostics declares, as the hub serves it, and its capabilities by name.
// It fails the test if the hub refuses the declaration or there is more in it.
func diagnosticsSection(test *testing.T) (title, group string, panels []diagnosticsPanel, capabilities map[string]sdk.Capability) {
	test.Helper()
	served, capabilities := diagnosticsPanels(test)
	if len(served.cards) != 0 || len(served.headerActions) != 0 {
		test.Errorf("%d cards and %d header actions, want only a section", len(served.cards), len(served.headerActions))
	}
	var section struct {
		Title  string             `json:"title"`
		Group  string             `json:"group"`
		Panels []diagnosticsPanel `json:"panels"`
	}
	if decodeError := json.Unmarshal(served.section, &section); decodeError != nil {
		test.Fatal(decodeError)
	}
	return section.Title, section.Group, section.Panels, capabilities
}

// AC-10, settled: what diagnostics declares passes the hub's check of it: a
// section in the group Host with a form for each of its capabilities, whose
// fields are those of the capability's input, with the same limits; its
// heartbeat over a fixed hour, live; and its test events, live.
func TestDiagnosticsDeclaresItsSection(test *testing.T) {
	title, group, panels, capabilities := diagnosticsSection(test)
	if title != "Diagnostics" || group != "Host" {
		test.Errorf("the section is %q in %q, want Diagnostics in Host", title, group)
	}
	panelTexts := make([]string, 0, len(panels))
	for _, declared := range panels {
		source, live := declared.Binding, declared.Live
		panelTexts = append(panelTexts, strings.Join(strings.Fields(fmt.Sprint(declared.ID, " ", declared.Type, " ",
			source.Capability, source.Event, strings.Join(source.Series, ","), " ", source.Range, " ",
			live.Topic, " ", live.Event, strings.Join(live.Series, ","))), " "))
		if declared.Type != "form" {
			continue
		}
		var input formFields
		if decodeError := json.Unmarshal(capabilities[source.Capability].InputSchema, &input); decodeError != nil {
			test.Fatal(decodeError)
		}
		fields := formOptionsOf(test, declared).Schema
		// Without fields one has an empty object and the other none.
		if len(fields.Properties)+len(input.Properties) > 0 && !reflect.DeepEqual(fields, input) {
			test.Errorf("the form for %s has the fields %+v, want those of its input, %+v", source.Capability, fields, input)
		}
	}
	heartbeat := "diagnostics." + diagnostics.HeartbeatSeries
	checkIDs(test, "the panels", panelTexts, []string{
		"diagnostics--_origin moduleOrigin machineState",
		"diagnostics--echo form echo",
		"diagnostics--round-trip form round_trip",
		"diagnostics--self-test form self_test",
		"diagnostics--send-test-event form emit_test_event",
		"diagnostics--heartbeat chart " + heartbeat + " 1h metricSamples " + heartbeat,
		"diagnostics--test-events table " + diagnostics.TestEvent + " moduleEvents " + diagnostics.TestEvent,
	})
}

// AC-10, settled: echo shows the text and the note that came back, and the
// self-test its outcome and its last stage in words, and its reason. The round
// trip and the test event show nothing of their result, which isn't for reading.
// Every pointer is to a field that the capability's result has, and there are
// words for every value of one that has a fixed set.
func TestDiagnosticsShowsTheResultsOfItsForms(test *testing.T) {
	_, _, panels, capabilities := diagnosticsSection(test)
	shown := map[string][]string{}
	for _, declared := range panels {
		if declared.Type != "form" {
			continue
		}
		capability, result := declared.Binding.Capability, formOptionsOf(test, declared).Result
		if result == nil {
			test.Errorf("the form for %s shows its result as JSON", capability)
		}
		var output struct {
			Properties map[string]struct {
				Type string `json:"type"`
				Enum []any  `json:"enum"`
			} `json:"properties"`
		}
		if decodeError := json.Unmarshal(capabilities[capability].OutputSchema, &output); decodeError != nil {
			test.Fatal(decodeError)
		}
		for _, field := range result {
			property, isInResult := output.Properties[strings.TrimPrefix(field.Pointer, "/")]
			if !isInResult {
				test.Errorf("%s shows %s, which its result doesn't have", capability, field.Pointer)
			}
			wantValues := property.Enum
			if property.Type == "boolean" {
				wantValues = []any{true, false}
			}
			var values []any
			texts := []string{field.Label + " " + field.Pointer}
			for _, valueName := range field.ValueNames {
				values = append(values, valueName.Value)
				texts = append(texts, fmt.Sprintf("%v is %s", valueName.Value, valueName.Name))
			}
			if !reflect.DeepEqual(values, wantValues) {
				test.Errorf("%s has words for the values %v of %s, want them for %v", capability, values, field.Pointer, wantValues)
			}
			shown[capability] = append(shown[capability], strings.Join(texts, ", "))
		}
	}
	want := map[string][]string{
		diagnostics.CapabilityEcho: {"Text /text", "Note /note"},
		diagnostics.CapabilitySelfTest: {
			"Result /succeeded, true is Succeeded, false is Failed",
			"Last stage /stage, locateExecutable is Finding the agent's program, start is Starting it, handshake is Connecting to it, " +
				"describe is Asking what it is, echo is Running an echo",
			"Reason /reason",
		},
	}
	if !reflect.DeepEqual(shown, want) {
		test.Errorf("the forms show %q, want %q", shown, want)
	}
}

// AC-10, settled: the test events are a list of records, with the time first and
// the message in a column, that says so while there are none. The chart names its
// series.
func TestDiagnosticsNamesItsEventsAndItsHeartbeat(test *testing.T) {
	_, _, panels, _ := diagnosticsSection(test)
	options := map[string]any{}
	for _, declared := range panels {
		if declared.Type == "table" || declared.Type == "chart" {
			options[declared.Type] = decodedObject(test, declared.Options)
		}
	}
	want := decodedObject(test, []byte(`{
		"table": {"itemName": "test events", "emptyMessage": "No test events yet.", "idPointer": "/id", "timePointer": "/time",
			"columns": [{"label": "Message", "pointer": "/summary"}]},
		"chart": {"names": {"diagnostics.heartbeat_count": "Collections since the module started"}}}`))
	if !reflect.DeepEqual(options, want) {
		test.Errorf("the options are %v, want %v", options, want)
	}
}
