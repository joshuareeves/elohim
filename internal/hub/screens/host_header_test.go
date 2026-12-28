package screens

import (
	"fmt"
	"strings"
	"testing"
)

// Tests for spec m1/host-screens, AC-7 and AC-11: what the host page needs of
// the declaration format.

// headerPanel is the header of a host's page.
const headerPanel = `{"id": "header", "type": "hostHeader", "binding": {"kind": "api", "operation": "getMachine", "parameters": {"id": {"route": "machineId"}}}, "layout": {"span": 12}}`

// bannersPanel is what is wrong with a host.
const bannersPanel = `{"id": "problems", "type": "hostBanners", "binding": {"kind": "api", "operation": "getMachine"}, "layout": {"span": 12}}`

// enrollmentPanel is a host's enrollment banner, and issuePanel its Issue new
// token (task h).
const (
	enrollmentPanel = `{"id": "enrollment", "type": "hostEnrollment", "binding": {"kind": "api", "operation": "getMachine"}, "layout": {"span": 12}}`
	issuePanel      = `{"id": "token", "type": "hostToken", "binding": {"kind": "api", "operation": "getMachine"}, "layout": {"span": 12}}`
)

// actionPanel is a button for a page's header.
const actionPanel = `{"id": "action", "type": "headerAction", "title": "Add host", "options": {"action": {"label": "Add host", "to": "/hosts/new"}}, "layout": {"span": 12}}`

// formStoring returns a form for values that the hub stores, with options'
// stored member as given.
func formStoring(stored string) string {
	return fmt.Sprintf(`{"id": "settings", "type": "form", "options": {"schema": {"type": "object", "properties": {"chipColor": {"type": "string", "title": "Chip color"}}}, "stored": %s},
		"binding": {"kind": "api", "operation": "getMachine", "parameters": {"id": {"route": "machineId"}}}, "layout": {"span": 12}}`, stored)
}

// settingsPanel is a host's settings, with everything that a form for stored
// values can have.
var settingsPanel = formStoring(`{"operation": "changeMachine", "parameters": {"id": {"route": "machineId"}}, "conflict": {"field": "chipColor", "message": "Taken."}, "choices": {"chipColor": {
	"none": {"label": "Any", "standsForPointer": "/chipColor"}, "options": [{"value": "aqua", "label": "Aqua", "swatch": "aqua"}]}}}`)

// objectScreen returns a declaration of an object's page with the given
// header, JSON of banners and panel of its one section.
func objectScreen(header, banners, sectionPanel string) []byte {
	return fmt.Appendf(nil, `{"id": "host", "title": "Host", "object": {"header": %s, "banners": [%s], "namePointer": "/displayName",
		"list": {"label": "Hosts", "to": "/hosts"}, "listPage": {"label": "Overview", "to": "/"}, "notFoundMessage": "Not found."},
		"sections": [{"id": "main", "title": "Main", "group": "System", "panels": [%s]}]}`, header, banners, sectionPanel)
}

// withHeaderActions returns a page of objectScreen's with these header actions of
// its own, as JSON.
func withHeaderActions(actions string) []byte {
	return []byte(strings.Replace(string(objectScreen(headerPanel, bannersPanel, settingsPanel)), `"namePointer"`, `"headerActions": [`+actions+`], "namePointer"`, 1))
}

func TestAnObjectsPageIsAccepted(test *testing.T) {
	validator := newTestValidator(test)
	if validateError := validator.validateCore(objectScreen(headerPanel, bannersPanel, settingsPanel), openAPIOperations(test)); validateError != nil {
		test.Errorf("a valid page of an object was rejected:\n%v", validateError)
	}
	// Task h: the enrollment banner among the banners, and Issue new token in a section.
	declaration := objectScreen(headerPanel, bannersPanel+","+enrollmentPanel, settingsPanel+","+issuePanel)
	if validateError := validator.validateCore(declaration, openAPIOperations(test)); validateError != nil {
		test.Errorf("a host's page with its enrollment banner and Issue new token was rejected:\n%v", validateError)
	}
	// m1/settings-screens AC-2: where a page's header actions go.
	if validateError := validator.validateCore(withHeaderActions(actionPanel), openAPIOperations(test)); validateError != nil {
		test.Errorf("a page with a header action was rejected:\n%v", validateError)
	}
}

