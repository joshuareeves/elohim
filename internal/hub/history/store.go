// Package history keeps the metric samples that agents report, and their
// rollups, for as long as the retention settings say
// (docs/specs/m1/metrics-store.md).
package history

import (
	"context"

	"elohim/internal/shared/agentprotocol"
)

// MetricsStore stores the machines' metric history. SQLiteStore is the one
// implementation today; code that stores samples takes this interface, so
// that another database can replace it (ARCHITECTURE.md §8).
type MetricsStore interface {
	// Write stores one batch of samples of the machine with machineID, which
	// must come from the connection's certificate and never from the batch.
	// Each sample must have passed agentprotocol.CheckMetricSample.
	//
	// The batch is stored whole, apart from the samples it returns as
	// dropped, or not at all: after an error nothing of it is stored and the
	// agent must send it again. Storing a batch twice is safe, since the
	// samples already stored are dropped as repeated. It's safe for
	// concurrent use.
	Write(ctx context.Context, machineID string, samples []*agentprotocol.MetricSample) (Drops, error)
}

// Drops counts the samples of a batch that Write didn't store. Each one has
// a single reason, the first that applies in the order of the fields.
type Drops struct {
	// TooOldCount is for a timestamp more than 24 hours before the hub's clock.
	TooOldCount int
	// TooFarAheadCount is for a timestamp more than 60 seconds after the
	// hub's clock.
	TooFarAheadCount int
	// OverSeriesLimitCount is for a new series on a machine that already has
	// agentprotocol.MaximumSeriesPerAgent of them.
	OverSeriesLimitCount int
	// RepeatedCount is for a timestamp its series already has a sample at,
	// whatever the value: normal after a reconnect, when an agent sends again
	// what wasn't acknowledged.
	RepeatedCount int
	// TooFrequentCount is for another sample of the series in the same whole
	// second of Unix time.
	TooFrequentCount int
}
