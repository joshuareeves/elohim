package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"elohim/internal/hub/settings"
)

const (
	// rawStepMilliseconds is how far apart agents' collections are, and by
	// that the length of the shortest bucket samples are merged into.
	rawStepMilliseconds = 15 * millisecondsPerSecond
	// tierTolerance is how far before the edge of a tier a range may start
	// and still be read from it. A browser that asks for the last 24 hours
	// computes the start before the hub reads its clock, so the start is
	// always a moment more than 24 hours ago.
	tierTolerance = time.Minute
)

// The tiers' rows come in one shape, a bucket's: a raw sample is one that
// holds only itself. Each statement reads one range of one series, in the
// order the table is stored in.
const (
	readSamplesStatement = `
		SELECT time, value, value, value, 1 FROM samples WHERE series_id = ? AND time >= ? AND time < ? ORDER BY time`
	readOneMinuteBucketsStatement = `
		SELECT start, minimum, maximum, sum, count FROM one_minute_buckets WHERE series_id = ? AND start >= ? AND start < ? ORDER BY start`
	readTenMinuteBucketsStatement = `
		SELECT start, minimum, maximum, sum, count FROM ten_minute_buckets WHERE series_id = ? AND start >= ? AND start < ? ORDER BY start`
	// listSeriesStatement gives a metric's series on one machine in the order
	// of their labels, which is the unique index's.
	listSeriesStatement = "SELECT id, labels FROM series WHERE namespace = ? AND name = ? AND machine_id = ? ORDER BY labels"
	// readLatestStatement finds the newest sample of each series of the
	// metrics in ?2, a JSON array of their names, at the end of the series'
	// rows, without reading the others (CROSS JOIN has SQLite start from the
	// series). ?3 is the machine, or empty for all.
	readLatestStatement = `
		SELECT series.machine_id, series.name, series.labels, samples.time, samples.value
		FROM series CROSS JOIN samples ON samples.series_id = series.id
			AND samples.time = (SELECT MAX(time) FROM samples WHERE series_id = series.id)
		WHERE series.namespace = ?1 AND series.name IN (SELECT value FROM json_each(?2)) AND (?3 = '' OR series.machine_id = ?3)
		ORDER BY series.machine_id, series.name, series.labels`
	// readAveragesStatement reads the last ?5 milliseconds of each machine's
	// series without labels, from the end of its rows too.
	readAveragesStatement = `
		SELECT series.machine_id, AVG(max(?3, min(?4, samples.value)))
		FROM series CROSS JOIN samples ON samples.series_id = series.id
			AND samples.time > (SELECT MAX(time) FROM samples WHERE series_id = series.id) - ?5
		WHERE series.namespace = ?1 AND series.name = ?2 AND series.labels = '{}'
		GROUP BY series.machine_id`
)

// ReadHistory implements MetricsStore. Its error doesn't say which metric it was: the name
// can be any text of a client's, and the error goes into the hub's log.
func (store *SQLiteStore) ReadHistory(ctx context.Context, query Query) (Answer, error) {
	timeoutContext, cancel := context.WithTimeoutCause(ctx, store.readTimeout, ErrReadTimeout)
	defer cancel()
	answer, readError := store.readHistory(timeoutContext, query)
	if readError != nil {
		return Answer{}, store.explainRead(timeoutContext, fmt.Errorf("reading a metric's history: %w", readError))
	}
	return answer, nil
}

// readHistory is ReadHistory without its timeout and the context of its
// errors.
func (store *SQLiteStore) readHistory(ctx context.Context, query Query) (Answer, error) {
	values, settingsError := store.settings.Get(ctx)
	if settingsError != nil {
		return Answer{}, settingsError
	}
	plan := planRead(query, values, store.now())
	series, readError := store.readSeries(ctx, query, plan)
	if readError != nil {
		return Answer{}, readError
	}
	return Answer{PointIntervalMilliseconds: plan.bucketLength, Series: series}, nil
}

