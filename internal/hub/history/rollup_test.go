package history

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"elohim/internal/shared/agentprotocol"
)

// sumTolerance is how far a bucket's sum may be from the expected one, as a
// share of the largest the sum could be: floating-point addition depends on
// the order.
const sumTolerance = 1e-12

// AC-9: a stored sample updates the buckets its time lies in, which start at
// multiples of their length since the Unix epoch.
func TestWriteUpdatesTheBucketsOfASample(test *testing.T) {
	store := newTestStore(test)
	minute := time.Date(2026, time.March, 14, 15, 29, 0, 0, time.UTC)
	store.write(test, testMachineID,
		sampleAt("load_average", minute.Add(-time.Millisecond), 10),
		sampleAt("load_average", minute, 4),
		sampleAt("load_average", minute.Add(15*time.Second), -2),
		sampleAt("load_average", minute.Add(59*time.Second+999*time.Millisecond), 1),
		sampleAt("load_average", minute.Add(time.Minute), 0.5))

	const series = "machine-1 core.load_average{}"
	start := minute.UnixMilli()
	wantOneMinute := []storedBucket{
		{series, start - 60_000, 10, 10, 10, 1}, {series, start, -2, 4, 3, 3}, {series, start + 60_000, 0.5, 0.5, 0.5, 1},
	}
	if buckets := store.storedBuckets(test, oneMinuteBucketsQuery); !reflect.DeepEqual(buckets, wantOneMinute) {
		test.Errorf("one-minute buckets %v, want %v", buckets, wantOneMinute)
	}
	// 15:20 and 15:30.
	wantTenMinute := []storedBucket{{series, start - 9*60_000, -2, 10, 13, 4}, {series, start + 60_000, 0.5, 0.5, 0.5, 1}}
	if buckets := store.storedBuckets(test, tenMinuteBucketsQuery); !reflect.DeepEqual(buckets, wantTenMinute) {
		test.Errorf("ten-minute buckets %v, want %v", buckets, wantTenMinute)
	}
}

// AC-9: a dropped sample touches no rollup, whatever its value.
func TestDroppedSamplesLeaveTheRollupsAlone(test *testing.T) {
	store := newTestStore(test)
	store.write(test, testMachineID, sampleAt("load_average", testStart, 1))
	before := slices.Concat(store.storedBuckets(test, oneMinuteBucketsQuery), store.storedBuckets(test, tenMinuteBucketsQuery))

	drops := store.write(test, testMachineID,
		sampleAt("load_average", testStart, 1), sampleAt("load_average", testStart, 99),
		sampleAt("load_average", testStart.Add(time.Millisecond), -99))

	if drops != (Drops{RepeatedCount: 2, TooFrequentCount: 1}) {
		test.Errorf("dropped %+v, want two repeated and one too frequent", drops)
	}
	after := slices.Concat(store.storedBuckets(test, oneMinuteBucketsQuery), store.storedBuckets(test, tenMinuteBucketsQuery))
	if !reflect.DeepEqual(before, after) {
		test.Errorf("buckets %v after dropped samples, want %v", after, before)
	}
}

// AC-9: a sum too large for a number stays at the largest finite one, either
// way, since an infinite average can't be written as JSON.
func TestSumsStayFinite(test *testing.T) {
	store := newTestStore(test)
	for _, sign := range []float64{1, -1} {
		name := fmt.Sprintf("sign_%d", int(sign+1))
		for offset := range 3 {
			store.write(test, testMachineID, sampleAt(name, testStart.Add(time.Duration(offset)*time.Second), sign*math.MaxFloat64))
		}
	}
	for _, query := range []string{oneMinuteBucketsQuery, tenMinuteBucketsQuery} {
		buckets := store.storedBuckets(test, query)
		if len(buckets) != 2 || buckets[0].sum != -math.MaxFloat64 || buckets[1].sum != math.MaxFloat64 || buckets[0].count != 3 {
			test.Errorf("buckets %v, want sums at the largest finite number either way", buckets)
		}
	}
}

// AC-9: a period's start is at or before its timestamps, also before 1970,
// where a hub's clock can be until it is set.
func TestStartOfPeriod(test *testing.T) {
	for timestamp, want := range map[int64]int64{0: 0, 59_999: 0, 60_000: 60_000, -1: -60_000, -60_000: -60_000, -60_001: -120_000} {
		if start := startOfPeriod(timestamp, millisecondsPerMinute); start != want {
			test.Errorf("the minute of %d starts at %d, want %d", timestamp, start, want)
		}
	}
}

