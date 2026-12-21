package screens

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"elohim/internal/hub/live"
	"elohim/internal/shared/agentprotocol"
)

// seriesOf returns count series names of moduleID's namespace, from first on,
// as a JSON list's items.
func seriesOf(moduleID string, first, count int) string {
	names := make([]string, 0, count)
	for index := first; index < first+count; index++ {
		names = append(names, fmt.Sprintf(`"%s.series_%d"`, moduleID, index))
	}
	return strings.Join(names, ", ")
}

// followingSeries returns the JSON of a chart of moduleID that binds to and
// follows series (seriesOf's), with extra members as chartOf has them.
func followingSeries(id, series, extra string) string {
	return chartOf(id, `{}`, fmt.Sprintf(`{"kind": "metrics", "machine": {"route": "machineId"}, "series": [%s]}`, series),
		fmt.Sprintf(`, "live": {"topic": "metricSamples", "machine": {"route": "machineId"}, "series": [%s]}%s`, series, extra))
}

// detailFollowing returns the JSON of a detail chart that binds to and follows
// series.
func detailFollowing(id, series string) string {
	return fmt.Sprintf(`{"id": %q, "title": "Detail", "binding": {"kind": "metrics", "machine": {"route": "machineId"}, "series": [%s]}, "live": {"topic": "metricSamples", "machine": {"route": "machineId"}, "series": [%s]}}`,
		id, series, series)
}

// atLiveCaps returns a declaration of moduleID whose section, and its cards or
// its header action (outsidePlace), follow as many distinct topics as they may.
func atLiveCaps(moduleID, outsidePlace string) []byte {
	sectionPanels := make([]string, 0, maxSectionLiveTopics/16)
	for first := 0; first < maxSectionLiveTopics; first += 16 {
		sectionPanels = append(sectionPanels, followingSeries(fmt.Sprintf("chart-%d", first), seriesOf(moduleID, maxOutsideLiveTopics+first, 16), ""))
	}
	outsideSeries := seriesOf(moduleID, 0, maxOutsideLiveTopics)
	outsidePanel := followingSeries("card", outsideSeries, "")
	if outsidePlace == "headerActions" {
		outsidePanel = fmt.Sprintf(`{"id": "run", "type": "headerAction", "title": "Run", "binding": {"kind": "capability", "module": %q, "capability": "run", "machine": {"route": "machineId"}}, "live": {"topic": "metricSamples", "machine": {"route": "machineId"}, "series": [%s]}, "layout": {"span": 2}}`,
			moduleID, outsideSeries)
	}
	return fmt.Appendf(nil, `{%q: [%s], "section": {"title": "Main", "group": "system", "panels": [%s]}}`,
		outsidePlace, outsidePanel, strings.Join(sectionPanels, ","))
}

// pageTopics counts the distinct live topics that the UI follows on each section
// of a host page, by section ID, as it subscribes to them: the machine's state,
// which the page follows, with the topics of the object's header, banners and
// header actions and of the section's panels and their details, one for each
// series of metric samples.
func pageTopics(test *testing.T, declaration []byte) map[string]int {
	test.Helper()
	type followingPanel struct {
		Live *struct {
			Topic  string   `json:"topic"`
			Series []string `json:"series"`
		} `json:"live"`
		Details []followingPanel `json:"details"`
	}
	var page struct {
		Object struct {
			Header        followingPanel   `json:"header"`
			Banners       []followingPanel `json:"banners"`
			HeaderActions []followingPanel `json:"headerActions"`
		} `json:"object"`
		Sections []struct {
			ID     string           `json:"id"`
			Panels []followingPanel `json:"panels"`
		} `json:"sections"`
	}
	if decodeError := json.Unmarshal(declaration, &page); decodeError != nil {
		test.Fatal(decodeError)
	}
	var follow func(topics map[string]struct{}, panels []followingPanel)
	follow = func(topics map[string]struct{}, panels []followingPanel) {
		for _, followed := range panels {
			follow(topics, followed.Details)
			switch {
			case followed.Live == nil:
			case followed.Live.Topic == "metricSamples":
				for _, series := range followed.Live.Series {
					topics["metricSamples "+series] = struct{}{}
				}
			default:
				topics[followed.Live.Topic] = struct{}{}
			}
		}
	}
	counts := map[string]int{}
	for _, section := range page.Sections {
		topics := map[string]struct{}{topicMachineState: {}}
		follow(topics, append([]followingPanel{page.Object.Header}, page.Object.Banners...))
		follow(topics, page.Object.HeaderActions)
		follow(topics, section.Panels)
		counts[section.ID] = len(topics)
	}
	return counts
}