// explainRead is explain for a read under timeoutContext: it also marks
// failure as an ErrReadTimeout if that context's own timeout ended the read.
// SQLite and database/sql don't always say so in their errors.
func (store *SQLiteStore) explainRead(timeoutContext context.Context, failure error) error {
	if errors.Is(context.Cause(timeoutContext), ErrReadTimeout) {
		failure = fmt.Errorf("%w: %w", ErrReadTimeout, failure)
	}
	return store.explain(failure)
}

// tier is one resolution the history is kept in.
type tier struct {
	// statement reads a range of one series.
	statement string
	// step is the time from one row of a series to the next, in milliseconds.
	step           int64
	retentionHours int
}

// readPlan is which rows answer a query, and how they become points. It's
// the same for every series and every metric.
type readPlan struct {
	// statement reads the tier that was chosen.
	statement string
	// firstTime and endTime are the range of rows to read, the end excluded:
	// whole buckets, except that nothing older than the tier's retention is
	// read, whether or not the retention job has deleted it yet.
	firstTime, endTime int64
	// bucketLength is the length of the buckets rows are merged into, in
	// milliseconds.
	bucketLength int64
	// keepsSamples says that samples aren't merged but returned as they are,
	// unless a series has more of them than the query allows.
	keepsSamples bool
}

// planRead chooses the finest tier that still has all that query asks for at
// now, or the coarsest if none does, and the buckets to merge it into.
func planRead(query Query, values settings.Values, now time.Time) readPlan {
	tiers := [...]tier{
		{readSamplesStatement, rawStepMilliseconds, values.MetricsRawRetentionHours},
		{readOneMinuteBucketsStatement, millisecondsPerMinute, values.MetricsOneMinuteRetentionHours},
		{readTenMinuteBucketsStatement, millisecondsPerTenMinutes, values.MetricsTenMinuteRetentionHours},
	}
	// If none covers the range, the last one stays chosen.
	var chosenTier tier
	var oldestKept int64
	for _, chosenTier = range tiers {
		oldestKept = now.Add(-time.Duration(chosenTier.retentionHours) * time.Hour).UnixMilli()
		if query.From >= oldestKept-tierTolerance.Milliseconds() {
			break
		}
	}
	bucketLength := bucketLengthFor(query, chosenTier.step)
	return readPlan{
		statement: chosenTier.statement, bucketLength: bucketLength,
		firstTime: max(startOfPeriod(query.From, bucketLength), oldestKept),
		endTime:   startOfPeriod(query.To-1, bucketLength) + bucketLength,
		// The shortest buckets of the raw tier have room for one collection.
		keepsSamples: bucketLength == rawStepMilliseconds,
	}
}

// bucketLengthFor returns the smallest multiple of step, in milliseconds,
// for which query's range touches at most query.Points buckets, counted from
// the Unix epoch. It depends only on the range, so that every metric a chart
// asks for gets points at the same times.
func bucketLengthFor(query Query, step int64) int64 {
	points, lastTime := int64(query.Points), query.To-1
	length := roundUp(query.To-query.From, points*step) / points
	for {
		lastBucket := lastTime / length
		if lastBucket-query.From/length < points {
			return length
		}
		// Up to a length of lastTime/lastBucket the last bucket keeps its
		// number, and there can't be fewer. Going on from there instead of a
		// step at a time keeps this short for any range: with few points and
		// thousands of years it would be billions of steps.
		length = roundUp(lastTime/lastBucket+1, step)
	}
}

// roundUp returns the smallest multiple of step that is at least number,
// which must be positive.
func roundUp(number, step int64) int64 {
	return (number + step - 1) / step * step
}

// readSeries returns the series that match query and have a point in its
// range, in the order of their labels.
func (store *SQLiteStore) readSeries(ctx context.Context, query Query, plan readPlan) (_ []Series, readError error) {
	connection, connectError := store.reader.Conn(ctx)
	if connectError != nil {
		return nil, fmt.Errorf("waiting for a connection: %w", connectError)
	}
	defer func() { readError = errors.Join(readError, connection.Close()) }()
	listedSeries, listError := listSeries(ctx, connection, query)
	if listError != nil {
		return nil, listError
	}
	statement, prepareError := connection.PrepareContext(ctx, plan.statement)
	if prepareError != nil {
		return nil, fmt.Errorf("preparing a statement: %w", prepareError)
	}
	defer func() { readError = errors.Join(readError, statement.Close()) }()
	series := make([]Series, 0, len(listedSeries))
	for _, candidate := range listedSeries {
		points, pointsError := readPoints(ctx, statement, candidate.id, query, plan)
		if pointsError != nil {
			return nil, pointsError
		}
		if len(points) > 0 {
			series = append(series, Series{Labels: candidate.labels, Points: points})
		}
	}
	return series, nil
}

