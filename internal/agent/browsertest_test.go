package agent

import (
	"context"
	"io"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"elohim/internal/agent/collector"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

// madeUpCollectionInterval is the real collector's interval.
const madeUpCollectionInterval = 15 * time.Second

// TestAgentForBrowserTests is the agent of the browser tests' live flow
// (web/e2e/liveHost.spec.ts), which task e2e builds with go test -c and
// starts with ELOHIM_BROWSER_TEST_AGENT set. It's the agent's own run command,
// configured from its ELOHIM_AGENT_* variables, with metrics that are made up
// and all below the hub's thresholds: a nearly full disk on the machine that
// runs the tests can't turn the host critical. Enrollment, heartbeat and
// streaming are the shipped code. It runs until SIGTERM or SIGINT.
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
	if runError := run(signalContext, config, nil, logger, func() {}, startMadeUpCollection); runError != nil {
		test.Fatal(runError)
	}
}

// startMadeUpCollection is a collectionStarter whose collections are made up
// by madeUpSamples, at once and then at the real collector's interval.
func startMadeUpCollection(
	ctx context.Context, _ string, now func() time.Time, _ collector.Modules, deliver func([]*agentprotocol.MetricSample), _ *slog.Logger,
) func() {
	collectContext, cancelCollecting := context.WithCancel(ctx)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(madeUpCollectionInterval)
		defer ticker.Stop()
		for collection := 0; ; collection++ {
			deliver(madeUpSamples(now(), collection))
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