// Spec m1/settings-screens, found in task f's security review: on any section
// of a host page, the core's live topics and those of as many modules as an
// agent may report, each at its caps, fit what one live connection may hold.
func TestModulesAtTheirLiveCapsFitOneConnection(test *testing.T) {
	validator := newTestValidator(test)
	coreCounts := pageTopics(test, HostScreen(nil))
	outsideTopicsOfEveryModule := agentprotocol.MaximumReportedModules * maxOutsideLiveTopics
	// Cards show on the Overview only; a header action on every section, the
	// modules' own too.
	for _, outsidePlace := range []string{"cards", "headerActions"} {
		test.Run(outsidePlace, func(test *testing.T) {
			modules := make([]ModulePanels, 0, agentprotocol.MaximumReportedModules)
			for index := range agentprotocol.MaximumReportedModules {
				moduleID := fmt.Sprintf("module_%d", index)
				module := Module{ID: moduleID, Capabilities: map[string]Capability{"run": {}}}
				panels, validateError := validator.ValidateModule(atLiveCaps(moduleID, outsidePlace), module)
				if validateError != nil {
					test.Fatalf("a module at its caps: rejected:\n%v", validateError)
				}
				modules = append(modules, panels)
			}
			counts := pageTopics(test, HostScreen(modules))
			if len(counts) != len(coreCounts)+agentprotocol.MaximumReportedModules {
				test.Fatalf("counted %d sections, want the core's %d and one for each module", len(counts), len(coreCounts))
			}
			for sectionID, count := range counts {
				// The machine's state, which the page and the module's origin
				// panel follow, and the section's at their cap.
				want := 1 + maxSectionLiveTopics
				if coreCount, isCore := coreCounts[sectionID]; isCore {
					want = coreCount
				}
				if outsidePlace == "headerActions" || sectionID == "overview" {
					want += outsideTopicsOfEveryModule
				}
				if count != want {
					test.Errorf("section %q follows %d topics, want %d", sectionID, count, want)
				}
				if count > live.MaxSubscriptions {
					test.Errorf("section %q follows %d topics, over the %d that one connection may hold", sectionID, count, live.MaxSubscriptions)
				}
			}
		})
	}
}

// Spec m1/settings-screens, found in task f's security review: a module's cards
// and header actions together, and its section, follow at most so many distinct
// topics, the charts in their details too.
func TestAModulesLiveTopicsAreCapped(test *testing.T) {
	const moduleID = "diagnostics"
	overCap := seriesOf(moduleID, 0, maxOutsideLiveTopics+1)
	inSection := func(panels ...string) string {
		return fmt.Sprintf(`{"section": {"title": "Main", "group": "system", "panels": [%s]}}`, strings.Join(panels, ","))
	}
	sectionPanels := make([]string, 0, maxSectionLiveTopics/16+1)
	for first := 0; first <= maxSectionLiveTopics; first += 16 {
		sectionPanels = append(sectionPanels, followingSeries(fmt.Sprintf("chart-%d", first), seriesOf(moduleID, first, 16), ""))
	}
	actionFollowing := func(series string) string {
		return fmt.Sprintf(`{"id": "run", "type": "headerAction", "title": "Run", "binding": %s, "live": {"topic": "metricSamples", "machine": {"route": "machineId"}, "series": [%s]}, "layout": {"span": 2}}`,
			ownCapability, series)
	}
	validator := newTestValidator(test)
	accepted := map[string]string{
		"a topic in a card and its detail counts once": fmt.Sprintf(`{"cards": [%s]}`,
			followingSeries("card", seriesOf(moduleID, 0, maxOutsideLiveTopics), detailsMember(detailFollowing("detail", seriesOf(moduleID, 0, 1))))),
		"module events count once": fmt.Sprintf(`{"cards": [%s, %s]}`,
			panelFollowing("one", ownCapability, `{"topic": "moduleEvents", "machine": {"route": "machineId"}, "module": "diagnostics", "event": "test_event"}`),
			followingSeries("card", seriesOf(moduleID, 0, maxOutsideLiveTopics-1), "")),
	}
	for name, declaration := range accepted {
		if validateError := moduleRejection(validator, []byte(declaration)); validateError != nil {
			test.Errorf("%s: rejected:\n%v", name, validateError)
		}
	}
	rejected := map[string]struct{ declaration, wantReason string }{
		"cards over the cap": {
			fmt.Sprintf(`{"cards": [%s]}`, followingSeries("card", overCap, "")),
			"its cards and header actions follow 9 live topics together, over the limit of 8",
		},
		"a detail over the cap": {
			fmt.Sprintf(`{"cards": [%s]}`, followingSeries("card", seriesOf(moduleID, 0, 1), detailsMember(detailFollowing("detail", seriesOf(moduleID, 1, maxOutsideLiveTopics))))),
			"its cards and header actions follow 9 live topics together",
		},
		"a header action beside the cards": {
			fmt.Sprintf(`{"cards": [%s], "headerActions": [%s]}`, followingSeries("card", seriesOf(moduleID, 0, maxOutsideLiveTopics), ""), actionFollowing(seriesOf(moduleID, maxOutsideLiveTopics, 1))),
			"its cards and header actions follow 9 live topics together",
		},
		"a section over the cap": {
			inSection(sectionPanels...),
			"its section follows 80 live topics, over the limit of 64",
		},
	}
	for name, testCase := range rejected {
		test.Run(name, func(test *testing.T) {
			checkRejected(test, moduleRejection(validator, []byte(testCase.declaration)), testCase.wantReason)
		})
	}
}