// storedSeries is a row of the series table.
type storedSeries struct {
	id     int64
	labels map[string]string
}

// listSeries returns the series of query's metric on its machine that have
// all the labels it asks for, in the order of their labels.
//
// The labels are compared here: a machine has a few hundred series at most,
// and no label becomes a part of a statement.
func listSeries(ctx context.Context, connection *sql.Conn, query Query) (_ []storedSeries, listError error) {
	rows, queryError := connection.QueryContext(ctx, listSeriesStatement, query.Namespace, query.Name, query.MachineID)
	if queryError != nil {
		return nil, fmt.Errorf("listing series: %w", queryError)
	}
	defer func() { listError = errors.Join(listError, rows.Close()) }()
	var listedSeries []storedSeries
	for rows.Next() {
		var series storedSeries
		var labels string
		if scanError := rows.Scan(&series.id, &labels); scanError != nil {
			return nil, fmt.Errorf("listing series: %w", scanError)
		}
		var decodeError error
		if series.labels, decodeError = labelsFrom(labels); decodeError != nil {
			return nil, decodeError
		}
		if matchesLabels(series.labels, query.Labels) {
			listedSeries = append(listedSeries, series)
		}
	}
	if rowsError := rows.Err(); rowsError != nil {
		return nil, fmt.Errorf("listing series: %w", rowsError)
	}
	return listedSeries, nil
}

// labelsFrom returns the label set that text stands for: labelsText's
// inverse.
func labelsFrom(text string) (map[string]string, error) {
	var labels map[string]string
	if decodeError := json.Unmarshal([]byte(text), &labels); decodeError != nil {
		return nil, fmt.Errorf("decoding labels: %w", decodeError)
	}
	return labels, nil
}

// matchesLabels reports whether labels has every label of wantedLabels, with
// the same value.
func matchesLabels(labels, wantedLabels map[string]string) bool {
	for name, value := range wantedLabels {
		if labelValue, hasLabel := labels[name]; !hasLabel || labelValue != value {
			return false
		}
	}
	return true
}

// readPoints returns the points of one series by plan, whose statement is
// prepared as statement.
func readPoints(ctx context.Context, statement *sql.Stmt, seriesID int64, query Query, plan readPlan) (_ []Point, readError error) {
	rows, queryError := statement.QueryContext(ctx, seriesID, plan.firstTime, plan.endTime)
	if queryError != nil {
		return nil, fmt.Errorf("reading a series: %w", queryError)
	}
	defer func() { readError = errors.Join(readError, rows.Close()) }()
	// Merged in any case: whether a series has too many samples to be
	// returned as they are shows only at its end.
	var samples []Point
	var buckets []bucket
	for rows.Next() {
		var row bucket
		if scanError := rows.Scan(&row.start, &row.minimum, &row.maximum, &row.sum, &row.count); scanError != nil {
			return nil, fmt.Errorf("reading a series: %w", scanError)
		}
		if plan.keepsSamples && row.start >= query.From && row.start < query.To {
			samples = append(samples, row.point())
		}
		row.start = startOfPeriod(row.start, plan.bucketLength)
		if lastIndex := len(buckets) - 1; lastIndex >= 0 && buckets[lastIndex].start == row.start {
			buckets[lastIndex].add(row)
		} else {
			buckets = append(buckets, row)
		}
	}
	if rowsError := rows.Err(); rowsError != nil {
		return nil, fmt.Errorf("reading a series: %w", rowsError)
	}
	if plan.keepsSamples && len(samples) <= query.Points {
		return samples, nil
	}
	points := make([]Point, 0, len(buckets))
	for _, mergedBucket := range buckets {
		points = append(points, mergedBucket.point())
	}
	return points, nil
}

