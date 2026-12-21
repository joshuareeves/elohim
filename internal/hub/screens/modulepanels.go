package screens

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"elohim/sdk"
)

const (
	// maxOwnIDLength is how long an ID in a module's declaration may be, so that
	// the one it's served under fits the schema's Identifier: at most 32
	// characters of the module's ID and servedIDSeparator go before it.
	maxOwnIDLength = 30
	// servedIDSeparator stands between a module's ID and an ID of its own. No
	// module ID has a hyphen, and no ID of the core has two in a row
	// (coreRules.checkID), so served IDs of two modules, or of a module and the
	// core, are never the same.
	servedIDSeparator = "--"
	// ownSectionID is what a module's one section is served under.
	ownSectionID = "section"
	// originPanelID is what the panel that the hub puts first in a module's
	// section is served under. No panel of the module can have it: an ID in a
	// declaration begins with a letter.
	originPanelID = "_origin"
)

// Caps on the distinct live topics a module's panels follow, so that the core's
// and every module's at their caps fit the live channel's subscriptions on any
// section of a host page: TestModulesAtTheirLiveCapsFitOneConnection counts
// them with the core's.
const (
	// maxOutsideLiveTopics caps those that a module's cards and header actions
	// follow together: its cards show together on the Overview, and its header
	// actions in every section.
	maxOutsideLiveTopics = 8
	// maxSectionLiveTopics caps those that its section follows.
	maxSectionLiveTopics = 64
)

// ModulePanels are the panels of one module, checked and as the hub serves them
// (HostScreen). Get them from Validator.ValidateModule; the zero value is of a
// module without any. They never change, so they may be shared.
type ModulePanels struct {
	cards         []json.RawMessage
	headerActions []json.RawMessage
	// section is nil for a module without one.
	section json.RawMessage
	// group is the sectionGroup.name of the group that section stands in.
	group string
}

// modulePanels is the part of a module's declaration that its checks read. The
// schema has already checked the whole.
type modulePanels struct {
	Cards         []panel        `json:"cards"`
	HeaderActions []panel        `json:"headerActions"`
	Section       *moduleSection `json:"section"`
}

type moduleSection struct {
	HasRangePicker bool    `json:"hasRangePicker"`
	Panels         []panel `json:"panels"`
}

// checkModulePanels returns every problem of a module's panels: with their IDs,
// what they reach, and where they stand. The cards join the Overview, under its
// range picker.
func checkModulePanels(parsed modulePanels, rules moduleRules) []error {
	var problems []error
	panelIDs := map[string]struct{}{}
	checkAll := func(panels []panel, hasRangePicker bool, checkPlace func(panelType string) error) {
		for _, checked := range panels {
			problems = append(problems, checkPanelAndDetails(checked, hasRangePicker, panelIDs, rules)...)
			if placeError := checkPlace(checked.Type); placeError != nil {
				problems = append(problems, fmt.Errorf("panel %q: %w", checked.ID, placeError))
			}
		}
	}
	checkAll(parsed.Cards, true, checkCardPlace)
	checkAll(parsed.HeaderActions, false, checkHeaderActionPlace)
	if count := liveTopicCount(slices.Concat(parsed.Cards, parsed.HeaderActions)); count > maxOutsideLiveTopics {
		problems = append(problems, fmt.Errorf("its cards and header actions follow %d live topics together, over the limit of %d", count, maxOutsideLiveTopics))
	}
	if parsed.Section != nil {
		checkAll(parsed.Section.Panels, parsed.Section.HasRangePicker, checkSectionPlace)
		if count := liveTopicCount(parsed.Section.Panels); count > maxSectionLiveTopics {
			problems = append(problems, fmt.Errorf("its section follows %d live topics, over the limit of %d", count, maxSectionLiveTopics))
		}
	}
	return problems
}

// liveTopicCount returns how many distinct live topics panels and the charts in
// their details follow, as the UI subscribes to them on one machine's page: one
// for each series of metric samples, and one for module events, whichever module
// and event.
func liveTopicCount(panels []panel) int {
	topics := map[string]struct{}{}
	for _, followed := range panels {
		for _, part := range append([]panel{followed}, followed.Details...) {
			if part.Live == nil {
				continue
			}
			if len(part.Live.Series) == 0 {
				topics[part.Live.Topic] = struct{}{}
			}
			for _, series := range part.Live.Series {
				topics[part.Live.Topic+"/"+series] = struct{}{}
			}
		}
	}
	return len(topics)
}

// checkCardPlace returns why a panel of panelType can't be a card, or nil.
func checkCardPlace(panelType string) error {
	if panelType == bannerPanelType {
		return errors.New("is a banner, which can't be a card on the Overview")
	}
	return checkSectionPlace(panelType)
}

