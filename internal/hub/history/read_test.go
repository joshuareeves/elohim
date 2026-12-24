package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/settings"
	"elohim/internal/shared/agentprotocol"
)

// averageTolerance is how far an average may be from the one computed from
// the raw samples, as a share of the largest value in its bucket.
const averageTolerance = 1e-12

// readHistory returns what the store answers to query, failing the test on an
// error.
func (store testStore) readHistory(test *testing.T, query Query) Answer {
	test.Helper()
	answer, readError := store.ReadHistory(context.Background(), query)
	if readError != nil {
		test.Fatal(readError)
	}
	return answer
}

// queryOf asks for core.<name> of testMachineID from from until to.
func queryOf(name string, from, to time.Time, points int) Query {
	return Query{MachineID: testMachineID, Namespace: "core", Name: name, From: from.UnixMilli(), To: to.UnixMilli(), Points: points}
}

// labeled returns sample with the one label name=value.
func labeled(sample *agentprotocol.MetricSample, name, value string) *agentprotocol.MetricSample {
	sample.Labels = map[string]string{name: value}
	return sample
}

// expectedAnswer computes the answer to query from all the samples that were
// ever stored of its metric, by mount, with the default retention. It shares
// nothing with the store: it knows no rollups, only what they lose.
func expectedAnswer(samplesByMount map[string][]*agentprotocol.MetricSample, query Query, now time.Time) Answer {
	age := now.UnixMilli() - query.From
	// How old a row of the tier may be, how long one is, and what bucket
	// lengths are multiples of, in milliseconds.
	keptFor, rowLength, step := (30 * day).Milliseconds(), int64(600_000), int64(600_000)
	if age <= (7*day + time.Minute).Milliseconds() {
		keptFor, rowLength, step = (7 * day).Milliseconds(), 60_000, 60_000
	}
	if age <= (day + time.Minute).Milliseconds() {
		keptFor, rowLength, step = day.Milliseconds(), 1, 15_000
	}
	length := step
	for (query.To-1)/length-query.From/length+1 > int64(query.Points) {
		length += step
	}

	answer := Answer{PointIntervalMilliseconds: length, Series: []Series{}}
	for _, mount := range slices.Sorted(maps.Keys(samplesByMount)) {
		valuesByBucket := map[int64][]float64{}
		var samplePoints []Point
		for _, sample := range samplesByMount[mount] {
			sampleTime, value := sample.GetTimestampUnixMilliseconds(), sample.GetValue()
			rowStart := sampleTime / rowLength * rowLength
			if rowStart < now.UnixMilli()-keptFor {
				continue
			}
			if sampleTime >= query.From && sampleTime < query.To {
				samplePoints = append(samplePoints, Point{Time: sampleTime, Average: value, Minimum: value, Maximum: value})
			}
			if bucketNumber := rowStart / length; bucketNumber >= query.From/length && bucketNumber <= (query.To-1)/length {
				valuesByBucket[bucketNumber] = append(valuesByBucket[bucketNumber], value)
			}
		}
		points := samplePoints
		if length > 15_000 || len(samplePoints) > query.Points {
			points = nil
			for _, bucketNumber := range slices.Sorted(maps.Keys(valuesByBucket)) {
				values := valuesByBucket[bucketNumber]
				sum := 0.0
				for _, bucketValue := range values {
					sum += bucketValue
				}
				points = append(points, Point{
					Time: bucketNumber * length, Average: sum / float64(len(values)), Minimum: slices.Min(values), Maximum: slices.Max(values),
				})
			}
		}
		if len(points) > 0 {
			answer.Series = append(answer.Series, Series{Labels: map[string]string{"mount": mount}, Points: points})
		}
	}
	return answer
}