// The header and the banners are held to the same rules as a section's panels.
func TestAnObjectsPageIsChecked(test *testing.T) {
	cases := []struct {
		name        string
		declaration []byte
		wantReason  string
	}{
		{"a header bound to an unknown operation", objectScreen(`{"id": "header", "type": "hostHeader", "binding": {"kind": "api", "operation": "getNothing"}, "layout": {"span": 12}}`, "", settingsPanel), `panel "header": binds to API operation "getNothing"`},
		{"a header without a binding", objectScreen(`{"id": "header", "type": "hostHeader", "layout": {"span": 12}}`, "", settingsPanel), "missing property 'binding'"},
		{"banners without a binding", objectScreen(headerPanel, `{"id": "problems", "type": "hostBanners", "layout": {"span": 12}}`, settingsPanel), "missing property 'binding'"},
		{"an enrollment banner without a binding", objectScreen(headerPanel, `{"id": "enrollment", "type": "hostEnrollment", "layout": {"span": 12}}`, settingsPanel), "missing property 'binding'"},
		{"Issue new token with options", objectScreen(headerPanel, "", settingsPanel+","+strings.Replace(issuePanel, `"layout"`, `"options": {"platform": "linux"}, "layout"`, 1)), "additional properties 'platform' not allowed"},
		{"a header action in a section", objectScreen(headerPanel, "", actionPanel), `panel "action": is a header action, which an object's page shows only from headerActions`},
		{"a header action among the banners", objectScreen(headerPanel, actionPanel, settingsPanel), `panel "action": is a header action, which an object's page shows only from headerActions`},
		{"another panel among the header actions", withHeaderActions(issuePanel), `and headerActions holds header actions only`},
		{"a header action with the ID of a section's panel", withHeaderActions(strings.Replace(actionPanel, `"id": "action"`, `"id": "settings"`, 1)), `panel "settings": another panel has the same ID`},
		{"a banner with the ID of a section's panel", objectScreen(headerPanel, settingsPanel, settingsPanel), `panel "settings": another panel has the same ID`},
		{"a banner with the header's ID", objectScreen(headerPanel, headerPanel, settingsPanel), `panel "header": another panel has the same ID`},
	}
	validator := newTestValidator(test)
	operations := openAPIOperations(test)
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			checkRejected(test, validator.validateCore(testCase.declaration, operations), testCase.wantReason)
		})
	}
}

// security.md: a module's screen isn't the page of an object, whatever it's
// made of, and its internal panels aren't a module's to use.
func TestModulesCannotDeclareAnObjectsPage(test *testing.T) {
	validator := newTestValidator(test)
	ownHeader := panelBoundTo("header", ownCapability)
	checkRejected(test, moduleRejection(validator, objectScreen(ownHeader, "", panelBoundTo("own", ownCapability))), "'object'")

	internalPanels := []struct {
		panelType   string
		declaration string
	}{
		{"hostHeader", headerPanel},
		{"hostBanners", bannersPanel},
		{"hostEnrollment", enrollmentPanel},
		{"hostToken", issuePanel},
		{"releaseStatus", `{"id": "release", "type": "releaseStatus", "binding": {"kind": "api", "operation": "getRelease"}, "layout": {"span": 12}}`},
		{"zoneList", `{"id": "zones", "type": "zoneList", "binding": {"kind": "api", "operation": "listZones"}, "layout": {"span": 12}}`},
		{"zoneHeader", `{"id": "header", "type": "zoneHeader", "binding": {"kind": "api", "operation": "getZone"}, "layout": {"span": 12}}`},
		{"zoneChip", `{"id": "chip", "type": "zoneChip", "layout": {"span": 12}}`},
		{"developerMode", `{"id": "developer-mode", "type": "developerMode", "binding": {"kind": "api", "operation": "getSettings"}, "layout": {"span": 12}}`},
		{"hubBackup", `{"id": "back-up", "type": "hubBackup", "binding": {"kind": "api", "operation": "getBackups"}, "layout": {"span": 12}}`},
		{"hubRestore", `{"id": "restore", "type": "hubRestore", "binding": {"kind": "api", "operation": "getBackups"}, "layout": {"span": 12}}`},
		{"restoreNotice", `{"id": "restore-notice", "type": "restoreNotice", "binding": {"kind": "api", "operation": "getRestoreNotice"}, "layout": {"span": 12}}`},
		{"hostModules", `{"id": "modules", "type": "hostModules", "binding": {"kind": "api", "operation": "listMachineModules", "parameters": {"id": {"route": "machineId"}}}, "layout": {"span": 12}}`},
	}
	for _, internalPanel := range internalPanels {
		wantReason := fmt.Sprintf("uses panel type %q, which only core screens may use", internalPanel.panelType)
		checkRejected(test, moduleRejection(validator, moduleDeclaration(internalPanel.declaration)), wantReason)
	}
}