// checkSectionPlace returns why a panel of panelType can't be in a module's
// section, or nil.
func checkSectionPlace(panelType string) error {
	if panelType == headerActionPanelType {
		return errors.New("is a header action, which only headerActions holds")
	}
	return nil
}

// hiddenTextProblems returns a problem for each string in value, a checked
// declaration or a part of it at pointer, that holds a character
// sdk.IsForbiddenTextCharacter refuses. The names in it can't: the schema has a
// pattern for each that isn't its own.
func hiddenTextProblems(value any, pointer string) []error {
	var problems []error
	switch value := value.(type) {
	case string:
		for _, character := range value {
			if sdk.IsForbiddenTextCharacter(character) {
				return []error{fmt.Errorf("the text at %q holds the character %U, which can't be shown", pointer, character)}
			}
		}
	case []any:
		for itemIndex, item := range value {
			problems = append(problems, hiddenTextProblems(item, fmt.Sprintf("%s/%d", pointer, itemIndex))...)
		}
	case map[string]any:
		// Sorted, so that the same declaration is refused in the same words.
		for _, name := range slices.Sorted(maps.Keys(value)) {
			problems = append(problems, hiddenTextProblems(value[name], fmt.Sprintf("%s/%s", pointer, name))...)
		}
	}
	return problems
}

// newModulePanels returns the panels of declaration, a parsed document that
// passed every check, as they're served. It changes declaration.
func newModulePanels(declaration any, moduleID string) (ModulePanels, error) {
	members, _ := declaration.(map[string]any) // the schema allows nothing else, nor below
	cards, cardsError := servedPanels(members["cards"], moduleID)
	headerActions, actionsError := servedPanels(members["headerActions"], moduleID)
	if encodeError := errors.Join(cardsError, actionsError); encodeError != nil {
		return ModulePanels{}, encodeError
	}
	served := ModulePanels{cards: cards, headerActions: headerActions}
	section, hasSection := members["section"].(map[string]any)
	if !hasSection {
		return served, nil
	}
	served.group, _ = section["group"].(string)
	section["group"] = groupTitle(served.group)
	section["id"] = servedID(moduleID, ownSectionID)
	ownPanels, _ := section["panels"].([]any)
	prefixIDs(ownPanels, moduleID)
	section["panels"] = slices.Insert(ownPanels, 0, any(originPanel(moduleID)))
	var encodeError error
	served.section, encodeError = encode(section)
	return served, encodeError
}

// servedPanels returns each of a declaration's list of panels, or of none if it
// has no such list, as it's served.
func servedPanels(list any, moduleID string) ([]json.RawMessage, error) {
	panels, _ := list.([]any)
	prefixIDs(panels, moduleID)
	served := make([]json.RawMessage, 0, len(panels))
	for _, declared := range panels {
		encoded, encodeError := encode(declared)
		if encodeError != nil {
			return nil, encodeError
		}
		served = append(served, encoded)
	}
	return served, nil
}

// prefixIDs gives each of panels, and of their details, its servedID.
func prefixIDs(panels []any, moduleID string) {
	for _, declared := range panels {
		members, _ := declared.(map[string]any) // the schema allows nothing else
		ownID, _ := members["id"].(string)
		members["id"] = servedID(moduleID, ownID)
		details, _ := members["details"].([]any)
		prefixIDs(details, moduleID)
	}
}

// servedID is the ID on a served screen of what has the ID ownID in the module's
// declaration.
func servedID(moduleID, ownID string) string {
	return moduleID + servedIDSeparator + ownID
}

// originPanel is the panel that the hub puts first in the module's section. It
// always says which module the panels below it are from, since their text is an
// agent's and may imitate Elohim's own, and says why while the module is failed.
func originPanel(moduleID string) map[string]any {
	machine := map[string]any{"route": machineRouteParameter}
	return map[string]any{
		"id":      servedID(moduleID, originPanelID),
		"type":    moduleOriginPanelType,
		"title":   "This module",
		"options": map[string]any{"module": moduleID},
		"binding": map[string]any{
			"kind": kindAPI, "operation": "listMachineModules", "parameters": map[string]any{"id": machine},
			"pointer": "/modules", "refetchIntervalSeconds": 15,
		},
		"live":   map[string]any{"topic": topicMachineState, "machine": machine},
		"layout": map[string]any{"span": 12},
	}
}

// encode returns value, which was parsed from JSON, as JSON again.
func encode(value any) (json.RawMessage, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	// As the declaration had it: escaping <, > and & would only make it longer.
	encoder.SetEscapeHTML(false)
	if encodeError := encoder.Encode(value); encodeError != nil {
		return nil, fmt.Errorf("encoding a module's panels: %w", encodeError)
	}
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n")), nil
}