// differenceBetween returns how answer differs from want, "" if it doesn't:
// everything is compared exactly but the averages.
func differenceBetween(answer, want Answer) string {
	if answer.PointIntervalMilliseconds != want.PointIntervalMilliseconds {
		return fmt.Sprintf("points %d ms apart, want %d", answer.PointIntervalMilliseconds, want.PointIntervalMilliseconds)
	}
	if len(answer.Series) != len(want.Series) {
		return fmt.Sprintf("%d series, want %d", len(answer.Series), len(want.Series))
	}
	for seriesIndex, series := range answer.Series {
		wantedSeries := want.Series[seriesIndex]
		if !maps.Equal(series.Labels, wantedSeries.Labels) || len(series.Points) != len(wantedSeries.Points) {
			return fmt.Sprintf("series %v with %d points, want %v with %d", series.Labels, len(series.Points), wantedSeries.Labels, len(wantedSeries.Points))
		}
		for pointIndex, point := range series.Points {
			wantedPoint := wantedSeries.Points[pointIndex]
			tolerance := averageTolerance * max(math.Abs(wantedPoint.Minimum), math.Abs(wantedPoint.Maximum))
			if math.Abs(point.Average-wantedPoint.Average) > tolerance || point.Average < point.Minimum || point.Average > point.Maximum {
				return fmt.Sprintf("point %d of %v is %+v, want %+v", pointIndex, series.Labels, point, wantedPoint)
			}
			point.Average = wantedPoint.Average
			if point != wantedPoint {
				return fmt.Sprintf("point %d of %v is %+v, want %+v", pointIndex, series.Labels, point, wantedPoint)
			}
		}
	}
	return ""
}

// AC-11: the history is what a brute-force computation from the raw samples
// gives, as the hub's clock moves on through all three tiers: for ranges
// inside each tier, across each edge, ending in the current bucket or after
// now, with a gap, and for a series that starts late. It is the same before
// and after the retention job has run.
func TestHistoryMatchesTheRawSamples(test *testing.T) {
	store := newTestStore(test)
	random := rand.New(rand.NewPCG(11, 0)) //nolint:gosec // G404: the test needs the same numbers every time, not unpredictable ones.
	samplesByMount := map[string][]*agentprotocol.MetricSample{}
	// storeUntil moves the clock to now, storing samples some interval apart
	// on the way, twice a day.
	storeUntil := func(now time.Time, interval time.Duration) {
		var batch []*agentprotocol.MetricSample
		storeBatch := func() {
			if drops := store.write(test, testMachineID, batch...); drops != (Drops{}) {
				test.Fatalf("samples were dropped: %+v", drops)
			}
			batch = nil
		}
		for sampleTime := store.clock.Now(); sampleTime.Before(now); sampleTime = sampleTime.Add(interval) {
			if sampleTime.Sub(store.clock.Now()) > 12*time.Hour {
				store.clock.advance(sampleTime.Sub(store.clock.Now()))
				storeBatch()
			}
			sinceStart := sampleTime.Sub(testStart)
			for _, mount := range []string{"/", "/srv", "/var"} {
				hasGap := mount == "/srv" && (sinceStart%(5*day) < 3*time.Hour || now.Sub(sampleTime) < 20*time.Minute)
				isNotYetMounted := mount == "/var" && sinceStart < 28*day
				if hasGap || isNotYetMounted {
					continue
				}
				jitter := time.Duration(random.Int64N(int64(interval / 2))).Truncate(time.Millisecond)
				sample := labeled(sampleAt("disk_used_bytes", sampleTime.Add(-jitter), (random.Float64()-0.2)*1e12), "mount", mount)
				batch = append(batch, sample)
				samplesByMount[mount] = append(samplesByMount[mount], sample)
			}
		}
		store.clock.advance(now.Sub(store.clock.Now()))
		storeBatch()
	}

	for _, stop := range []time.Duration{20 * time.Hour, 6 * day, 33 * day} {
		now := testStart.Add(stop)
		storeUntil(now.Add(-2*time.Hour), 27*time.Minute)
		storeUntil(now, 15*time.Second)

		queries := make([]Query, 0, 140)
		for _, points := range []int{1, 300, 1000} {
			for _, start := range []time.Duration{
				time.Hour, 6 * time.Hour, day, day + 59*time.Second, day + 61*time.Second,
				7 * day, 7*day + 59*time.Second, 7*day + 61*time.Second, 30 * day, 32 * day,
			} {
				queries = append(queries,
					queryOf("disk_used_bytes", now.Add(-start), now, points),
					queryOf("disk_used_bytes", now.Add(-start), now.Add(time.Hour), points),
					queryOf("disk_used_bytes", now.Add(-start), now.Add(-start/2), points))
			}
		}
		for range 50 {
			from := now.Add(-time.Duration(random.Int64N(int64(32 * day))))
			to := from.Add(time.Duration(random.Int64N(int64(8*day))) + time.Millisecond)
			queries = append(queries, queryOf("disk_used_bytes", from, to, 1+random.IntN(1000)))
		}
		for _, isExpired := range []bool{false, true} {
			if isExpired {
				if expireError := store.expire(context.Background()); expireError != nil {
					test.Fatal(expireError)
				}
			}
			for _, query := range queries {
				if difference := differenceBetween(store.readHistory(test, query), expectedAnswer(samplesByMount, query, now)); difference != "" {
					test.Fatalf("after %v (expired: %v), %v to %v before now in %d points: %s", stop, isExpired,
						now.Sub(time.UnixMilli(query.From)), now.Sub(time.UnixMilli(query.To)), query.Points, difference)
				}
			}
		}
	}
}

