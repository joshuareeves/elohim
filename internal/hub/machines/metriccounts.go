package machines

import "time"

// MetricRejectionReason is why the hub rejected a whole batch of a machine's
// metric samples, with the values of the API's MetricRejectionReason: the
// codes of agentprotocol.SampleRejectionReason for a batch with a sample that
// breaks the protocol's limits, and the two below.
type MetricRejectionReason string

const (
	// RejectionEmptyBatch is a batch without samples.
	RejectionEmptyBatch MetricRejectionReason = "emptyBatch"
	// RejectionTooManySamples is a batch of more than
	// agentprotocol.MaximumSamplesPerBatch samples.
	RejectionTooManySamples MetricRejectionReason = "tooManySamples"
)

// MetricDropReason is why the hub dropped a single sample of a batch it
// accepted, with the values of the API's MetricDropReason. history.Drops
// says when each applies.
type MetricDropReason string

const (
	// DropTooOld counts history.Drops.TooOldCount.
	DropTooOld MetricDropReason = "tooOld"
	// DropTooFarAhead counts history.Drops.TooFarAheadCount.
	DropTooFarAhead MetricDropReason = "tooFarAhead"
	// DropOverSeriesLimit counts history.Drops.OverSeriesLimitCount.
	DropOverSeriesLimit MetricDropReason = "overSeriesLimit"
	// DropRepeated counts history.Drops.RepeatedCount. Some are normal: an
	// agent sends again what wasn't acknowledged when a connection ended, as
	// at every certificate renewal.
	DropRepeated MetricDropReason = "repeated"
	// DropTooFrequent counts history.Drops.TooFrequentCount.
	DropTooFrequent MetricDropReason = "tooFrequent"
)

// MetricCounts is how much of a machine's metrics the hub hasn't stored since
// it started, by reason. A reason that hasn't happened isn't in its map.
type MetricCounts struct {
	// RejectedBatches counts batches.
	RejectedBatches map[MetricRejectionReason]MetricCount
	// DroppedSamples counts samples of batches that were accepted.
	DroppedSamples map[MetricDropReason]MetricCount
}

// MetricCount is how often something happened to a machine's metrics.
type MetricCount struct {
	Count int64
	// LastAt is when it happened last, by the hub's clock.
	LastAt time.Time
}
