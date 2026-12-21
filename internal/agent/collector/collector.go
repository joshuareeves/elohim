// Package collector takes the agent's core metrics (spec
// m1/metrics-collection): CPU, memory, disk, network, temperatures and
// uptime, every 15 seconds. It holds the schedule, the readers of each
// operating system, and the stage that keeps what is sent within the limits
// the agent shares with the hub. Each collection also takes the samples of
// the agent's modules (spec m1/module-sdk), through Modules.
package collector

import (
	"context"
	"log/slog"
	"time"

	"elohim/internal/shared/agentprotocol"
)

const collectionInterval = 15 * time.Second

// Modules is what a collection takes beside the core: the agent's module
// host. Its calls never overlap: one Collect, then at most one
// SeriesOverLimit, per collection.
type Modules interface {
	// Collect returns the samples of every running module, each in its
	// module's namespace, at most one per series and without timestamps.
	// It runs while the core is read, and the collection waits for it, so it
	// must return within a few seconds whatever a module does.
	Collect(ctx context.Context) []*agentprotocol.MetricSample
	// SeriesOverLimit is told how many series each namespace lost to the
	// limit on their number in a collection, when any did. It may include
	// core.
	SeriesOverLimit(overLimit map[string]int)
}

// Start collects the machine's core metrics in a goroutine of its own, at
// once and every 15 seconds from then, until ctx is cancelled or the
// returned stop is called. Always call stop: it returns once the goroutine
// has ended, which can take as long as a read in progress.
//
// hostRoot is the folder the machine's file system is seen under: "/", or
// where a container mounts its host's root. Only Linux uses it. now is the
// agent's clock, which stamps the samples.
//
// modules gives the modules' samples, collected in parallel with the core's
// and delivered with them, with core's series first against the limit on
// their number.
//
// deliver receives each collection: at least one sample and at most
// agentprotocol.MaximumSeriesPerAgent, all with one timestamp and each
// within the protocol's limits (agentprotocol.CheckMetricSample). The slice
// and the samples are deliver's to keep. It is called from the collecting
// goroutine, so the next collection waits for it: it must not wait for the
// hub.
func Start(
	ctx context.Context, hostRoot string, now func() time.Time, modules Modules, deliver func([]*agentprotocol.MetricSample),
	logger *slog.Logger,
) (stop func()) {
	collectContext, cancelCollecting := context.WithCancel(ctx)
	collections := &schedule{
		readCore: newCoreReader(hostRoot, logger).read,
		modules:  modules,
		limits:   newSampleLimits(logger),
		now:      now,
		deliver:  deliver,
	}
	ticker := time.NewTicker(collectionInterval)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		defer ticker.Stop()
		collections.run(collectContext, ticker.C)
	}()
	return func() {
		cancelCollecting()
		<-finished
	}
}

// schedule runs one collection after another. It isn't safe for concurrent
// use: run owns it.
type schedule struct {
	// readCore returns the core samples of the collection made at
	// collectedAt, without timestamps and in any order.
	readCore func(ctx context.Context, collectedAt time.Time) []*agentprotocol.MetricSample
	modules  Modules
	limits   *sampleLimits
	now      func() time.Time
	deliver  func([]*agentprotocol.MetricSample)
}

// run collects once, and again at each tick, until ctx is cancelled.
func (schedule *schedule) run(ctx context.Context, ticks <-chan time.Time) {
	for {
		schedule.collect(ctx)
		// A ticker keeps one tick for a receiver that is busy. A collection
		// that outlasted its interval would be followed by another at once;
		// that tick is skipped instead.
		select {
		case <-ticks:
		default:
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}

// collect takes one collection, the core's and the modules' at once, and
// delivers it once both are in: a slow module delays the collection, which
// keeps the time it was started at. When ctx is cancelled meanwhile, what was
// read so far is dropped.
func (schedule *schedule) collect(ctx context.Context) {
	collectedAt := schedule.now()
	moduleSamples := make(chan []*agentprotocol.MetricSample, 1)
	go func() {
		moduleSamples <- schedule.modules.Collect(ctx)
	}()
	samples := schedule.readCore(ctx, collectedAt)
	fromModules := <-moduleSamples
	if ctx.Err() != nil {
		return
	}
	// Before the modules' join them: the order is core's own.
	sortCoreSamples(samples)
	samples, overLimit := schedule.limits.apply(append(samples, fromModules...))
	if len(overLimit) > 0 {
		schedule.modules.SeriesOverLimit(overLimit)
	}
	if len(samples) == 0 {
		return
	}
	for _, sample := range samples {
		sample.TimestampUnixMilliseconds = collectedAt.UnixMilli()
	}
	schedule.deliver(samples)
}
