package metrics

import (
	"bufio"
	"bytes"
	"os"
	"regexp"
	"strings"
	"testing"
)

// metricsCollectionSpecification holds the "Core series" table coreSeries mirrors.
const metricsCollectionSpecification = "../../../docs/specs/m1/metrics-collection.md"

// backtickedName matches a name in backticks in the table's first column.
var backtickedName = regexp.MustCompile("`([a-z_]+)`")

// specificationCoreSeries reads the series names from the first column of the spec's
// "Core series" table.
func specificationCoreSeries(test *testing.T) map[string]struct{} {
	test.Helper()
	specification, readError := os.ReadFile(metricsCollectionSpecification)
	if readError != nil {
		test.Fatalf("reading the metrics collection spec: %v", readError)
	}

	names := map[string]struct{}{}
	inSection, inTable := false, false
	scanner := bufio.NewScanner(bytes.NewReader(specification))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.Contains(line, "**Core series,**") {
			inSection = true
			continue
		}
		if !inSection {
			continue
		}
		isTableRow := strings.HasPrefix(line, "|")
		if inTable && !isTableRow {
			break
		}
		if !isTableRow {
			continue
		}
		inTable = true
		cells := strings.Split(line, "|")
		// cells[0] is empty (the row starts with "|"); cells[1] holds the
		// series names. The header row and the separator row have none.
		for _, match := range backtickedName.FindAllStringSubmatch(cells[1], -1) {
			names[match[1]] = struct{}{}
		}
	}
	if scanError := scanner.Err(); scanError != nil {
		test.Fatalf("reading the metrics collection spec: %v", scanError)
	}
	if len(names) == 0 {
		test.Fatal("found no Core series table in the metrics collection spec")
	}
	return names
}

// The core series list matches the spec's table exactly, so the two can't
// drift apart (ui-shell AC-7 checks metrics bindings against this list).
func TestCoreSeriesMatchTheSpecificationTable(test *testing.T) {
	specificationNames := specificationCoreSeries(test)
	for name := range specificationNames {
		if !IsCoreSeries(name) {
			test.Errorf("the spec lists core series %q, which IsCoreSeries doesn't know", name)
		}
	}
	for name := range coreSeries {
		if _, inSpecification := specificationNames[name]; !inSpecification {
			test.Errorf("IsCoreSeries knows %q, which the spec's table doesn't list", name)
		}
	}
}

func TestIsCoreSeriesRefusesOtherNames(test *testing.T) {
	for _, name := range []string{"", "core.cpu_usage_ratio", "cpu_usage", "round_trip_seconds"} {
		if IsCoreSeries(name) {
			test.Errorf("IsCoreSeries(%q) is true, want false", name)
		}
	}
}
