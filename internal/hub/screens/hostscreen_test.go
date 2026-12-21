package screens

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"elohim/internal/shared/agentprotocol"
	"elohim/sdk"
	"elohim/sdk/schema"
	"elohim/sdk/strictjson"
)

// Tests for spec m1/settings-screens, AC-2, with "settled" as in
// modulepanels_test.go.

// checkedPanels returns what the validator makes of a declaration of the module.
func checkedPanels(test *testing.T, moduleID, declaration string) ModulePanels {
	test.Helper()
	scope := Module{ID: moduleID, Capabilities: map[string]Capability{"look": {ReadOnly: true}}}
	panels, validateError := newTestValidator(test).ValidateModule([]byte(declaration), scope)
	if validateError != nil {
		test.Fatalf("the declaration of %s was rejected:\n%v", moduleID, validateError)
	}
	return panels
}

// lookingAt returns the JSON of a binding to a capability of the module that
// checkedPanels declares.
func lookingAt(moduleID string) string {
	return fmt.Sprintf(`{"kind": "capability", "module": %q, "capability": "look", "machine": {"route": "machineId"}}`, moduleID)
}

// inEveryPlace returns a declaration of the module with cardCount cards,
// actionCount header actions and a section with panelCount panels in the group.
func inEveryPlace(moduleID, group string, cardCount, actionCount, panelCount int) string {
	panelsOf := func(place, panelType string, count int) string {
		panels := make([]string, 0, count)
		for panelNumber := range count {
			panels = append(panels, fmt.Sprintf(`{"id": "%s-%d", "type": %q, "title": "Look", "binding": %s, "layout": {"span": 4}}`, place, panelNumber, panelType, lookingAt(moduleID)))
		}
		return strings.Join(panels, ",")
	}
	return fmt.Sprintf(`{"cards": [%s], "headerActions": [%s], "section": {"title": "Of %s", "group": %q, "panels": [%s]}}`,
		panelsOf("card", "stat", cardCount), panelsOf("action", headerActionPanelType, actionCount), moduleID, group, panelsOf("panel", "stat", panelCount))
}

// placesOf returns what a host screen has where, in order: the IDs of its header
// actions, of the Overview's panels, and of its sections, each with its group.
func placesOf(test *testing.T, declaration []byte) (headerActions, cards, sections []string) {
	test.Helper()
	var served struct {
		Object   screenObject `json:"object"`
		Sections []struct {
			ID     string  `json:"id"`
			Group  string  `json:"group"`
			Panels []panel `json:"panels"`
		} `json:"sections"`
	}
	if decodeError := json.Unmarshal(declaration, &served); decodeError != nil {
		test.Fatalf("%v in %s", decodeError, declaration)
	}
	for _, action := range served.Object.HeaderActions {
		headerActions = append(headerActions, action.ID)
	}
	for _, servedSection := range served.Sections {
		sections = append(sections, servedSection.Group+" "+servedSection.ID)
		if servedSection.ID == overviewSectionID {
			for _, card := range servedSection.Panels {
				cards = append(cards, card.ID)
			}
		}
	}
	return headerActions, cards, sections
}

func checkIDs(test *testing.T, what string, got, want []string) {
	test.Helper()
	if !slices.Equal(got, want) {
		test.Errorf("%s are %q, want %q", what, got, want)
	}
}

// AC-2, settled: each module's cards stand after the core's on the Overview, its
// header actions in the object, and its section after the core's of its group and
// those of the modules before it. The screen passes the check of core screens but
// for what only modules may have.
func TestTheHostScreenHasModulesPanelsInTheirPlaces(test *testing.T) {
	core, _ := CoreScreen(HostScreenID)
	_, coreCards, coreSections := placesOf(test, core)
	served := HostScreen([]ModulePanels{
		checkedPanels(test, "apps", inEveryPlace("apps", "workloads", 1, 1, 1)),
		checkedPanels(test, "backup", inEveryPlace("backup", "host", 2, 1, 1)),
		{},
		checkedPanels(test, "containers", inEveryPlace("containers", "workloads", 1, 2, 1)),
		checkedPanels(test, "disks", inEveryPlace("disks", "system", 1, 1, 1)),
	})
	headerActions, cards, sections := placesOf(test, served)
	checkIDs(test, "the header actions", headerActions, []string{
		"apps--action-0", "backup--action-0", "containers--action-0", "containers--action-1", "disks--action-0",
	})
	checkIDs(test, "the Overview's panels", cards, append(coreCards,
		"apps--card-0", "backup--card-0", "backup--card-1", "containers--card-0", "disks--card-0"))

	var wantSections []string
	moduleSections := map[string][]string{
		"System": {"System disks--section"}, "Workloads": {"Workloads apps--section", "Workloads containers--section"}, "Host": {"Host backup--section"},
	}
	for _, group := range []string{"System", "Workloads", "Host"} {
		for _, coreSection := range coreSections {
			if strings.HasPrefix(coreSection, group+" ") {
				wantSections = append(wantSections, coreSection)
			}
		}
		wantSections = append(wantSections, moduleSections[group]...)
	}
	checkIDs(test, "the sections", sections, wantSections)
	if _, parseError := parse(served, newTestValidator(test).screenSchema); parseError != nil {
		test.Errorf("the served screen isn't one:\n%v", parseError)
	}
}

