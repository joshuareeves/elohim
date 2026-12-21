package collector

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"elohim/internal/shared/agentprotocol"
)

// AC-4, AC-6: Start reads the machine under the host root it is given, at
// once and every 15 seconds, and stops when told to. The bubble's clock jumps
// ahead whenever everything in it waits.
func TestStartCollectsEveryFifteenSeconds(test *testing.T) {
	machine := emptyMachine(test, test.TempDir())
	machine.write("proc/uptime", "1234.50 99.00\n")
	logger := slog.New(slog.NewJSONHandler(machine.logs, nil))
	synctest.Test(test, func(test *testing.T) {
		started := time.Now()
		var collectedAfter []time.Duration
		stop := Start(context.Background(), machine.root, time.Now, noModules{}, func(samples []*agentprotocol.MetricSample) {
			if len(samples) != 1 || samples[0].GetValue() != 1234.5 {
				test.Errorf("collected %v, want only the uptime of the machine under the host root", samples)
			}
			collectedAfter = append(collectedAfter, time.UnixMilli(samples[0].GetTimestampUnixMilliseconds()).Sub(started))
		}, logger)
		time.Sleep(46 * time.Second)
		stop()
		want := []time.Duration{0, 15 * time.Second, 30 * time.Second, 45 * time.Second}
		if !slices.Equal(collectedAfter, want) {
			test.Errorf("collected after %v, want %v", collectedAfter, want)
		}
		time.Sleep(time.Minute)
		if len(collectedAfter) != len(want) {
			test.Error("collected after it was stopped")
		}
	})
}
