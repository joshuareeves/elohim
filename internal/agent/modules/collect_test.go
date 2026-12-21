//go:build faultinjection

package modules

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"elohim/internal/shared/agentprotocol"
	"elohim/sdk"
	"elohim/sdk/conformance/faultinjection"
)

// AC-12: Collect's samples get the module's ID as their namespace, from the
// host, and keep no timestamp, so the collector stamps them; the modules come
// by ID. A series repeated in one answer keeps its first sample. A sample
// with too many labels, or too long a name, label name or label value, is
// refused as output before its labels are copied; one that breaks the protocol's other limits is left
// for the limits stage.
func TestCollectedSamplesAreNamespacedByTheHost(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		labels := map[string]string{"index": "0"}
		manyLabels := map[string]string{}
		for index := range agentprotocol.MaximumLabelsPerSeries + 1 {
			manyLabels[fmt.Sprintf("label_%d", index)] = "value"
		}
		fixture := newFixtureOf(test, func(probe *faultinjection.Probe) sdk.Constructor {
			return func() sdk.Module {
				return &variant{Module: probe.Constructor()(), collect: func(context.Context) ([]sdk.Sample, error) {
					return []sdk.Sample{
						{Name: "series", Labels: labels, Value: 1},
						{Name: "series", Labels: map[string]string{"index": "0"}, Value: 2},
						{Name: "series", Labels: map[string]string{"index": "1"}, Value: 3},
						{Name: "Invalid", Value: 4},
						{Name: "Invalid", Value: 5},
						{Name: strings.Repeat("n", agentprotocol.MaximumMetricNameBytes+1), Value: 6},
						{Name: "many_labels", Labels: manyLabels, Value: 7},
						{Name: "long_label_name", Labels: map[string]string{strings.Repeat("l", agentprotocol.MaximumLabelNameBytes+1): "value"}, Value: 8},
						{Name: "long_label_value", Labels: map[string]string{"label": strings.Repeat("v", agentprotocol.MaximumLabelValueBytes+1)}, Value: 9},
					}, nil
				}}
			}
		}, map[string]sdk.Constructor{"another": renamed(faultinjection.NewProbe(), "another")})
		fixture.apply(test, enable(`{}`, 1), Setting{ID: "another", Config: []byte(`{}`), Revision: 1})
		samples := fixture.host.Collect(context.Background())
		got := make([]string, 0, len(samples))
		for _, sample := range samples {
			got = append(got, fmt.Sprintf("%s.%s %v=%v@%d", sample.GetNamespace(), sample.GetName(), sample.GetLabels(), sample.GetValue(),
				sample.GetTimestampUnixMilliseconds()))
		}
		want := []string{
			"another.series map[index:0]=1@0",
			"fault_injection.series map[index:0]=1@0",
			"fault_injection.series map[index:1]=3@0",
			"fault_injection.Invalid map[]=4@0",
			"fault_injection.Invalid map[]=5@0",
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			test.Errorf("collected\n%q, want\n%q", got, want)
		}
		if lines := fixture.logs.count(`"msg":"refusing a module's output`); lines != 1 {
			test.Errorf("logged %d lines about refused samples, want 1:\n%s", lines, fixture.logs)
		}
		labels["index"] = "changed"
		if samples[1].GetLabels()["index"] != "0" {
			test.Error("a sample shares its labels with the module")
		}
	})
}

// AC-12 (settled: all or nothing): a module disabled or reconfigured while
// its Collect runs adds nothing to the collection.
func TestCollectFromAModuleReconfiguredMeanwhileIsDropped(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		reconfigure := make(chan struct{})
		fixture := newFixtureOf(test, func(probe *faultinjection.Probe) sdk.Constructor {
			return func() sdk.Module {
				implementation := probe.Constructor()()
				return &variant{Module: implementation, collect: func(ctx context.Context) ([]sdk.Sample, error) {
					reconfigure <- struct{}{}
					<-reconfigure
					return implementation.Collect(ctx)
				}}
			}
		}, nil)
		fixture.apply(test, enable(`{}`, 1))
		collected := make(chan []*agentprotocol.MetricSample, 1)
		go func() { collected <- fixture.host.Collect(context.Background()) }()
		<-reconfigure
		fixture.apply(test, enable(`{}`, 2))
		reconfigure <- struct{}{}
		if samples := <-collected; len(samples) != 0 {
			test.Errorf("collected %d samples from the instance replaced meanwhile", len(samples))
		}
		fixture.wantState(test, faultinjection.ModuleID, StateRunning, "")
	})
}

// AC-12: a module that loses series to the limit gets one event saying so,
// from module core, naming it and the count, outside its rate limit; again
// only once it's configured anew. Namespaces that aren't a running module's
// get none. An event the full queue couldn't take is raised at the next
// collection that loses series.
func TestSeriesOverTheLimitRaiseOneEventPerConfiguration(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixture(test, nil)
		// Its whole burst used, so a rate-limited event would be dropped.
		fixture.apply(test, enable(fmt.Sprintf(`{"eventCount":%d}`, eventBurst), 1))
		synctest.Wait()
		fixture.receivedEvents()
		overLimit := map[string]int{faultinjection.ModuleID: 100, sdk.CoreModuleID: 3, "unknown": 1}
		wantEvent := Event{
			Module: sdk.CoreModuleID, Name: SeriesLimitEvent, Time: time.Now(),
			Summary: "The module fault_injection has more series than fit: 100 dropped, over the limit of 500 per machine.",
		}
		for range 3 {
			fixture.host.SeriesOverLimit(overLimit)
		}
		if received := fixture.receivedEvents(); len(received) != 1 || received[0] != wantEvent {
			test.Errorf("received %+v, want only %+v", received, wantEvent)
		}
		if len(wantEvent.Summary) > sdk.MaximumEventSummarySize {
			test.Errorf("the summary is %d bytes", len(wantEvent.Summary))
		}

		fixture.apply(test, enable(`{}`, 2))
		fixture.host.SeriesOverLimit(overLimit)
		fixture.host.SeriesOverLimit(overLimit)
		if received := fixture.receivedEvents(); len(received) != 1 {
			test.Errorf("received %d events after a reconfigure, want 1", len(received))
		}

		fixture.apply(test, enable(`{}`, 3))
		for range eventQueueSize {
			fixture.host.events <- Event{Name: "filler"}
		}
		fixture.host.SeriesOverLimit(overLimit)
		if received := fixture.receivedEvents(); len(received) != eventQueueSize {
			test.Errorf("received %d events past a full queue", len(received)-eventQueueSize)
		}
		fixture.host.SeriesOverLimit(overLimit)
		if received := fixture.receivedEvents(); len(received) != 1 {
			test.Errorf("received %d events once the queue had room, want the one it couldn't take", len(received))
		}

		fixture.apply(test)
		fixture.host.SeriesOverLimit(overLimit)
		if received := fixture.receivedEvents(); len(received) != 0 {
			test.Errorf("a disabled module got %+v", received)
		}
	})
}