// Settled: the core's part is byte for byte the embedded one, whatever the
// modules add, so a form shows its fields in the order of the JSON.
func TestTheHostScreenKeepsTheCoresBytes(test *testing.T) {
	core, _ := CoreScreen(HostScreenID)
	if served := HostScreen(nil); !bytes.Equal(served, core) {
		test.Error("without modules it isn't the core's screen")
	}
	if served := HostScreen([]ModulePanels{{}}); !bytes.Equal(served, core) {
		test.Error("with a module without panels it isn't the core's screen")
	}
	panels := checkedPanels(test, "docker", inEveryPlace("docker", "system", 2, 2, 1))
	withoutThem := string(HostScreen([]ModulePanels{panels}))
	for _, addition := range []string{
		fmt.Sprintf(`,"headerActions":[%s,%s]`, panels.headerActions[0], panels.headerActions[1]),
		fmt.Sprintf(",%s,%s", panels.cards[0], panels.cards[1]),
		"," + string(panels.section),
	} {
		if strings.Count(withoutThem, addition) != 1 {
			test.Fatalf("the screen has %d times %s", strings.Count(withoutThem, addition), addition)
		}
		withoutThem = strings.Replace(withoutThem, addition, "", 1)
	}
	if withoutThem != string(core) {
		test.Errorf("without what the module added it's\n%s\nwant the core's\n%s", withoutThem, core)
	}
	if again, _ := CoreScreen(HostScreenID); !bytes.Equal(again, core) {
		test.Error("serving modules' panels changed the embedded screen")
	}
}

// Settled, and security.md: the most that the modules of an agent, as many as it
// may report, can declare, under the longest IDs, still passes the screen schema, and no two IDs
// of it are the same.
func TestTheMostThatModulesDeclareIsAScreen(test *testing.T) {
	const moduleCount = agentprotocol.MaximumReportedModules
	machineModules := make([]ModulePanels, 0, moduleCount)
	for moduleNumber := range moduleCount {
		moduleID := fmt.Sprintf("module%s%02d", strings.Repeat("x", sdk.MaximumModuleIDSize-len("module")-2), moduleNumber)
		declaration := inEveryPlace(moduleID, "system", 3, 2, 63)
		longestID := "a" + strings.Repeat("b", maxOwnIDLength-1)
		machineModules = append(machineModules, checkedPanels(test, moduleID, strings.Replace(declaration, "card-0", longestID, 1)))
	}
	served := HostScreen(machineModules)
	// Not with parse, whose limit on the size is for a single author's document.
	instance, parseError := strictjson.Parse(served)
	if parseError != nil {
		test.Fatal(parseError)
	}
	if schemaError := newTestValidator(test).screenSchema.Validate(instance); schemaError != nil {
		test.Fatalf("the served screen isn't one:\n%v", schema.FirstFaults(schemaError))
	}
	var parsed screen
	if decodeError := decodeChecked(instance, &parsed); decodeError != nil {
		test.Fatal(decodeError)
	}
	servedIDs := map[string]struct{}{}
	idCount := 0
	addPanels := func(panels []panel) {
		for _, served := range panels {
			servedIDs[served.ID] = struct{}{}
			idCount++
		}
	}
	addPanels(append(parsed.Object.HeaderActions, parsed.Object.Header))
	addPanels(parsed.Object.Banners)
	for _, servedSection := range parsed.Sections {
		addPanels(servedSection.Panels)
	}
	if len(servedIDs) != idCount || idCount < moduleCount*(3+2+64) {
		test.Errorf("%d panels have %d IDs, want one each", idCount, len(servedIDs))
	}
}
