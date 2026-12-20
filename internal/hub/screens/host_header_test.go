package screens

import (
	"fmt"
	"testing"
)

// Tests for spec m1/host-screens, AC-7: what the host page needs of the
// declaration format.

// headerPanel is the header of a host's page.
const headerPanel = `{"id": "header", "type": "hostHeader", "binding": {"kind": "api", "operation": "getMachine", "parameters": {"id": {"route": "machineId"}}}, "layout": {"span": 12}}`

// bannersPanel is what is wrong with a host.
const bannersPanel = `{"id": "problems", "type": "hostBanners", "binding": {"kind": "api", "operation": "getMachine"}, "layout": {"span": 12}}`

// notePanel is a panel for a section that isn't built yet.
const notePanel = `{"id": "note", "type": "note", "options": {"text": "Comes next."}, "layout": {"span": 12}}`

// actionPanel is a button for a page's header.
const actionPanel = `{"id": "action", "type": "headerAction", "title": "Add host", "options": {"action": {"label": "Add host", "to": "/hosts/new"}}, "layout": {"span": 12}}`

// objectScreen returns a declaration of an object's page with the given
// header, JSON of banners and panel of its one section.
func objectScreen(header, banners, sectionPanel string) []byte {
	return fmt.Appendf(nil, `{"id": "host", "title": "Host", "object": {"header": %s, "banners": [%s], "namePointer": "/displayName",
		"list": {"label": "Hosts", "to": "/hosts"}, "notFoundMessage": "Not found."},
		"sections": [{"id": "main", "title": "Main", "group": "System", "panels": [%s]}]}`, header, banners, sectionPanel)
}

func TestAnObjectsPageIsAccepted(test *testing.T) {
	validator := newTestValidator(test)
	if validateError := validator.validateCore(objectScreen(headerPanel, bannersPanel, notePanel), openAPIOperations(test)); validateError != nil {
		test.Errorf("a valid page of an object was rejected:\n%v", validateError)
	}
}

// The header and the banners are held to the same rules as a section's panels.
func TestAnObjectsPageIsChecked(test *testing.T) {
	cases := []struct {
		name        string
		declaration []byte
		wantReason  string
	}{
		{"a header bound to an unknown operation", objectScreen(`{"id": "header", "type": "hostHeader", "binding": {"kind": "api", "operation": "getNothing"}, "layout": {"span": 12}}`, "", notePanel), `panel "header": binds to API operation "getNothing"`},
		{"a header without a binding", objectScreen(`{"id": "header", "type": "hostHeader", "layout": {"span": 12}}`, "", notePanel), "missing property 'binding'"},
		{"banners without a binding", objectScreen(headerPanel, `{"id": "problems", "type": "hostBanners", "layout": {"span": 12}}`, notePanel), "missing property 'binding'"},
		{"a note without a text", objectScreen(headerPanel, "", `{"id": "note", "type": "note", "layout": {"span": 12}}`), "missing property 'options'"},
		{"a header action in a section", objectScreen(headerPanel, "", actionPanel), `panel "action": is a header action, which an object's page doesn't show`},
		{"a header action among the banners", objectScreen(headerPanel, actionPanel, notePanel), `panel "action": is a header action, which an object's page doesn't show`},
		{"a banner with the ID of a section's panel", objectScreen(headerPanel, notePanel, notePanel), `panel "note": another panel has the same ID`},
		{"a banner with the header's ID", objectScreen(headerPanel, headerPanel, notePanel), `panel "header": another panel has the same ID`},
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
	checkRejected(test, moduleRejection(validator, objectScreen(ownHeader, "", panelBoundTo("own", ownCapability))), "the screen is the page of an object, which only core screens may be")

	internalPanels := []struct {
		panelType   string
		declaration string
	}{
		{"hostHeader", headerPanel},
		{"hostBanners", bannersPanel},
		{"note", notePanel},
	}
	for _, internalPanel := range internalPanels {
		wantReason := fmt.Sprintf("uses panel type %q, which only core screens may use", internalPanel.panelType)
		checkRejected(test, moduleRejection(validator, declarationWithPanels(internalPanel.declaration)), wantReason)
	}
}

// Only the core groups the sections of a page ("The page" in the spec).
func TestModulesCannotGroupSections(test *testing.T) {
	declaration := fmt.Appendf(nil, `{"id": "fixture_module", "title": "Fixture", "sections": [
		{"id": "main", "title": "Main", "group": "System", "panels": [%s]}]}`, panelBoundTo("own", ownCapability))
	checkRejected(test, moduleRejection(newTestValidator(test), declaration), `section "main": stands under a group, which only core screens may use`)
}