// AC-11: the range picker's ranges, as a browser asks for them a moment before
// the hub reads its clock, come from the tier that is meant for each, at
// these distances between points.
func TestHistoryOfThePickersRanges(test *testing.T) {
	store := newTestStore(test)
	for _, pickerRange := range []struct {
		length        time.Duration
		at300Points   time.Duration
		at1000Points  time.Duration
		wantStatement string
	}{
		{time.Hour, 15 * time.Second, 15 * time.Second, readSamplesStatement},
		{6 * time.Hour, 75 * time.Second, 30 * time.Second, readSamplesStatement},
		{day, 5 * time.Minute, 90 * time.Second, readSamplesStatement},
		{7 * day, 34 * time.Minute, 11 * time.Minute, readOneMinuteBucketsStatement},
		{30 * day, 150 * time.Minute, 50 * time.Minute, readTenMinuteBucketsStatement},
	} {
		askedAt := store.clock.Now().Add(-900 * time.Millisecond)
		for points, wantInterval := range map[int]time.Duration{300: pickerRange.at300Points, 1000: pickerRange.at1000Points} {
			query := queryOf("load_average", askedAt.Add(-pickerRange.length), askedAt, points)
			plan := planRead(query, settings.DefaultValues(), store.clock.Now())
			if plan.statement != pickerRange.wantStatement {
				test.Errorf("%v is read with %s, want %s", pickerRange.length, plan.statement, pickerRange.wantStatement)
			}
			answer := store.readHistory(test, query)
			if answer.PointIntervalMilliseconds != wantInterval.Milliseconds() {
				test.Errorf("%v in %d points: a point every %d ms, want every %v", pickerRange.length, points, answer.PointIntervalMilliseconds, wantInterval)
			}
			if answer.Series == nil || len(answer.Series) != 0 {
				test.Errorf("a metric nothing is stored of gave %v, want an empty list", answer.Series)
			}
		}
	}
}

// AC-11: the tiers follow the retention settings.
func TestHistoryFollowsTheRetentionSettings(test *testing.T) {
	store := newTestStore(test)
	store.changeSettings(test, settings.Update{MetricsRawRetentionHours: &settings.HoursChange{Hours: 48}})
	store.write(test, testMachineID, sampleAt("load_average", testStart, 1))
	store.clock.advance(47 * time.Hour)
	answer := store.readHistory(test, queryOf("load_average", testStart, testStart.Add(time.Minute), 300))
	want := []Series{{Labels: map[string]string{}, Points: []Point{{testStart.UnixMilli(), 1, 1, 1}}}}
	if answer.PointIntervalMilliseconds != 15_000 || !reflect.DeepEqual(answer.Series, want) {
		test.Errorf("two days of raw samples gave %+v, want the raw sample %v", answer, want)
	}
}

