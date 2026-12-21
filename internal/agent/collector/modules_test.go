//go:build faultinjection

package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"elohim/internal/agent/modules"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
	"elohim/sdk"
	"elohim/sdk/conformance/faultinjection"
)

// delivery is one collection the schedule delivered.
type delivery struct {
	// deliveredAt is when it was delivered, and collectedAt its samples'
	// time.
	deliveredAt, collectedAt time.Duration
	samples                  []*agentprotocol.MetricSample
}

// moduleScheduleTest runs the schedule for 46 seconds, with the core giving
// coreCount series and the fault-injection module enabled with config, and
// returns what was delivered, the module's probe and the host. Call it in a
// synctest bubble; the host is closed as the test ends.
func moduleScheduleTest(test *testing.T, coreCount int, config string) ([]delivery, *faultinjection.Probe, *modules.Host) {
	test.Helper()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	probe := faultinjection.NewProbe()
	host := modules.New(context.Background(), map[string]sdk.Constructor{faultinjection.ModuleID: probe.Constructor()}, time.Now, logger)
	test.Cleanup(func() {
		host.Close()
		probe.Release()
	})
	if _, applyError := host.Apply(context.Background(), []modules.Setting{
		{ID: faultinjection.ModuleID, Config: json.RawMessage(config), Revision: 1},
	}); applyError != nil {
		test.Fatal(applyError)
	}
	started := time.Now()
	var deliveries []delivery
	collections := &schedule{
		readCore: func(context.Context, time.Time) []*agentprotocol.MetricSample {
			return numberedSamples(metrics.CoreNamespace, coreCount)
		},
		modules: host,
		limits:  newSampleLimits(logger),
		now:     time.Now,
		deliver: func(samples []*agentprotocol.MetricSample) {
			deliveries = append(deliveries, delivery{
				deliveredAt: time.Since(started), collectedAt: time.UnixMilli(samples[0].GetTimestampUnixMilliseconds()).Sub(started), samples: samples,
			})
		},
	}
	scheduleContext, stopSchedule := context.WithCancel(context.Background())
	ticker := time.NewTicker(collectionInterval)
	defer ticker.Stop()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		collections.run(scheduleContext, ticker.C)
	}()
	time.Sleep(46 * time.Second)
	stopSchedule()
	<-finished
	return deliveries, probe, host
}

// AC-12: a module's Collect runs on the core collector's 15-second schedule.
// Its samples, in its namespace, join each collection with the core's time,
// and the core's series count first against the limit of 500: past it, the
// module's are dropped, and it gets one event saying so.
func TestModuleSamplesJoinEachCollectionAfterTheCore(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		deliveries, probe, host := moduleScheduleTest(test, 250, `{"seriesCount":600}`)
		if len(deliveries) != 4 || probe.Counts().Collect != 4 {
			test.Fatalf("delivered %d collections and called Collect %d times, want 4 each", len(deliveries), probe.Counts().Collect)
		}
		for deliveryIndex, delivered := range deliveries {
			if want := time.Duration(deliveryIndex) * collectionInterval; delivered.collectedAt != want {
				test.Errorf("collection %d was taken at %v, want %v", deliveryIndex, delivered.collectedAt, want)
			}
			fromModule := make([]string, 0, len(delivered.samples))
			for sampleIndex, sample := range delivered.samples {
				wantNamespace := metrics.CoreNamespace
				if sampleIndex >= 250 {
					wantNamespace = faultinjection.ModuleID
					fromModule = append(fromModule, sample.GetLabels()["index"])
				}
				if sample.GetNamespace() != wantNamespace || sample.GetTimestampUnixMilliseconds() != delivered.samples[0].GetTimestampUnixMilliseconds() {
					test.Fatalf("sample %d of collection %d is %v, want %s's at the collection's time", sampleIndex, deliveryIndex, sample, wantNamespace)
				}
			}
			if len(delivered.samples) != agentprotocol.MaximumSeriesPerAgent || fromModule[0] != "0" || fromModule[249] != "249" {
				test.Errorf("collection %d holds %d samples, the module's from %v", deliveryIndex, len(delivered.samples), fromModule)
			}
		}
		var limitEvents []modules.Event
		for waiting := len(host.Events()); waiting > 0; waiting-- {
			if event := <-host.Events(); event.Name == modules.SeriesLimitEvent {
				limitEvents = append(limitEvents, event)
			}
		}
		if len(limitEvents) != 1 || limitEvents[0].Module != sdk.CoreModuleID ||
			limitEvents[0].Summary != fmt.Sprintf("The module %s has more series than fit: 350 dropped, over the limit of 500 per machine.", faultinjection.ModuleID) {
			test.Errorf("raised %+v, want one series limit event", limitEvents)
		}
	})
}

// AC-5: a module whose Collect hangs or panics doesn't interrupt the core's
// metrics: a hang delays one collection by five seconds at most, which keeps
// its time, and every collection holds the core's samples. The module is
// failed and left out from then on.
func TestMisbehavingModuleLeavesCoreMetricsUninterrupted(test *testing.T) {
	cases := []struct {
		fault string
		want  []time.Duration
	}{
		{fault: faultinjection.FaultHang, want: []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, 45 * time.Second}},
		{fault: faultinjection.FaultPanic, want: []time.Duration{0, 15 * time.Second, 30 * time.Second, 45 * time.Second}},
	}
	for _, testCase := range cases {
		test.Run(testCase.fault, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				deliveries, probe, host := moduleScheduleTest(test, 3, fmt.Sprintf(`{"collect":%q}`, testCase.fault))
				var deliveredAt, collectedAt []time.Duration
				for _, delivered := range deliveries {
					deliveredAt = append(deliveredAt, delivered.deliveredAt)
					collectedAt = append(collectedAt, delivered.collectedAt)
					if len(delivered.samples) != 3 || delivered.samples[2].GetNamespace() != metrics.CoreNamespace {
						test.Errorf("a collection holds %v, want the core's 3 samples", delivered.samples)
					}
				}
				if !slices.Equal(deliveredAt, testCase.want) {
					test.Errorf("delivered at %v, want %v", deliveredAt, testCase.want)
				}
				if want := []time.Duration{0, 15 * time.Second, 30 * time.Second, 45 * time.Second}; !slices.Equal(collectedAt, want) {
					test.Errorf("collected at %v, want %v", collectedAt, want)
				}
				if calls := probe.Counts().Collect; calls != 1 {
					test.Errorf("Collect was called %d times, want once", calls)
				}
				if states := host.States(); states[0].State != modules.StateFailed {
					test.Errorf("the module is %+v, want failed", states[0])
				}
			})
		})
	}
}
