package collector

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
)

// wantValues fails the test for every series that is missing, extra or has
// another value.
func wantValues(test *testing.T, got, want map[string]float64) {
	test.Helper()
	problems := differences(got, want)
	for _, problem := range problems {
		test.Error(problem)
	}
}

func differences(got, want map[string]float64) []string {
	var problems []string
	for series, wantValue := range want {
		gotValue, found := got[series]
		if !found {
			problems = append(problems, fmt.Sprintf("%s is missing", series))
		} else if math.Abs(gotValue-wantValue) > 1e-9*math.Max(1, math.Abs(wantValue)) {
			problems = append(problems, fmt.Sprintf("%s is %v, want %v", series, gotValue, wantValue))
		}
	}
	for series, gotValue := range got {
		if _, isWanted := want[series]; !isWanted {
			problems = append(problems, fmt.Sprintf("%s (%v) isn't wanted", series, gotValue))
		}
	}
	slices.Sort(problems)
	return problems
}

// without returns the values whose series doesn't start with any of prefixes.
func without(values map[string]float64, prefixes ...string) map[string]float64 {
	rest := maps.Clone(values)
	for series := range values {
		for _, prefix := range prefixes {
			if strings.HasPrefix(series, prefix) {
				delete(rest, series)
			}
		}
	}
	return rest
}

// intervalSeries are the series computed over an interval, which a first
// collection can't have.
var intervalSeries = []string{"core.cpu_", "core.disk_read_", "core.disk_write_", "core.network_"}

// The totals: the sums of the rates of the devices that have one.
const (
	diskReadTotal  = "core.disk_read_total_bytes_per_second{}"
	diskWriteTotal = "core.disk_write_total_bytes_per_second{}"
	receiveTotal   = "core.network_receive_total_bytes_per_second{}"
	transmitTotal  = "core.network_transmit_total_bytes_per_second{}"
)