// AC-11: a range with room for every collection gives the samples as they
// are: the first moment of the range is in it and the last isn't. A series
// with more samples than points is merged all the same, in the same answer,
// and its buckets count whole.
func TestShortRangesAreNotMerged(test *testing.T) {
	store := newTestStore(test)
	start := time.Date(2026, time.March, 14, 15, 0, 7, 0, time.UTC)
	end := start.Add(time.Minute)
	for _, offset := range []time.Duration{-time.Second, 0, 15 * time.Second, 59_999 * time.Millisecond, time.Minute} {
		store.write(test, testMachineID, labeled(sampleAt("load_average", start.Add(offset), offset.Seconds()), "window", "1m"))
	}
	for second := range 70 {
		store.write(test, testMachineID, labeled(sampleAt("load_average", start.Add(time.Duration(second-7)*time.Second), float64(second)), "window", "5m"))
	}

	answer := store.readHistory(test, queryOf("load_average", start, end, 5))

	startTime := start.UnixMilli()
	want := Answer{PointIntervalMilliseconds: 15_000, Series: []Series{
		{Labels: map[string]string{"window": "1m"}, Points: []Point{{startTime, 0, 0, 0}, {startTime + 15_000, 15, 15, 15}, {startTime + 59_999, 59.999, 59.999, 59.999}}},
		{Labels: map[string]string{"window": "5m"}, Points: []Point{
			{startTime - 7000, 7, 0, 14}, {startTime + 8000, 22, 15, 29}, {startTime + 23_000, 37, 30, 44}, {startTime + 38_000, 52, 45, 59}, {startTime + 53_000, 64.5, 60, 69},
		}},
	}}
	if !reflect.DeepEqual(answer, want) {
		test.Errorf("the history is %+v, want %+v", answer, want)
	}
}

// AC-11: an average lies within its bucket's minimum and maximum, also where
// adding the values up rounds or would overflow.
func TestAveragesStayWithinTheirBucket(test *testing.T) {
	store := newTestStore(test)
	for name, values := range map[string][]float64{
		"rounded": {0.1, 0.1, 0.1}, "huge": {math.MaxFloat64, math.MaxFloat64, math.MaxFloat64}, "negative": {-math.MaxFloat64, -math.MaxFloat64, -math.MaxFloat64},
	} {
		for valueIndex, value := range values {
			store.write(test, testMachineID, sampleAt(name, testStart.Add(-time.Duration(valueIndex)*time.Minute), value))
		}
		store.clock.advance(2 * day)
		for _, from := range []time.Time{testStart.Add(-time.Hour), testStart.Add(-10 * day)} {
			answer := store.readHistory(test, queryOf(name, from, testStart.Add(time.Hour), 1))
			if len(answer.Series) != 1 || len(answer.Series[0].Points) != 1 {
				test.Fatalf("%s: the history is %+v, want one point", name, answer)
			}
			point := answer.Series[0].Points[0]
			if point.Average < point.Minimum || point.Average > point.Maximum || math.IsNaN(point.Average) {
				test.Errorf("%s: the average of %+v is outside its minimum and maximum", name, point)
			}
		}
		store.clock.advance(-2 * day)
	}
}

// AC-11: the bucket length is the smallest multiple of the tier's step that
// gives at most the points asked for, which stepping through all of them
// finds too. It is found at once for any range the API accepts.
func TestBucketLengthIsTheSmallestThatFits(test *testing.T) {
	random := rand.New(rand.NewPCG(5, 0)) //nolint:gosec // G404: the test needs the same numbers every time, not unpredictable ones.
	bucketCount := func(query Query, length int64) int64 { return (query.To-1)/length - query.From/length + 1 }
	for range 3000 {
		from := random.Int64N(2_000_000_000_000)
		query := Query{From: from, To: from + 1 + random.Int64N(40*day.Milliseconds()), Points: 1 + random.IntN(20)}
		for _, step := range []int64{15_000, 60_000, 600_000} {
			want := step
			for bucketCount(query, want) > int64(query.Points) {
				want += step
			}
			if length := bucketLengthFor(query, step); length != want {
				test.Fatalf("%+v in steps of %d: buckets of %d, want %d", query, step, length, want)
			}
		}
	}
	const lastTime = 253402300799999
	for _, query := range []Query{
		{From: 0, To: lastTime, Points: 1}, {From: 0, To: lastTime, Points: 1000}, {From: lastTime * 2 / 5, To: lastTime, Points: 1},
		{From: lastTime * 2 / 5, To: lastTime, Points: 2}, {From: lastTime - 1, To: lastTime, Points: 1},
	} {
		length := bucketLengthFor(query, 15_000)
		if length%15_000 != 0 || bucketCount(query, length) > int64(query.Points) {
			test.Errorf("%+v gave buckets of %d", query, length)
		}
	}
}