// AC-11: where a form stores its values, and what it offers, has to exist.
func TestFormsForStoredValuesAreChecked(test *testing.T) {
	cases := []struct {
		name        string
		declaration []byte
		wantReason  string
	}{
		{"an unknown operation", objectScreen(headerPanel, "", formStoring(`{"operation": "changeNothing"}`)), `panel "settings": stores its values with API operation "changeNothing", which api/openapi.yaml doesn't define`},
		{"no operation", objectScreen(headerPanel, "", formStoring(`{}`)), "missing property 'operation'"},
		{"an operation that reads", objectScreen(headerPanel, "", formStoring(`{"operation": "getMachine"}`)), `panel "settings": stores its values with API operation "getMachine", which is a get, not a patch`},
		{"an operation that adds", objectScreen(headerPanel, "", formStoring(`{"operation": "registerMachine"}`)), `panel "settings": stores its values with API operation "registerMachine", which is a post, not a patch`},
		{"a conflict at another form's field", objectScreen(headerPanel, "", formStoring(`{"operation": "changeMachine", "conflict": {"field": "address", "message": "Taken."}}`)), `panel "settings": says a conflict at "address", which isn't one of its fields`},
		{"a second form on the page", objectScreen(headerPanel, "", settingsPanel+","+strings.Replace(settingsPanel, `"id": "settings"`, `"id": "more"`, 1)), `panel "more": is a second form for stored values beside "settings", and a page saves one at a time`},
		{"a second form among the banners", objectScreen(headerPanel, strings.Replace(settingsPanel, `"id": "settings"`, `"id": "banner"`, 1), settingsPanel), `panel "settings": is a second form for stored values beside "banner", and a page saves one at a time`},
		{"choices for another form's field", objectScreen(headerPanel, "", formStoring(`{"operation": "changeMachine", "choices": {"color": {"options": [{"value": "aqua", "label": "Aqua"}]}}}`)), `panel "settings": has choices for "color", which isn't one of its fields`},
		{"a swatch that isn't an identity color", objectScreen(headerPanel, "", formStoring(`{"operation": "changeMachine", "choices": {"chipColor": {"options": [{"value": "red", "label": "Red", "swatch": "down"}]}}}`)), "/swatch'"},
		{"a second form in the section of a page without an object", declarationWithPanels(settingsPanel, strings.Replace(settingsPanel, `"id": "settings"`, `"id": "more"`, 1)), `panel "more": is a second form for stored values beside "settings", and a page saves one at a time`},
	}
	validator := newTestValidator(test)
	operations := openAPIOperations(test)
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			checkRejected(test, validator.validateCore(testCase.declaration, operations), testCase.wantReason)
		})
	}
}

