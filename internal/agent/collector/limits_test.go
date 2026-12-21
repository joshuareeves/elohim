package collector

import (
	"bytes"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"elohim/internal/shared/agentprotocol"
)

// testLimits returns the stage and what it logs.
func testLimits() (*sampleLimits, *bytes.Buffer) {
	logs := &bytes.Buffer{}
	return newSampleLimits(slog.New(slog.NewJSONHandler(logs, nil))), logs
}

func testSample(namespace, name, labelValue string) *agentprotocol.MetricSample {
	return &agentprotocol.MetricSample{Namespace: namespace, Name: name, Labels: map[string]string{"label": labelValue}, Value: 1}
}

// numberedSamples returns count series of one namespace, in order.
func numberedSamples(namespace string, count int) []*agentprotocol.MetricSample {
	samples := make([]*agentprotocol.MetricSample, 0, count)
	for number := range count {
		samples = append(samples, testSample(namespace, "series", fmt.Sprintf("%04d", number)))
	}
	return samples
}

func seriesTexts(samples []*agentprotocol.MetricSample) []string {
	texts := make([]string, 0, len(samples))
	for _, sample := range samples {
		texts = append(texts, seriesText(sample))
	}
	return texts
}

// AC-9: a series that breaks a limit is dropped whole, the others are kept as
// they are, and it's logged once per run, with the start of what it was.
func TestSeriesOverALimitIsDroppedAndLoggedOnce(test *testing.T) {
	limits, logs := testLimits()
	overlong := strings.Repeat("a", agentprotocol.MaximumLabelValueBytes+1)
	longest := strings.Repeat("a", agentprotocol.MaximumLabelValueBytes)
	notFinite := testSample("core", "not_finite", "value")
	notFinite.Value = math.NaN()
	dropped := []*agentprotocol.MetricSample{
		testSample("core", "series", "/mnt/"+overlong), testSample("core", "series", "/srv/"+overlong),
		testSample("core", "series", "new\nline \u202e"), testSample("core", "series", ""), notFinite,
	}
	for range 3 {
		samples := append(slices.Clone(dropped), testSample("core", "series", longest), testSample("core", "series", "short"))
		kept, _ := limits.apply(samples)
		want := []string{fmt.Sprintf(`core.series{label=%q}`, longest), `core.series{label="short"}`}
		if got := seriesTexts(kept); !slices.Equal(got, want) {
			test.Fatalf("kept %q, want %q", got, want)
		}
	}
	if lines := strings.Count(logs.String(), "\n"); lines != len(dropped) {
		test.Errorf("logged %d lines, want %d, one for each dropped series:\n%s", lines, len(dropped), logs)
	}
	for _, wanted := range []string{"/mnt/aaa", "/srv/aaa", "labelValueTooLong", "labelValueForbiddenCharacter", "labelValueEmpty", "valueNotFinite"} {
		if !strings.Contains(logs.String(), wanted) {
			test.Errorf("the log lacks %s:\n%s", wanted, logs)
		}
	}
	if strings.Contains(logs.String(), "\u202e") {
		test.Error("a character that reorders text was logged")
	}
}

// AC-9: past 500 series the extra ones are dropped in a stable order: core's
// count first, and the modules share the rest in the order of their IDs. They
// are logged once, also when more join them. module-sdk AC-12: every
// collection says how many each namespace lost, for the module host's event.
func TestSeriesOverTheNumberPerAgentAreDropped(test *testing.T) {
	limits, logs := testLimits()
	for range 3 {
		// Modules in no particular order, and core last.
		samples := slices.Concat(numberedSamples("services", 200), numberedSamples("docker", 200), numberedSamples("core", 250))
		want := seriesTexts(slices.Concat(numberedSamples("core", 250), numberedSamples("docker", 200), numberedSamples("services", 50)))
		kept, overLimit := limits.apply(samples)
		if got := seriesTexts(kept); !slices.Equal(got, want) {
			test.Fatalf("kept %d series that aren't core's 250, docker's 200 and the first 50 of services: %q", len(got), got)
		}
		if want := map[string]int{"services": 150}; !maps.Equal(overLimit, want) {
			test.Fatalf("reported %v over the limit, want %v", overLimit, want)
		}
	}
	if lines := strings.Count(logs.String(), "\n"); lines != 1 || !strings.Contains(logs.String(), `"newlyDropped":150`) {
		test.Errorf("want one line about 150 series:\n%s", logs)
	}
	if !strings.Contains(logs.String(), `services.series{label=\"0050\"}`) {
		test.Errorf("the log doesn't name the first series dropped:\n%s", logs)
	}

	logs.Reset()
	limits.apply(slices.Concat(numberedSamples("core", 250), numberedSamples("docker", 200), numberedSamples("services", 201)))
	if !strings.Contains(logs.String(), `"newlyDropped":1,`) {
		test.Errorf("want a line about the one series that is new:\n%s", logs)
	}
}

// module-sdk AC-12: core's series count first also against a module whose
// ID sorts before core.
func TestCoreSeriesCountFirstWhateverTheModuleIDs(test *testing.T) {
	limits, _ := testLimits()
	kept, overLimit := limits.apply(slices.Concat(numberedSamples("backup", 300), numberedSamples("core", 300)))
	want := seriesTexts(slices.Concat(numberedSamples("core", 300), numberedSamples("backup", 200)))
	if got := seriesTexts(kept); !slices.Equal(got, want) {
		test.Errorf("kept %d series that aren't core's 300 and the first 200 of backup", len(got))
	}
	if want := map[string]int{"backup": 100}; !maps.Equal(overLimit, want) {
		test.Errorf("reported %v over the limit, want %v", overLimit, want)
	}
}

// AC-9: exactly 500 series fit, and those that break a limit don't count.
func TestExactlyTheNumberPerAgentFits(test *testing.T) {
	limits, logs := testLimits()
	samples := append([]*agentprotocol.MetricSample{testSample("core", "series", "")}, numberedSamples("core", agentprotocol.MaximumSeriesPerAgent)...)
	kept, overLimit := limits.apply(samples)
	if len(kept) != agentprotocol.MaximumSeriesPerAgent {
		test.Errorf("kept %d series, want %d", len(kept), agentprotocol.MaximumSeriesPerAgent)
	}
	if len(overLimit) != 0 {
		test.Errorf("reported %v over the limit, want none", overLimit)
	}
	if strings.Contains(logs.String(), "newlyDropped") {
		test.Errorf("logged a drop:\n%s", logs)
	}
}

// AC-9 (settled: a bounded memory of what was logged): series whose names
// keep changing fill neither the memory nor the log.
func TestMemoryOfLoggedSeriesIsBounded(test *testing.T) {
	limits, logs := testLimits()
	for number := range 2 * maximumLoggedSeries {
		limits.apply([]*agentprotocol.MetricSample{testSample("core", "series", fmt.Sprintf("\n%d%s", number, strings.Repeat("a", 10_000)))})
	}
	if len(limits.loggedSeries) != maximumLoggedSeries {
		test.Errorf("remembers %d series, want %d", len(limits.loggedSeries), maximumLoggedSeries)
	}
	// One more says that the rest isn't logged.
	if lines := strings.Count(logs.String(), "\n"); lines != maximumLoggedSeries+1 {
		test.Errorf("logged %d lines, want %d", lines, maximumLoggedSeries+1)
	}
	if bytesPerLine := logs.Len() / maximumLoggedSeries; bytesPerLine > 2*maximumLoggedTextBytes {
		test.Errorf("logged %d bytes for each series", bytesPerLine)
	}
}