// AC-11: the history has the series of that metric and machine with every
// label asked for, ordered by their labels; none is an empty list.
func TestHistoryReturnsTheMatchingSeries(test *testing.T) {
	store := newTestStore(test)
	// Labels chosen to be taken for something else if they could be: a
	// parameter's name, SQL, and JSON's own characters.
	labelSets := []map[string]string{
		{"mount": "/var", "name": "b"}, {"mount": "/", "name": "a"}, {"mount": "/var", "name": "a"}, {}, {"mount": `/"}' OR 1=1 --`}, {"mount": "/var%"},
	}
	for labelIndex, labels := range labelSets {
		sample := sampleAt("disk_used_bytes", testStart, float64(labelIndex))
		sample.Labels = labels
		store.write(test, testMachineID, sample)
	}
	store.write(test, "machine-2", labeled(sampleAt("disk_used_bytes", testStart, 100), "mount", "/var"))
	store.write(test, testMachineID, labeled(sampleAt("disk_total_bytes", testStart, 101), "mount", "/var"))
	otherNamespace := labeled(sampleAt("disk_used_bytes", testStart, 102), "mount", "/var")
	otherNamespace.Namespace = "truenas"
	store.write(test, testMachineID, otherNamespace)

	for _, expectation := range []struct {
		filters    map[string]string
		wantValues []float64
	}{
		{nil, []float64{1, 4, 2, 0, 5, 3}},
		{map[string]string{"mount": "/var"}, []float64{2, 0}},
		{map[string]string{"mount": "/var", "name": "a"}, []float64{2}},
		{map[string]string{"mount": `/"}' OR 1=1 --`}, []float64{4}},
		{map[string]string{"mount": "/srv"}, []float64{}},
		{map[string]string{"device": "sda"}, []float64{}},
	} {
		query := queryOf("disk_used_bytes", testStart.Add(-time.Minute), testStart.Add(time.Minute), 300)
		query.Labels = expectation.filters
		answer := store.readHistory(test, query)
		values := make([]float64, 0, len(answer.Series))
		for _, series := range answer.Series {
			value := series.Points[0].Average
			values = append(values, value)
			if value >= float64(len(labelSets)) || !maps.Equal(series.Labels, labelSets[int(value)]) {
				test.Errorf("a series with the labels %v has the value %v", series.Labels, value)
			}
		}
		if !slices.Equal(values, expectation.wantValues) || answer.Series == nil {
			test.Errorf("the filters %v gave the series with the values %v, want %v", expectation.filters, values, expectation.wantValues)
		}
	}
}

// AC-12: the latest sample is the newest by its timestamp, not the last to
// arrive, of each series of the metric on every machine, whatever its age.
func TestLatestIsTheNewestSampleOfEachSeries(test *testing.T) {
	store := newTestStore(test)
	if samples, readError := store.ReadLatest(context.Background(), LatestQuery{Namespace: "core", Names: []string{"disk_used_bytes"}}); readError != nil || samples == nil || len(samples) != 0 {
		test.Errorf("nothing stored gave %v (%v), want an empty list", samples, readError)
	}
	store.write(test, "machine-2",
		labeled(sampleAt("disk_used_bytes", testStart.Add(30*time.Second), 6), "mount", "/"), // ahead of the hub's clock
		labeled(sampleAt("disk_used_bytes", testStart, 5), "mount", "/"))
	store.write(test, testMachineID, labeled(sampleAt("disk_used_bytes", testStart.Add(-20*time.Hour), 3), "mount", "/unplugged"))
	store.write(test, testMachineID, labeled(sampleAt("disk_used_bytes", testStart.Add(-15*time.Second), 2), "mount", "/"))
	store.write(test, testMachineID, labeled(sampleAt("disk_used_bytes", testStart.Add(-30*time.Second), 1), "mount", "/")) // backfilled
	store.write(test, testMachineID, labeled(sampleAt("disk_total_bytes", testStart, 7), "mount", "/"))
	otherNamespace := sampleAt("disk_used_bytes", testStart, 8)
	otherNamespace.Namespace = "truenas"
	store.write(test, testMachineID, otherNamespace)
	// Later than the retention, whose job hasn't run.
	store.clock.advance(30 * time.Hour)

	samples, readError := store.ReadLatest(context.Background(), LatestQuery{Namespace: "core", Names: []string{"disk_used_bytes"}})

	want := []LatestSample{
		{testMachineID, "disk_used_bytes", map[string]string{"mount": "/"}, testStart.Add(-15 * time.Second).UnixMilli(), 2},
		{testMachineID, "disk_used_bytes", map[string]string{"mount": "/unplugged"}, testStart.Add(-20 * time.Hour).UnixMilli(), 3},
		{"machine-2", "disk_used_bytes", map[string]string{"mount": "/"}, testStart.Add(30 * time.Second).UnixMilli(), 6},
	}
	if readError != nil || !reflect.DeepEqual(samples, want) {
		test.Errorf("the latest samples are %v (%v), want %v", samples, readError, want)
	}
}