// AC-9: the property test. Samples that arrive out of order, late, repeated
// and in batches of any size give the same raw samples and rollups as the
// same samples arriving once, in order, and both give what a computation
// from the samples alone gives.
func TestRollupsDoNotDependOnHowSamplesArrive(test *testing.T) {
	for seed := range uint64(8) {
		test.Run(fmt.Sprintf("seed %d", seed), func(test *testing.T) {
			//nolint:gosec // G404: the test needs the same numbers for a seed, not unpredictable ones.
			random := rand.New(rand.NewPCG(seed, 0))
			samplesInOrder := randomSamples(random)
			want := bucketsOf(samplesInOrder)

			orderlyStore := newTestStore(test)
			if drops := orderlyStore.write(test, testMachineID, samplesInOrder...); drops != (Drops{}) {
				test.Fatalf("samples in order were dropped: %+v", drops)
			}
			compareBuckets(test, "in order", orderlyStore, want)

			arrivingSamples := slices.Clone(samplesInOrder)
			addedRepeatCount := 0
			for _, sample := range samplesInOrder {
				for random.IntN(3) == 0 {
					arrivingSamples = append(arrivingSamples, sample)
					addedRepeatCount++
				}
			}
			random.Shuffle(len(arrivingSamples), func(first, second int) {
				arrivingSamples[first], arrivingSamples[second] = arrivingSamples[second], arrivingSamples[first]
			})
			disorderlyStore := newTestStore(test)
			var droppedRepeatCount int
			for len(arrivingSamples) > 0 {
				batchSize := min(1+random.IntN(40), len(arrivingSamples))
				drops := disorderlyStore.write(test, testMachineID, arrivingSamples[:batchSize]...)
				if drops != (Drops{RepeatedCount: drops.RepeatedCount}) {
					test.Fatalf("dropped %+v, want only repeats", drops)
				}
				droppedRepeatCount += drops.RepeatedCount
				arrivingSamples = arrivingSamples[batchSize:]
			}
			if droppedRepeatCount != addedRepeatCount {
				test.Errorf("%d samples dropped as repeated, want %d", droppedRepeatCount, addedRepeatCount)
			}
			compareBuckets(test, "out of order", disorderlyStore, want)
			if got, wantSamples := disorderlyStore.storedSamples(test), orderlyStore.storedSamples(test); !reflect.DeepEqual(got, wantSamples) {
				test.Errorf("stored samples %v, want %v", got, wantSamples)
			}
		})
	}
}

// randomSamples returns samples of a few series over the last day, in order
// of time, with at most one per series and second: which of two would be
// stored depends on their order.
func randomSamples(random *rand.Rand) []*agentprotocol.MetricSample {
	var samples []*agentprotocol.MetricSample
	for _, name := range []string{"first", "second", "third"} {
		// Scales far apart, so that sums differ in their last digits.
		scale := math.Pow(10, float64(random.IntN(12)))
		sampleTime := testStart.Add(-time.Duration(random.IntN(24*60)) * time.Minute).Truncate(time.Second)
		for count := 0; count < 150 && sampleTime.Before(testStart); count++ {
			offset := time.Duration(random.IntN(1000)) * time.Millisecond
			samples = append(samples, sampleAt(name, sampleTime.Add(offset), (random.Float64()-0.3)*scale))
			sampleTime = sampleTime.Add(time.Duration(1+random.IntN(40)) * time.Second)
		}
	}
	slices.SortStableFunc(samples, func(first, second *agentprotocol.MetricSample) int {
		return int(first.TimestampUnixMilliseconds - second.TimestampUnixMilliseconds)
	})
	return samples
}

// bucketTiers are the two rollup tiers: the query of each, and its bucket's
// length.
var bucketTiers = []struct {
	query  string
	length time.Duration
}{{oneMinuteBucketsQuery, time.Minute}, {tenMinuteBucketsQuery, 10 * time.Minute}}