// m1/settings-screens, AC-3 (Decisions, "How Settings is built"): a form for
// stored values may stand on any core screen, one in each section.
func TestEverySectionOfACoreScreenMayHaveAFormForStoredValues(test *testing.T) {
	second := strings.Replace(settingsPanel, `"id": "settings"`, `"id": "more"`, 1)
	sections := fmt.Sprintf(`"sections": [{"id": "main", "title": "Main", "panels": [%s]}, {"id": "other", "title": "Other", "panels": [%s]}]`, settingsPanel, second)
	declarations := map[string]string{
		"a page without an object": `{"id": "settings", "title": "Settings", ` + sections + `}`,
		"the page of an object":    strings.Split(string(objectScreen(headerPanel, bannersPanel, settingsPanel)), `"sections"`)[0] + sections + `}`,
	}
	validator := newTestValidator(test)
	operations := openAPIOperations(test)
	for name, declaration := range declarations {
		if validateError := validator.validateCore([]byte(declaration), operations); validateError != nil {
			test.Errorf("%s with a form in each of two sections was rejected:\n%v", name, validateError)
		}
	}
}

// fetchedZones returns a form for stored values whose field gets its choices from
// an operation, with other members of the stored form after it.
func fetchedZones(fieldName, operation, others string) string {
	return formStoring(fmt.Sprintf(`{"operation": "changeMachine", "fetchedChoices": {%q: {"operation": %q, "listPointer": "/zones", "valuePointer": "/id", "labelPointer": "/name",
		"mark": {"pointer": "/exposed", "text": "(exposed)"}, "storedItemPointer": "/zone", "noneLabel": "No zone", "emptyHint": "None yet."}}%s}`, fieldName, operation, others))
}

// m1/settings-screens, AC-6 (Decisions, "The zone field"): the choices of a form
// for stored values may come from a GET operation, for core screens.
func TestAFormsChoicesMayComeFromAReadOperation(test *testing.T) {
	validator := newTestValidator(test)
	operations := openAPIOperations(test)
	if validateError := validator.validateCore(objectScreen(headerPanel, "", fetchedZones("chipColor", "listZones", "")), operations); validateError != nil {
		test.Errorf("a form with fetched choices was rejected:\n%v", validateError)
	}
	cases := []struct {
		name       string
		form       string
		wantReason string
	}{
		{"an unknown operation", fetchedZones("chipColor", "listNothing", ""), `panel "settings": fetches choices with API operation "listNothing", which api/openapi.yaml doesn't define`},
		{"an operation that writes", fetchedZones("chipColor", "createZone", ""), `panel "settings": fetches choices with API operation "createZone", which is a post, not a get`},
		{"an operation that takes parameters", fetchedZones("chipColor", "getZone", ""), `panel "settings": fetches choices with API operation "getZone", which takes parameters`},
		{"another form's field", fetchedZones("color", "listZones", ""), `panel "settings": fetches choices for "color", which isn't one of its fields`},
		{"a field that has choices", fetchedZones("chipColor", "listZones", `, "choices": {"chipColor": {"options": [{"value": "aqua", "label": "Aqua"}]}}`), `panel "settings": fetches choices for "chipColor", which has choices already`},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			checkRejected(test, validator.validateCore(objectScreen(headerPanel, "", testCase.form), operations), testCase.wantReason)
		})
	}
}

