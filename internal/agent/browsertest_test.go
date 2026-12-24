package agent

import (
	"context"
	"io"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"elohim/extensions/agent/diagnostics"
	"elohim/internal/agent/collector"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
	"elohim/sdk"
)

// madeUpCollectionInterval is the real collector's interval.
const madeUpCollectionInterval = 15 * time.Second

// TestAgentForBrowserTests is the agent of the browser tests' live flows
// (web/e2e/live.spec.ts, liveHost.spec.ts and settingsFlow.spec.ts), which task
// e2e builds with go test -c and starts with ELOHIM_BROWSER_TEST_AGENT set. It's the
// agent's own run command, configured from its ELOHIM_AGENT_* variables, with
// metrics that are made up and all below the hub's thresholds: a nearly full
// disk on the machine that runs the tests can't turn the host critical.
// Enrollment, heartbeat, streaming and the diagnostics module are the shipped
// code. That module's self-test has no program to start here, so it fails. It
// runs until SIGTERM or SIGINT.
func TestAgentForBrowserTests(test *testing.T) {
	if os.Getenv("ELOHIM_BROWSER_TEST_AGENT") == "" {
		test.Skip("only the browser tests run this agent (task e2e)")
	}
	config, configError := LoadRunConfig(nil, os.Getenv, io.Discard)
	if configError != nil {
		test.Fatal(configError)
	}
	signalContext, stopSignals := signal.NotifyContext(test.Context(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	registry := map[string]sdk.Constructor{
		diagnostics.ModuleID: diagnostics.New(diagnostics.Options{
			Executable:   func() (string, error) { return filepath.Join(config.StateDirectory, "no-program-here"), nil },
			SocketFolder: config.StateDirectory,
		}),
	}
	if runError := run(signalContext, config, registry, logger, func() {}, startMadeUpCollection); runError != nil {
		test.Fatal(runError)
	}
}

// startMadeUpCollection is a collectionStarter whose collections are made up
// by madeUpSamples, at once and then at the real collector's interval, each
// with the modules' real samples of that moment.
func startMadeUpCollection(
	ctx context.Context, _ string, now func() time.Time, modules collector.Modules, deliver func([]*agentprotocol.MetricSample), _ *slog.Logger,
) func() {
	collectContext, cancelCollecting := context.WithCancel(ctx)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(madeUpCollectionInterval)
		defer ticker.Stop()
		for collection := 0; ; collection++ {
			collectedAt := now()
			samples := madeUpSamples(collectedAt, collection)
			for _, sample := range modules.Collect(collectContext) {
				sample.TimestampUnixMilliseconds = collectedAt.UnixMilli()
				samples = append(samples, sample)
			}
			deliver(samples)
			select {
			case <-collectContext.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancelCollecting()
		<-finished
	}
}

// madeUpSamples returns the collection numbered collection, taken at
// collectedAt: CPU, memory, one disk, network totals and uptime, each a little
// different from the one before, so that a chart has a shape. CPU stays below
// 30%, memory at 25% used and the disk at 40% full.
func madeUpSamples(collectedAt time.Time, collection int) []*agentprotocol.MetricSample {
	const gibibyte = 1 << 30
	wave := math.Sin(float64(collection) / 2)
	sample := func(name string, value float64, labels map[string]string) *agentprotocol.MetricSample {
		return &agentprotocol.MetricSample{
			Namespace: metrics.CoreNamespace, Name: name, Labels: labels, Value: value, TimestampUnixMilliseconds: collectedAt.UnixMilli(),
		}
	}
	root := map[string]string{"mount": "/"}
	return []*agentprotocol.MetricSample{
		sample(metrics.CPUUsageRatio, 0.2+0.08*wave, nil),
		sample(metrics.MemoryUsedBytes, 4*gibibyte, nil),
		sample(metrics.MemoryCachedBytes, (3+wave)*gibibyte, nil),
		sample(metrics.MemoryFreeBytes, (9-wave)*gibibyte, nil),
		sample(metrics.MemoryTotalBytes, 16*gibibyte, nil),
		sample(metrics.DiskUsedBytes, 40*gibibyte, root),
		sample(metrics.DiskTotalBytes, 100*gibibyte, root),
		sample(metrics.NetworkReceiveTotalBytesPerSecond, 200_000+100_000*wave, nil),
		sample(metrics.NetworkTransmitTotalBytesPerSecond, 50_000-20_000*wave, nil),
		sample(metrics.UptimeSeconds, float64(3600+collection*int(madeUpCollectionInterval/time.Second)), nil),
	}
}
