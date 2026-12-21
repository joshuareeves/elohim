package screens

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
)

// HostScreenID is the ID of the core screen that is the page of a host, the one
// that modules' panels join.
const HostScreenID = "host"

// overviewSectionID is the ID of the host screen's section that modules' cards
// join.
const overviewSectionID = "overview"

// sectionGroup is one of the core's groups of sections on the host screen
// (docs/design/ui-style-guide.md §3).
type sectionGroup struct {
	// name is how a module's declaration names it (the schema's ModuleSection).
	name string
	// title is its heading in the section list, the group of its sections on a
	// served screen.
	title string
}

// sectionGroups are the groups, in the order that they're shown in.
var sectionGroups = []sectionGroup{{"system", "System"}, {"workloads", "Workloads"}, {"host", "Host"}}

// groupTitle returns the title of the group with this name, which the schema has
// checked.
func groupTitle(name string) string {
	for _, group := range sectionGroups {
		if group.name == name {
			return group.title
		}
	}
	return ""
}

// hostScreenPlaces says where modules' panels go in a host screen's JSON, each
// the offset of a byte that they're inserted before.
type hostScreenPlaces struct {
	// headerActions is the end of the object's members.
	headerActions int
	// cards is the end of the Overview's panels.
	cards int
	// sections has the place after the last section of each group of
	// sectionGroups, by name, or of the groups before it if it has none.
	sections map[string]int
}

// hostScreen is the core's host screen, and hostPlaces its places.
var (
	hostScreen = coreScreens[HostScreenID]
	hostPlaces = findHostScreenPlaces(hostScreen)
)

// HostScreen returns the declaration of the host screen with the panels of
// machineModules, the modules that are enabled on the machine that it's for,
// ordered by module ID: each module's cards after the core's on the Overview, its
// header actions in the screen's object, and its section after the core's of its
// group. All else is byte for byte the core's own, so with no modules it's
// CoreScreen's.
func HostScreen(machineModules []ModulePanels) []byte {
	var cards, headerActions []json.RawMessage
	sections := map[string][]json.RawMessage{}
	for _, panels := range machineModules {
		cards = append(cards, panels.cards...)
		headerActions = append(headerActions, panels.headerActions...)
		if panels.section != nil {
			sections[panels.group] = append(sections[panels.group], panels.section)
		}
	}
	type insertion struct {
		offset int
		text   []byte
	}
	insertions := []insertion{{hostPlaces.cards, afterOthers(cards)}}
	if len(headerActions) > 0 {
		member := fmt.Appendf(nil, `,"headerActions":[%s]`, afterOthers(headerActions)[len(","):])
		insertions = append(insertions, insertion{hostPlaces.headerActions, member})
	}
	for _, group := range sectionGroups {
		insertions = append(insertions, insertion{hostPlaces.sections[group.name], afterOthers(sections[group.name])})
	}
	// Stable, since two groups have the same place while one has no core section.
	slices.SortStableFunc(insertions, func(first, second insertion) int { return first.offset - second.offset })

	var declaration bytes.Buffer
	copiedCount := 0
	for _, inserted := range insertions {
		declaration.Write(hostScreen[copiedCount:inserted.offset])
		declaration.Write(inserted.text)
		copiedCount = inserted.offset
	}
	declaration.Write(hostScreen[copiedCount:])
	return declaration.Bytes()
}

// afterOthers returns items as they follow others in a JSON array: each with a
// comma before it.
func afterOthers(items []json.RawMessage) []byte {
	var text bytes.Buffer
	for _, item := range items {
		text.WriteByte(',')
		text.Write(item)
	}
	return text.Bytes()
}

// findHostScreenPlaces returns the places in the core's host screen, which is
// embedded in the hub: a test checks that it has them.
func findHostScreenPlaces(declaration []byte) hostScreenPlaces {
	var parsed struct {
		Sections []struct {
			ID    string `json:"id"`
			Group string `json:"group"`
		} `json:"sections"`
	}
	if decodeError := json.Unmarshal(declaration, &parsed); decodeError != nil {
		panic(fmt.Sprintf("decoding the embedded host screen: %v", decodeError))
	}
	ends := containerEnds(declaration)
	places := hostScreenPlaces{headerActions: ends["/object"], sections: map[string]int{}}
	for sectionIndex, coreSection := range parsed.Sections {
		if coreSection.ID == overviewSectionID {
			places.cards = ends[fmt.Sprintf("/sections/%d/panels", sectionIndex)]
		}
	}
	lastPlace := 0
	for _, group := range sectionGroups {
		for sectionIndex, coreSection := range parsed.Sections {
			if coreSection.Group == group.title {
				lastPlace = ends[fmt.Sprintf("/sections/%d", sectionIndex)] + 1
			}
		}
		places.sections[group.name] = lastPlace
	}
	return places
}

// containerEnds returns the offset of the closing bracket of each object and
// array in document, an embedded declaration, by its JSON pointer.
func containerEnds(document []byte) map[string]int {
	decoder := json.NewDecoder(bytes.NewReader(document))
	nextToken := func() json.Token {
		token, tokenError := decoder.Token()
		if tokenError != nil {
			panic(fmt.Sprintf("reading an embedded declaration: %v", tokenError))
		}
		return token
	}
	ends := map[string]int{}
	var readValue func(pointer string)
	readValue = func(pointer string) {
		opening, isContainer := nextToken().(json.Delim)
		if !isContainer {
			return
		}
		for memberIndex := 0; decoder.More(); memberIndex++ {
			name := strconv.Itoa(memberIndex)
			if opening == '{' {
				name = fmt.Sprint(nextToken())
			}
			readValue(fmt.Sprintf("%s/%s", pointer, name))
		}
		nextToken()
		ends[pointer] = int(decoder.InputOffset()) - 1
	}
	readValue("")
	return ends
}