// m2/accounts-and-sessions, AC-18 (Decisions, "The form gets the list field"):
// a field of a form for stored values may hold a list, for core screens.
func TestAFieldOfAFormForStoredValuesMayHoldAList(test *testing.T) {
	validator := newTestValidator(test)
	operations := openAPIOperations(test)
	listIn := func(fieldName, others string) string {
		return formStoring(fmt.Sprintf(`{"operation": "changeMachine", "lists": {%q: {"default": ["aqua"]}}%s}`, fieldName, others))
	}
	if validateError := validator.validateCore(objectScreen(headerPanel, "", listIn("chipColor", "")), operations); validateError != nil {
		test.Errorf("a form with a list was rejected:\n%v", validateError)
	}
	const (
		choicesOption        = `, "choices": {"chipColor": {"options": [{"value": "aqua", "label": "Aqua"}]}}`
		fetchedChoicesOption = `, "fetchedChoices": {"chipColor": {"operation": "listZones", "listPointer": "/zones", "valuePointer": "/id", "labelPointer": "/name", "noneLabel": "None", "emptyHint": "None yet."}}`
		hasChoicesReason     = `panel "settings": holds a list in "chipColor", which has choices already`
	)
	// listInField has a list in a field with the given type and options after it.
	listInField := func(fieldType, otherOptions string) string {
		return strings.Replace(listIn("chipColor", ""), `"type": "string", "title": "Chip color"`,
			fmt.Sprintf(`"type": %q, "title": "Chip color", "description": "A color."%s`, fieldType, otherOptions), 1)
	}
	if validateError := validator.validateCore(objectScreen(headerPanel, "", listInField("string", "")), operations); validateError != nil {
		test.Errorf("a list in a field with a description was rejected:\n%v", validateError)
	}
	cases := []struct {
		name       string
		form       string
		wantReason string
	}{
		{"a field of another type", listInField("boolean", ""), `panel "settings": holds a list in "chipColor", which is of type "boolean", not a string`},
		{"a required field", strings.Replace(listIn("chipColor", ""), `"properties"`, `"required": ["chipColor"], "properties"`, 1), `panel "settings": holds a list in "chipColor", which is required, while an empty list is a value`},
		{"a field with an enum", listInField("string", `, "enum": ["aqua"]`), `panel "settings": holds a list in "chipColor", whose "enum" is for a single value`},
		{"a field with a default", listInField("string", `, "default": "aqua"`), `holds a list in "chipColor", whose "default" is for a single value`},
		{"a field with a minimum length", listInField("string", `, "minLength": 2`), `holds a list in "chipColor", whose "minLength" is for a single value`},
		{"a field with a maximum length", listInField("string", `, "maxLength": 20`), `holds a list in "chipColor", whose "maxLength" is for a single value`},
		{"a field with a pattern", listInField("string", `, "pattern": "^a"`), `holds a list in "chipColor", whose "pattern" is for a single value`},
		{"a field with a minimum", listInField("string", `, "minimum": 1`), `holds a list in "chipColor", whose "minimum" is for a single value`},
		{"a field with a maximum", listInField("string", `, "maximum": 9`), `holds a list in "chipColor", whose "maximum" is for a single value`},
		{"another form's field", listIn("color", ""), `panel "settings": holds a list in "color", which isn't one of its fields`},
		{"a field that has choices", listIn("chipColor", choicesOption), hasChoicesReason},
		{"a field that fetches choices", listIn("chipColor", fetchedChoicesOption), hasChoicesReason},
		{"a list without a default", formStoring(`{"operation": "changeMachine", "lists": {"chipColor": {}}}`), "missing property 'default'"},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			checkRejected(test, validator.validateCore(objectScreen(headerPanel, "", testCase.form), operations), testCase.wantReason)
		})
	}
	moduleForm := strings.Replace(listIn("chipColor", ""), `"binding": {"kind": "api", "operation": "getMachine", "parameters": {"id": {"route": "machineId"}}}`, `"binding": `+ownCapability, 1)
	checkRejected(test, moduleRejection(validator, moduleDeclaration(moduleForm)), `panel "settings": stores its values with API operation "changeMachine", which only core screens may`)
}

// AC-11 and security.md: only core screens may bind a form to an operation
// that writes.
func TestModulesCannotStoreValuesInTheHub(test *testing.T) {
	validator := newTestValidator(test)
	const formOf = `{"id": "settings", "type": "form", "options": {"schema": {"type": "object", "properties": {"displayName": {"type": "string", "title": "Name"}}}%s}, "binding": %s, "layout": {"span": 12}}`
	ownForm := fmt.Sprintf(formOf, "", ownCapability)
	if validateError := moduleRejection(validator, moduleDeclaration(ownForm)); validateError != nil {
		test.Fatalf("a module's form for its own capability was rejected:\n%v", validateError)
	}
	storingForm := fmt.Sprintf(formOf, `, "stored": {"operation": "changeMachine", "parameters": {"id": {"route": "machineId"}}}`, ownCapability)
	checkRejected(test, moduleRejection(validator, moduleDeclaration(storingForm)), `panel "settings": stores its values with API operation "changeMachine", which only core screens may`)
}