// bucket is what is known of the samples of one series in one stretch of
// time, count of them.
type bucket struct {
	start                 int64
	minimum, maximum, sum float64
	count                 int64
}

// add merges other into bucket.
func (bucket *bucket) add(other bucket) {
	bucket.minimum = min(bucket.minimum, other.minimum)
	bucket.maximum = max(bucket.maximum, other.maximum)
	// It stays finite, as a stored sum does.
	bucket.sum = max(-math.MaxFloat64, min(math.MaxFloat64, bucket.sum+other.sum))
	bucket.count += other.count
}

// point returns bucket as a point of a chart.
func (bucket bucket) point() Point {
	// Rounding, or a sum that was held at the largest number, could put the
	// average outside the band it is drawn in.
	average := max(bucket.minimum, min(bucket.maximum, bucket.sum/float64(bucket.count)))
	return Point{Time: bucket.start, Average: average, Minimum: bucket.minimum, Maximum: bucket.maximum}
}

// ReadLatest implements MetricsStore. Its error doesn't name the metrics, as ReadHistory's
// doesn't.
func (store *SQLiteStore) ReadLatest(ctx context.Context, query LatestQuery) ([]LatestSample, error) {
	timeoutContext, cancel := context.WithTimeoutCause(ctx, store.readTimeout, ErrReadTimeout)
	defer cancel()
	samples, readError := store.readLatest(timeoutContext, query)
	if readError != nil {
		return nil, store.explainRead(timeoutContext, fmt.Errorf("reading the latest samples of metrics: %w", readError))
	}
	return samples, nil
}

// readLatest is ReadLatest without its timeout and the context of its errors.
func (store *SQLiteStore) readLatest(ctx context.Context, query LatestQuery) (_ []LatestSample, readError error) {
	encodedNames, encodeError := json.Marshal(query.Names)
	if encodeError != nil {
		return nil, fmt.Errorf("encoding the metrics' names: %w", encodeError)
	}
	rows, queryError := store.reader.QueryContext(ctx, readLatestStatement, query.Namespace, string(encodedNames), query.MachineID)
	if queryError != nil {
		return nil, queryError
	}
	defer func() { readError = errors.Join(readError, rows.Close()) }()
	samples := []LatestSample{}
	for rows.Next() {
		var sample LatestSample
		var labels string
		if scanError := rows.Scan(&sample.MachineID, &sample.Name, &labels, &sample.Time, &sample.Value); scanError != nil {
			return nil, scanError
		}
		var decodeError error
		if sample.Labels, decodeError = labelsFrom(labels); decodeError != nil {
			return nil, decodeError
		}
		samples = append(samples, sample)
	}
	return samples, rows.Err()
}

// ReadAverages implements MetricsStore.
func (store *SQLiteStore) ReadAverages(ctx context.Context, query AverageQuery) (map[string]float64, error) {
	timeoutContext, cancel := context.WithTimeoutCause(ctx, store.readTimeout, ErrReadTimeout)
	defer cancel()
	averages, readError := store.readAverages(timeoutContext, query)
	if readError != nil {
		return nil, store.explainRead(timeoutContext, fmt.Errorf("reading the averages of %s.%s: %w", query.Namespace, query.Name, readError))
	}
	return averages, nil
}

// readAverages is ReadAverages without its timeout and the context of its
// errors.
func (store *SQLiteStore) readAverages(ctx context.Context, query AverageQuery) (_ map[string]float64, readError error) {
	rows, queryError := store.reader.QueryContext(ctx, readAveragesStatement,
		query.Namespace, query.Name, query.Minimum, query.Maximum, query.Period.Milliseconds())
	if queryError != nil {
		return nil, queryError
	}
	defer func() { readError = errors.Join(readError, rows.Close()) }()
	averages := map[string]float64{}
	for rows.Next() {
		var machineID string
		var average float64
		if scanError := rows.Scan(&machineID, &average); scanError != nil {
			return nil, scanError
		}
		averages[machineID] = average
	}
	return averages, rows.Err()
}