// AC-3 (m1/host-screens): several metrics are read at once, of every machine
// or of one, without the others of the namespace.
func TestLatestOfSeveralMetrics(test *testing.T) {
	store := newTestStore(test)
	for _, machineID := range []string{"machine-2", testMachineID} {
		store.write(test, machineID, sampleAt("uptime_seconds", testStart, 3), sampleAt("load_average", testStart, 2),
			labeled(sampleAt("disk_used_bytes", testStart, 1), "mount", "/"))
	}
	for wantedMachineID, wantMachineIDs := range map[string][]string{"": {testMachineID, "machine-2"}, "machine-2": {"machine-2"}, "' OR 1=1 --": {}} {
		samples, readError := store.ReadLatest(context.Background(),
			LatestQuery{MachineID: wantedMachineID, Namespace: "core", Names: []string{"uptime_seconds", "disk_used_bytes", "unknown"}})
		want := make([]LatestSample, 0, 2*len(wantMachineIDs))
		for _, machineID := range wantMachineIDs {
			want = append(want,
				LatestSample{machineID, "disk_used_bytes", map[string]string{"mount": "/"}, testStart.UnixMilli(), 1},
				LatestSample{machineID, "uptime_seconds", map[string]string{}, testStart.UnixMilli(), 3})
		}
		if readError != nil || !reflect.DeepEqual(samples, want) {
			test.Errorf("the latest samples of %q are %v (%v), want %v", wantedMachineID, samples, readError, want)
		}
	}
}

// AC-6 (m1/host-screens): the average is of each machine's samples in the
// period up to its own newest one, however old that is, each kept within the
// bounds, and only of the series without labels.
func TestAveragesAreOfTheLastPeriodOfEachMachine(test *testing.T) {
	store := newTestStore(test)
	sample := func(age time.Duration, value float64) *agentprotocol.MetricSample {
		return sampleAt("cpu_usage_ratio", testStart.Add(-age), value)
	}
	store.write(test, testMachineID,
		sample(0, 0.25), sample(5*time.Minute-time.Millisecond, 0.75), labeled(sample(0, 1), "core", "0"))
	store.write(test, "machine-5", sample(0, 0.25), sample(5*time.Minute, 1))
	store.write(test, "machine-2", sample(time.Hour, 0.5), sample(time.Hour+time.Minute, 1))
	// Summed up as they are, these would be infinite and then not a number.
	store.write(test, "machine-3", sample(0, math.MaxFloat64), sample(time.Minute, math.MaxFloat64),
		sample(2*time.Minute, -math.MaxFloat64), sample(3*time.Minute, -math.MaxFloat64))
	store.write(test, "machine-4", sampleAt("load_average", testStart, 1), labeled(sample(0, 1), "core", "0"))

	averages, readError := store.ReadAverages(context.Background(),
		AverageQuery{Namespace: "core", Name: "cpu_usage_ratio", Period: 5 * time.Minute, Minimum: 0, Maximum: 1})

	want := map[string]float64{testMachineID: 0.5, "machine-2": 0.75, "machine-3": 0.5, "machine-5": 0.25}
	if readError != nil || !reflect.DeepEqual(averages, want) {
		test.Errorf("the averages are %v (%v), want %v", averages, readError, want)
	}
}

