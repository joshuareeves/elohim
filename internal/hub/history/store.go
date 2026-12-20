// Package history keeps the metric samples that agents report, and their
// rollups, for as long as the retention settings say
// (docs/specs/m1/metrics-store.md).
package history

import (
	"context"
	"errors"

	"elohim/internal/shared/agentprotocol"
)

// ErrReadTimeout is returned by ReadHistory and ReadLatest when a read took
// longer than the store gives one. A context of the caller's that ends first
// gives that context's error instead.
var ErrReadTimeout = errors.New("the read took too long")

// MetricsStore stores the machines' metric history. SQLiteStore is the one
// implementation today; code that stores or reads samples takes this
// interface, so that another database can replace it (ARCHITECTURE.md §8).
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

	// ReadHistory returns one metric of one machine over a range of time, for
	// a chart. Use ReadLatest for the current value, which it reads without
	// the range. A metric, machine or label nothing is stored of isn't an
	// error: the answer then has no series. It returns ErrReadTimeout if it
	// takes too long. It's safe for concurrent use and doesn't hold up Write.
	ReadHistory(ctx context.Context, query Query) (Answer, error)

	// ReadLatest returns the newest stored sample of each series of one
	// metric on every machine, ordered by machine and labels, never nil.
	//
	// It's the newest whatever its age: a machine that is down, or a disk
	// that was unplugged, keeps its last sample until the raw samples'
	// retention ends. Whether one still counts as current is for the caller
	// to decide, from its time. It returns ErrReadTimeout if it takes too
	// long. It's safe for concurrent use and doesn't hold up Write.
	ReadLatest(ctx context.Context, namespace, name string) ([]LatestSample, error)
}

// Query is what ReadHistory is asked for. The caller has checked it: From is
// 0 or more and before To, and Points is at least 1.
type Query struct {
	MachineID string
	// Namespace and Name are the metric's, such as core and cpu_usage_ratio.
	Namespace, Name string
	// Labels are what a series must have to be returned: these, with exactly
	// these values, and any others. Empty or nil for every series.
	Labels map[string]string
	// From and To are the range in Unix milliseconds, with To excluded. To
	// may lie in the future.
	From, To int64
	// Points is the most points a series may have in the answer.
	Points int
}

// Answer is a metric's history, at the finest resolution that is still
// stored for the whole range and fits the points asked for.
//
// Samples are merged into buckets of one length, whose edges depend only on
// the range and the points, so answers for several metrics have points at the
// same times. The buckets at either end are whole: the first can start before
// the range, and the last end after it. If the range is short enough for
// every collection to have a point, samples are returned as they are.
type Answer struct {
	// PointIntervalMilliseconds is how far apart the points of a series
	// normally are. A bucket without samples has no point, so a longer
	// distance means that samples are missing.
	PointIntervalMilliseconds int64
	// Series are those with a point in the range, ordered by their labels;
	// never nil.
	Series []Series
}

// Series is one series of an Answer.
type Series struct {
	// Labels is never nil.
	Labels map[string]string
	// Points has at least one, oldest first.
	Points []Point
}

// Point is one point of a chart. Of a single sample the average, minimum and
// maximum are its value.
type Point struct {
	// Time is the start of the point's bucket, or the sample's own time, in
	// Unix milliseconds.
	Time                      int64
	Average, Minimum, Maximum float64
}

// LatestSample is the newest sample of one series.
type LatestSample struct {
	MachineID string
	// Labels is never nil.
	Labels map[string]string
	// Time is the sample's timestamp in Unix milliseconds, by the agent's
	// clock.
	Time  int64
	Value float64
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

// Count returns how many samples weren't stored, for whatever reason.
func (drops Drops) Count() int {
	return drops.TooOldCount + drops.TooFarAheadCount + drops.OverSeriesLimitCount + drops.RepeatedCount + drops.TooFrequentCount
}