// bucketsOf computes the buckets of samples of testMachineID per tier, in
// the order of bucketTiers.
func bucketsOf(samples []*agentprotocol.MetricSample) []map[string]storedBucket {
	tiers := make([]map[string]storedBucket, 0, len(bucketTiers))
	for _, tier := range bucketTiers {
		buckets := map[string]storedBucket{}
		for _, sample := range samples {
			series := fmt.Sprintf("%s %s.%s{}", testMachineID, sample.GetNamespace(), sample.GetName())
			start := time.UnixMilli(sample.GetTimestampUnixMilliseconds()).Truncate(tier.length).UnixMilli()
			key := fmt.Sprint(series, start)
			bucket, found := buckets[key]
			if !found {
				bucket = storedBucket{series: series, start: start, minimum: math.Inf(1), maximum: math.Inf(-1)}
			}
			bucket.minimum = min(bucket.minimum, sample.GetValue())
			bucket.maximum = max(bucket.maximum, sample.GetValue())
			bucket.sum += sample.GetValue()
			bucket.count++
			buckets[key] = bucket
		}
		tiers = append(tiers, buckets)
	}
	return tiers
}

// compareBuckets fails the test unless store holds exactly the wanted
// buckets: the sum within sumTolerance, everything else exactly.
func compareBuckets(test *testing.T, arrival string, store testStore, want []map[string]storedBucket) {
	test.Helper()
	for tierIndex, tier := range bucketTiers {
		buckets := store.storedBuckets(test, tier.query)
		if len(buckets) != len(want[tierIndex]) {
			test.Errorf("%s: %d buckets of %s, want %d", arrival, len(buckets), tier.length, len(want[tierIndex]))
		}
		for _, bucket := range buckets {
			wantedBucket := want[tierIndex][fmt.Sprint(bucket.series, bucket.start)]
			largestSum := float64(wantedBucket.count) * max(math.Abs(wantedBucket.minimum), math.Abs(wantedBucket.maximum))
			if math.Abs(bucket.sum-wantedBucket.sum) > sumTolerance*largestSum {
				test.Errorf("%s: bucket %+v has another sum than %+v", arrival, bucket, wantedBucket)
			}
			bucket.sum = wantedBucket.sum
			if bucket != wantedBucket {
				test.Errorf("%s: bucket %+v, want %+v", arrival, bucket, wantedBucket)
			}
		}
	}
}

// AC-9: batches of several machines stored at once, beside retention, all
// go in: none fails on another's lock.
func TestWritesAtOnceDoNotFail(test *testing.T) {
	store := newTestStore(test)
	const machineCount, batchCount = 4, 10
	results := make(chan error, machineCount+1)
	for machine := range machineCount {
		go func() {
			var firstError error
			for batch := range batchCount {
				sampleTime := testStart.Add(-time.Duration(batch) * 15 * time.Second)
				_, _, writeError := store.Write(context.Background(), fmt.Sprint("machine-", machine), numberedSamples(sampleTime, 0, 20))
				if firstError == nil {
					firstError = writeError
				}
			}
			results <- firstError
		}()
	}
	go func() { results <- store.expire(context.Background()) }()
	for range machineCount + 1 {
		if resultError := <-results; resultError != nil {
			test.Error(resultError)
		}
	}
	if count := store.count(test, "SELECT COUNT(*) FROM samples"); count != machineCount*batchCount*20 {
		test.Errorf("%d samples stored, want %d", count, machineCount*batchCount*20)
	}
}

// AC-9: what writes shares one connection, and what reads doesn't wait for
// it.
func TestReadsDoNotWaitForAWrite(test *testing.T) {
	store := newTestStore(test)
	store.write(test, testMachineID, sampleAt("load_average", testStart, 1))
	transaction, beginError := store.writer.BeginTx(context.Background(), nil)
	if beginError != nil {
		test.Fatal(beginError)
	}
	defer func() {
		if rollbackError := transaction.Rollback(); rollbackError != nil {
			test.Error(rollbackError)
		}
	}()
	if _, deleteError := transaction.ExecContext(context.Background(), "DELETE FROM samples"); deleteError != nil {
		test.Fatal(deleteError)
	}
	if maximumConnections := store.writer.Stats().MaxOpenConnections; maximumConnections != 1 {
		test.Errorf("up to %d connections write, want 1", maximumConnections)
	}

	timeoutContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var count int
	scanError := store.reader.QueryRowContext(timeoutContext, "SELECT COUNT(*) FROM samples").Scan(&count)
	if scanError != nil || count != 1 {
		test.Errorf("reading during a write gave %d samples (%v), want the 1 committed", count, scanError)
	}
}