// AC-11, AC-12: at most eight reads run at once, each on a single connection,
// and one that waits for its turn gives up at the store's timeout.
func TestReadsWaitForTheirTurnUntilTheTimeout(test *testing.T) {
	store := newTestStore(test)
	defaultTimeout := store.readTimeout
	if defaultTimeout != 10*time.Second {
		test.Errorf("a read may take %v, want 10 s", defaultTimeout)
	}
	store.write(test, testMachineID, sampleAt("load_average", testStart, 1))
	// Only so that a read without a timeout fails the test instead of hanging.
	testContext, cancelTest := context.WithTimeout(context.Background(), 3*defaultTimeout)
	defer cancelTest()
	reads := map[string]func(ctx context.Context) error{
		"ReadHistory": func(ctx context.Context) error {
			_, readError := store.ReadHistory(ctx, queryOf("load_average", testStart.Add(-time.Hour), testStart.Add(time.Hour), 300))
			return readError
		},
		"ReadLatest": func(ctx context.Context) error {
			_, readError := store.ReadLatest(ctx, LatestQuery{Namespace: "core", Names: []string{"load_average"}})
			return readError
		},
		"ReadAverages": func(ctx context.Context) error {
			_, readError := store.ReadAverages(ctx, AverageQuery{Namespace: "core", Name: "load_average", Period: time.Minute, Maximum: 1})
			return readError
		},
	}
	// What it returns is released when the test ends, before the store closes.
	hold := func() *sql.Conn {
		connection, connectError := store.reader.Conn(testContext)
		if connectError != nil {
			test.Fatalf("there are fewer than eight connections to read on: %v", connectError)
		}
		test.Cleanup(func() {
			if closeError := connection.Close(); closeError != nil && !errors.Is(closeError, sql.ErrConnDone) {
				test.Error(closeError)
			}
		})
		return connection
	}
	for range 7 {
		hold()
	}

	// One connection is left, which has to be enough for a read.
	for name, read := range reads {
		if readError := read(testContext); readError != nil {
			test.Errorf("%s beside seven other reads returned %v", name, readError)
		}
	}

	eighthConnection := hold()
	store.readTimeout = 20 * time.Millisecond
	for name, read := range reads {
		if readError := read(testContext); !errors.Is(readError, ErrReadTimeout) {
			test.Errorf("%s beside eight other reads returned %v, want ErrReadTimeout", name, readError)
		}
	}
	store.readTimeout = defaultTimeout
	// The caller giving up isn't the store's timeout.
	canceledContext, cancel := context.WithCancel(testContext)
	cancel()
	for name, read := range reads {
		if readError := read(canceledContext); !errors.Is(readError, context.Canceled) || errors.Is(readError, ErrReadTimeout) {
			test.Errorf("%s returned %v to a caller that gave up, want context.Canceled only", name, readError)
		}
	}
	if closeError := eighthConnection.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	for name, read := range reads {
		if readError := read(testContext); readError != nil {
			test.Errorf("%s after the others were done returned %v", name, readError)
		}
	}
}

// m2/hub-image AC-4: the errors of reads, which go into the hub's log, don't quote the
// names that a client asked for.
func TestReadErrorsDoNotQuoteTheNames(test *testing.T) {
	const clientText = "platypus"
	store := newTestStore(test)
	canceledContext, cancel := context.WithCancel(context.Background())
	cancel()
	query := queryOf(clientText, testStart, testStart.Add(time.Hour), 300)
	query.Namespace, query.MachineID, query.Labels = clientText, clientText, map[string]string{clientText: clientText}
	_, historyError := store.ReadHistory(canceledContext, query)
	_, latestError := store.ReadLatest(canceledContext, LatestQuery{Namespace: clientText, Names: []string{clientText}})
	for name, readError := range map[string]error{"ReadHistory": historyError, "ReadLatest": latestError} {
		if readError == nil || strings.Contains(readError.Error(), clientText) {
			test.Errorf("%s returned %v, want an error without the names", name, readError)
		}
	}
}

// AC-11: the timeout also ends a read that is under way.
func TestLongReadsEndAtTheTimeout(test *testing.T) {
	store := newTestStore(test)
	store.write(test, testMachineID, sampleAt("load_average", testStart, 1))
	// 50,000 samples take well over the timeout below to read, but
	// far less than the default: on a busy machine it only takes longer.
	store.execute(test, `
		WITH RECURSIVE numbers (number) AS (SELECT 1 UNION ALL SELECT number + 1 FROM numbers WHERE number < 50000)
		INSERT INTO samples (series_id, time, value) SELECT series.id, ? - number, 1 FROM series, numbers`, testStart.UnixMilli())
	query := queryOf("load_average", testStart.Add(-time.Hour), testStart.Add(time.Hour), 300)

	store.readTimeout = 2 * time.Millisecond
	if _, readError := store.ReadHistory(context.Background(), query); !errors.Is(readError, ErrReadTimeout) {
		test.Errorf("a long read returned %v, want ErrReadTimeout", readError)
	}
}
