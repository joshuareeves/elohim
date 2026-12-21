package collector

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

// noModules is an agent without modules.
type noModules struct{}

func (noModules) Collect(context.Context) []*agentprotocol.MetricSample { return nil }

func (noModules) SeriesOverLimit(map[string]int) {}

// testSchedule returns a schedule that reads one sample per collection and
// records when each delivered collection was made.
func testSchedule(now func() time.Time, duringRead func()) (collections *schedule, delivered *[]int64) {
	delivered = &[]int64{}
	return &schedule{
		readCore: func(context.Context, time.Time) []*agentprotocol.MetricSample {
			duringRead()
			return []*agentprotocol.MetricSample{{Namespace: metrics.CoreNamespace, Name: metrics.UptimeSeconds}}
		},
		modules: noModules{},
		limits:  newSampleLimits(slog.New(slog.NewJSONHandler(io.Discard, nil))),
		now:     now,
		deliver: func(samples []*agentprotocol.MetricSample) {
			*delivered = append(*delivered, samples[0].GetTimestampUnixMilliseconds())
		},
	}, delivered
}

// AC-4 (settled: wiring): metrics are collected at the start and at each tick
// after it. A tick that comes while a collection is still running is skipped,
// not made up for afterwards. Run in a synctest bubble, whose Wait returns
// once the schedule has nothing left to do.
func TestScheduleSkipsTicksWhileCollecting(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		now := time.UnixMilli(1_000)
		// Holds one tick, like a time.Ticker's.
		ticks := make(chan time.Time, 1)
		isSlow := false
		collections, delivered := testSchedule(func() time.Time { return now }, func() {
			if isSlow {
				isSlow = false
				ticks <- now
			}
		})
		scheduleContext, stopSchedule := context.WithCancel(context.Background())
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			collections.run(scheduleContext, ticks)
		}()
		tickAt := func(milliseconds int64, isSlowCollection bool) {
			synctest.Wait()
			now, isSlow = time.UnixMilli(milliseconds), isSlowCollection
			ticks <- now
			synctest.Wait()
		}

		tickAt(16_000, false)
		tickAt(31_000, true)
		tickAt(61_000, false)
		stopSchedule()
		<-finished
		if want := []int64{1_000, 16_000, 31_000, 61_000}; !slices.Equal(*delivered, want) {
			test.Errorf("collected at %v, want %v", *delivered, want)
		}
	})
}

// AC-9 (settled: the order within core): series without labels come first,
// then the others in the order of the spec's table, and the CPU's cores last.
func TestCoreSeriesOrderFollowsTheSpecificationTable(test *testing.T) {
	specification, openError := os.Open("../../../docs/specs/m1/metrics-collection.md")
	if openError != nil {
		test.Fatal(openError)
	}
	defer func() {
		if closeError := specification.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	seriesName := regexp.MustCompile("`([a-z_]+)`")
	var unlabeled, labeled []string
	lines := bufio.NewScanner(specification)
	for lines.Scan() {
		// A row: "| `name`, `name` | labels | notes |".
		cells := strings.Split(strings.TrimSpace(lines.Text()), "|")
		if len(cells) != 5 {
			continue
		}
		for _, match := range seriesName.FindAllStringSubmatch(cells[1], -1) {
			switch {
			case match[1] == metrics.CPUCoreUsageRatio:
			case strings.TrimSpace(cells[2]) == "—":
				unlabeled = append(unlabeled, match[1])
			default:
				labeled = append(labeled, match[1])
			}
		}
	}
	if scanError := lines.Err(); scanError != nil {
		test.Fatal(scanError)
	}
	want := slices.Concat(unlabeled, labeled, []string{metrics.CPUCoreUsageRatio})
	if !slices.Equal(coreSeriesOrder, want) {
		test.Errorf("the order is\n%q, want\n%q", coreSeriesOrder, want)
	}
}
