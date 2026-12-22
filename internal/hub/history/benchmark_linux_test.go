package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"elohim/internal/hub/database"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

const (
	// benchmarkMachineCount is AC 13's: the most machines the hub is made
	// for. Each has the series of benchmarkSeries.
	benchmarkMachineCount = 20
	collectionInterval    = 15 * time.Second
	collectionsPerDay     = int(24 * time.Hour / collectionInterval)
)

// benchmarkStart is when the simulated day starts: at a whole ten minutes, so
// that the rollups filled in before it and those Write makes don't share a
// bucket.
var benchmarkStart = time.Date(2026, time.March, 14, 0, 0, 0, 0, time.UTC)

// valueKind is what a simulated series measures. It decides how its numbers
// look, and by that their size: SQLite stores a whole number in fewer bytes.
type valueKind int

const (
	ratioValue valueKind = iota // a fraction from 0 to 1
	byteCountValue
	byteRateValue
	temperatureValue // half degrees
	constantValue    // what never changes, such as a disk's size
)

// seriesType is one series that every simulated machine has.
type seriesType struct {
	name   string
	labels map[string]string
	kind   valueKind
}

// benchmarkSeries returns the 80 series of a host with 16 threads, as the core
// collector names and labels them.
func benchmarkSeries() []seriesType {
	series := []seriesType{
		{metrics.CPUUsageRatio, nil, ratioValue},
		{metrics.MemoryUsedBytes, nil, byteCountValue},
		{metrics.MemoryCachedBytes, nil, byteCountValue},
		{metrics.MemoryFreeBytes, nil, byteCountValue},
		{metrics.MemoryTotalBytes, nil, constantValue},
		{metrics.SwapUsedBytes, nil, byteCountValue},
		{metrics.SwapTotalBytes, nil, constantValue},
		{metrics.UptimeSeconds, nil, byteCountValue},
	}
	addLabeled := func(name, label string, kind valueKind, labelValues ...string) {
		for _, labelValue := range labelValues {
			series = append(series, seriesType{name, map[string]string{label: labelValue}, kind})
		}
	}
	numbered := func(pattern string, count int) []string {
		texts := make([]string, 0, count)
		for number := range count {
			texts = append(texts, fmt.Sprintf(pattern, number))
		}
		return texts
	}
	addLabeled(metrics.CPUTimeRatio, "state", ratioValue, "user", "system", "iowait", "steal", "irq", "softirq", "nice", "idle")
	addLabeled(metrics.CPUCoreUsageRatio, "core", ratioValue, numbered("%d", 16)...)
	addLabeled(metrics.LoadAverage, "window", ratioValue, "1m", "5m", "15m")
	for _, name := range []string{metrics.DiskUsedBytes, metrics.DiskTotalBytes} {
		kind := byteCountValue
		if name == metrics.DiskTotalBytes {
			kind = constantValue
		}
		addLabeled(name, "mount", kind, "/", "/boot/efi", "/var", "/srv/media")
	}
	addLabeled(metrics.DiskReadBytesPerSecond, "device", byteRateValue, numbered("nvme%dn1", 3)...)
	addLabeled(metrics.DiskWriteBytesPerSecond, "device", byteRateValue, numbered("nvme%dn1", 3)...)
	addLabeled(metrics.NetworkReceiveBytesPerSecond, "interface", byteRateValue, numbered("enp%ds0", 4)...)
	addLabeled(metrics.NetworkTransmitBytesPerSecond, "interface", byteRateValue, numbered("enp%ds0", 4)...)
	addLabeled(metrics.TemperatureCelsius, "sensor", temperatureValue, numbered("coretemp: Core %d", 9)...)
	addLabeled(metrics.TemperatureHighCelsius, "sensor", constantValue, numbered("coretemp: Core %d", 7)...)
	addLabeled(metrics.TemperatureCriticalCelsius, "sensor", constantValue, numbered("coretemp: Core %d", 7)...)
	return series
}

// simulatedValue returns the value of a machine's series at a collection: the
// same for the same arguments, so the rollups can be computed without
// storing the samples.
func simulatedValue(kind valueKind, seriesNumber, collection int) float64 {
	// SplitMix64: far faster than a seeded generator per sample.
	mixed := uint64(seriesNumber)<<40 + uint64(collection) //nolint:gosec // G115: bits to mix, not numbers to keep.
	mixed = (mixed + 0x9e3779b97f4a7c15) * 0xbf58476d1ce4e5b9
	mixed = (mixed ^ mixed>>27) * 0x94d049bb133111eb
	random := float64((mixed^mixed>>31)>>11) / (1 << 53)
	// A slow wave with noise on it.
	level := 0.4 + 0.2*math.Sin(float64(collection)/900+float64(seriesNumber)) + 0.3*random
	switch kind {
	case byteCountValue:
		return math.Floor(level*(1<<22)) * 4096
	case byteRateValue:
		return level * 1e8
	case temperatureValue:
		return 35 + math.Floor(level*80)/2
	case constantValue:
		return 100
	case ratioValue:
	}
	return level
}

// collectionTime is when a simulated machine takes a collection, which are
// numbered from benchmarkStart. The machines don't do it all at once.
func collectionTime(machineIndex, collection int) time.Time {
	return benchmarkStart.Add(time.Duration(collection)*collectionInterval + time.Duration(machineIndex)*701*time.Millisecond)
}

func benchmarkMachineID(machineIndex int) string {
	return fmt.Sprintf("benchmarkmachine%010d", machineIndex)
}

// benchmarkCollection returns the samples of a machine's collection.
func benchmarkCollection(series []seriesType, machineIndex, collection int) []*agentprotocol.MetricSample {
	samples := make([]*agentprotocol.MetricSample, 0, len(series))
	timestamp := collectionTime(machineIndex, collection).UnixMilli()
	for seriesIndex, definition := range series {
		samples = append(samples, &agentprotocol.MetricSample{
			Namespace: metrics.CoreNamespace, Name: definition.name, Labels: definition.labels, TimestampUnixMilliseconds: timestamp,
			Value: simulatedValue(definition.kind, machineIndex*len(series)+seriesIndex, collection),
		})
	}
	return samples
}

const (
	fillOneMinuteStatement = "INSERT INTO one_minute_buckets (series_id, start, minimum, maximum, sum, count) VALUES (?, ?, ?, ?, ?, ?)"
	fillTenMinuteStatement = "INSERT INTO ten_minute_buckets (series_id, start, minimum, maximum, sum, count) VALUES (?, ?, ?, ?, ?, ?)"
)

// rollupFill is the part of one rollup tier that fillRollups puts in.
type rollupFill struct {
	statement     string
	lengthMinutes int
	// firstMinute is where it starts, counted from benchmarkStart and so
	// negative. It ends at benchmarkStart.
	firstMinute int
}

// fillRollups puts the buckets in store that Write would have made of the
// collections before benchmarkStart, for as long as each period says. Storing their samples
// would take hours. The buckets are computed from the same samples, and go in
// in the order they would have, all series of one period after those of the
// period before, since that order decides how full SQLite's pages get. Left
// out are the raw samples, which have expired by then, and the updates of a
// bucket while it fills.
func fillRollups(ctx context.Context, store *SQLiteStore, series []seriesType, machineCount int, oneMinutePeriod, tenMinutePeriod time.Duration) error {
	seriesIDs, createError := createBenchmarkSeries(ctx, store, series, machineCount)
	if createError != nil {
		return createError
	}
	const minutesPerTransaction = 60 // the periods are whole hours
	fills := []rollupFill{
		{fillOneMinuteStatement, 1, -int(oneMinutePeriod / time.Minute)}, {fillTenMinuteStatement, 10, -int(tenMinutePeriod / time.Minute)},
	}
	for firstMinute := min(fills[0].firstMinute, fills[1].firstMinute); firstMinute < 0; firstMinute += minutesPerTransaction {
		fillError := database.InTransaction(ctx, store.writer, func(transaction *sql.Tx) error {
			for _, fill := range fills {
				if firstMinute < fill.firstMinute {
					continue
				}
				if insertError := fill.insertBuckets(ctx, transaction, series, seriesIDs, firstMinute, firstMinute+minutesPerTransaction); insertError != nil {
					return insertError
				}
			}
			return nil
		})
		if fillError != nil {
			return fmt.Errorf("filling the rollups: %w", fillError)
		}
	}
	return nil
}

// createBenchmarkSeries creates the series of every machine and returns their
// IDs, the first machine's first.
func createBenchmarkSeries(ctx context.Context, store *SQLiteStore, series []seriesType, machineCount int) ([]int64, error) {
	seriesIDs := make([]int64, 0, machineCount*len(series))
	for machineIndex := range machineCount {
		for _, definition := range series {
			labels, encodeError := labelsText(definition.labels)
			if encodeError != nil {
				return nil, encodeError
			}
			var seriesID int64
			createError := store.writer.QueryRowContext(ctx, createSeriesStatement, metrics.CoreNamespace, definition.name,
				benchmarkMachineID(machineIndex), labels, agentprotocol.MaximumSeriesPerAgent).Scan(&seriesID)
			if createError != nil {
				return nil, fmt.Errorf("creating a series: %w", createError)
			}
			seriesIDs = append(seriesIDs, seriesID)
		}
	}
	return seriesIDs, nil
}

// insertBuckets inserts the tier's buckets from firstMinute until endMinute.
func (fill rollupFill) insertBuckets(
	ctx context.Context, transaction *sql.Tx, series []seriesType, seriesIDs []int64, firstMinute, endMinute int,
) (insertError error) {
	insert, prepareError := transaction.PrepareContext(ctx, fill.statement)
	if prepareError != nil {
		return prepareError
	}
	defer func() { insertError = errors.Join(insertError, insert.Close()) }()
	const collectionsPerMinute = int(time.Minute / collectionInterval)
	collectionsPerBucket := fill.lengthMinutes * collectionsPerMinute
	for minute := firstMinute; minute < endMinute; minute += fill.lengthMinutes {
		start := benchmarkStart.Add(time.Duration(minute) * time.Minute).UnixMilli()
		for seriesNumber, seriesID := range seriesIDs {
			kind := series[seriesNumber%len(series)].kind
			minimum, maximum, sum := math.Inf(1), math.Inf(-1), 0.0
			for offset := range collectionsPerBucket {
				value := simulatedValue(kind, seriesNumber, minute*collectionsPerMinute+offset)
				minimum, maximum, sum = min(minimum, value), max(maximum, value), sum+value
			}
			if _, executeError := insert.ExecContext(ctx, seriesID, start, minimum, maximum, sum, collectionsPerBucket); executeError != nil {
				return executeError
			}
		}
	}
	return nil
}

// AC-13: the benchmark's shortcut is honest: the rollups it fills in are the
// ones Write makes of the same collections.
func TestFilledRollupsAreThoseOfWrite(test *testing.T) {
	series := benchmarkSeries()[:5]
	const machineCount, period = 2, 2 * time.Hour
	filledStore, writtenStore := newTestStore(test), newTestStore(test)
	if fillError := fillRollups(context.Background(), filledStore.SQLiteStore, series, machineCount, period, period); fillError != nil {
		test.Fatal(fillError)
	}
	writtenStore.clock.advance(benchmarkStart.Sub(writtenStore.clock.Now()))
	for machineIndex := range machineCount {
		var samples []*agentprotocol.MetricSample
		for collection := -int(period / collectionInterval); collection < 0; collection++ {
			samples = append(samples, benchmarkCollection(series, machineIndex, collection)...)
		}
		if drops := writtenStore.write(test, benchmarkMachineID(machineIndex), samples...); drops != (Drops{}) {
			test.Fatalf("samples were dropped: %+v", drops)
		}
	}
	for _, query := range []string{oneMinuteBucketsQuery, tenMinuteBucketsQuery} {
		filledBuckets, writtenBuckets := filledStore.storedBuckets(test, query), writtenStore.storedBuckets(test, query)
		if len(filledBuckets) == 0 || !reflect.DeepEqual(filledBuckets, writtenBuckets) {
			test.Errorf("%d buckets were filled in that differ from the %d Write made", len(filledBuckets), len(writtenBuckets))
		}
	}
}

// benchmarkRun is one run of the benchmark: a store with its clock.
type benchmarkRun struct {
	*testing.B
	path   string
	store  *SQLiteStore
	clock  *testClock
	series []seriesType
}

// report prints a line of the results as it's known. Not Log: that keeps ten
// lines of a benchmark, and only shows them at the end of the hour it takes.
func (run *benchmarkRun) report(format string, values ...any) {
	fmt.Printf(format+"\n", values...)
}

// write stores a machine's collection, failing the benchmark unless all of it
// is stored.
func (run *benchmarkRun) write(machineIndex, collection int) {
	_, drops, writeError := run.store.Write(context.Background(), benchmarkMachineID(machineIndex), benchmarkCollection(run.series, machineIndex, collection))
	if writeError != nil || drops != (Drops{}) {
		run.Errorf("storing a batch dropped %+v and returned %v", drops, writeError)
	}
}

// AC-13: BenchmarkMetricsStore measures a metrics.db with all three tiers
// full: its size, how long storing a day takes, and how long each view of it.
// It takes over an hour and writes to the directory for temporary files, so
// run it with task benchmark-metrics-store, which puts that on a disk.
func BenchmarkMetricsStore(benchmark *testing.B) {
	if benchmark.N != 1 {
		benchmark.Skip("it measures one long run: use -benchtime 1x")
	}
	run := &benchmarkRun{
		B: benchmark, path: filepath.Join(benchmark.TempDir(), "metrics.db"), clock: &testClock{now: benchmarkStart}, series: benchmarkSeries(),
	}
	store, openError := Open(context.Background(), Config{
		Path: run.path, IsFirstStart: true, Settings: newTestSettings(benchmark), Now: run.clock.Now, Logger: slog.New(slog.DiscardHandler),
	})
	if openError != nil {
		benchmark.Fatal(openError)
	}
	defer func() {
		if closeError := store.Close(); closeError != nil {
			benchmark.Error(closeError)
		}
	}()
	run.store = store

	startedAt := time.Now()
	if fillError := fillRollups(context.Background(), store, run.series, benchmarkMachineCount, 6*day, 29*day); fillError != nil {
		benchmark.Fatal(fillError)
	}
	run.report("Rollups of the days before filled in after %v.", time.Since(startedAt).Round(time.Second))
	run.ingestDay()
	run.reportSizes("after the simulated day")
	run.reportViews()
	run.drainOutage()
	run.reportSizes("after the outage")
}

// ingestDay stores the day after benchmarkStart as it would arrive: every
// machine's collections live, except the last machine's, which has been
// unreachable. Its day comes oldest first in the day's last four minutes,
// beside the others' live samples.
func (run *benchmarkRun) ingestDay() {
	const liveMachineCount, backfillPeriod = benchmarkMachineCount - 1, 4 * time.Minute
	const backfillCollections = int(backfillPeriod / collectionInterval)
	const backfilledPerInterval = collectionsPerDay/backfillCollections + 1
	nextBackfillCollection := 0
	var liveDuration, backfillDuration time.Duration
	for collection := range collectionsPerDay {
		run.clock.advance(collectionTime(liveMachineCount, collection).Sub(run.clock.Now()))
		startedAt := time.Now()
		for machineIndex := range liveMachineCount {
			run.write(machineIndex, collection)
		}
		liveDuration += time.Since(startedAt)
		if collection < collectionsPerDay-backfillCollections {
			continue
		}
		startedAt = time.Now()
		for endOfTurn := min(nextBackfillCollection+backfilledPerInterval, collection+1); nextBackfillCollection < endOfTurn; nextBackfillCollection++ {
			run.write(liveMachineCount, nextBackfillCollection)
		}
		backfillDuration += time.Since(startedAt)
	}
	run.clock.advance(benchmarkStart.Add(24 * time.Hour).Sub(run.clock.Now()))
	liveBatchCount := liveMachineCount * collectionsPerDay
	run.report("The day of %d machines live, %d batches: %v, %v a batch.", liveMachineCount, liveBatchCount,
		liveDuration.Round(time.Second), (liveDuration / time.Duration(liveBatchCount)).Round(10*time.Microsecond))
	run.report("The day of 1 machine as backfill, %d batches: %v, %v a batch.", nextBackfillCollection,
		backfillDuration.Round(time.Second), (backfillDuration / time.Duration(nextBackfillCollection)).Round(10*time.Microsecond))
}

// drainOutage has the hub come back after a day without it: retention deletes
// what expired, and then all machines send the day they kept at once.
func (run *benchmarkRun) drainOutage() {
	run.clock.advance(24 * time.Hour)
	startedAt := time.Now()
	if expireError := run.store.expire(context.Background()); expireError != nil {
		run.Fatal(expireError)
	}
	run.report("Retention after a day without the hub: %v.", time.Since(startedAt).Round(time.Second))

	startedAt = time.Now()
	var machines sync.WaitGroup
	for machineIndex := range benchmarkMachineCount {
		machines.Go(func() {
			for collection := collectionsPerDay; collection < 2*collectionsPerDay; collection++ {
				run.write(machineIndex, collection)
			}
		})
	}
	machines.Wait()
	duration := time.Since(startedAt)
	run.report("All %d machines drain a day at once: %v, %.0f samples a second.", benchmarkMachineCount, duration.Round(time.Second),
		float64(benchmarkMachineCount*collectionsPerDay*len(run.series))/duration.Seconds())
}

// reportSizes reports the size of metrics.db and of each table in it, with
// the bytes a row takes. when says what has been stored.
func (run *benchmarkRun) reportSizes(when string) {
	// Moves what's left in the write-ahead log into the database.
	if _, checkpointError := run.store.writer.ExecContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)"); checkpointError != nil {
		run.Fatal(checkpointError)
	}
	information, inspectError := os.Stat(run.path)
	if inspectError != nil {
		run.Fatal(inspectError)
	}
	run.report("\nSize of metrics.db %s: %.0f MB.\n\n| Table | Rows | MB | Bytes a row |\n|---|---|---|---|", when, float64(information.Size())/1e6)
	for _, table := range []struct{ name, countQuery string }{
		{"samples", "SELECT COUNT(*) FROM samples"},
		{"one_minute_buckets", "SELECT COUNT(*) FROM one_minute_buckets"},
		{"ten_minute_buckets", "SELECT COUNT(*) FROM ten_minute_buckets"},
	} {
		var rowCount, byteCount float64
		countError := run.store.reader.QueryRowContext(context.Background(), table.countQuery).Scan(&rowCount)
		sizeError := run.store.reader.QueryRowContext(context.Background(), "SELECT SUM(pgsize) FROM dbstat WHERE name = ?", table.name).Scan(&byteCount)
		if readError := errors.Join(countError, sizeError); readError != nil {
			run.Fatal(readError)
		}
		run.report("| %s | %.0f | %.0f | %.1f |", table.name, rowCount, byteCount/1e6, byteCount/rowCount)
	}
}

// reportViews reports how long each of the range picker's views takes at 300
// and 1,000 points, for a metric with one series, for the one with the most,
// and for all metrics of a machine one after the other; and the latest query.
func (run *benchmarkRun) reportViews() {
	var allNames []string
	seriesCountByName := map[string]int{}
	for _, series := range run.series {
		if seriesCountByName[series.name] == 0 {
			allNames = append(allNames, series.name)
		}
		seriesCountByName[series.name]++
	}
	run.report("\n| View | Points | Series | Queries | From the disk, ms | Cached, ms |\n|---|---|---|---|---|---|")
	for viewIndex, view := range []struct {
		name   string
		length time.Duration
	}{{"1 h", time.Hour}, {"6 h", 6 * time.Hour}, {"24 h", day}, {"7 d", 7 * day}, {"30 d", 30 * day}} {
		for pointsIndex, points := range []int{300, 1000} {
			for namesIndex, names := range [][]string{{metrics.CPUUsageRatio}, {metrics.CPUCoreUsageRatio}, allNames} {
				// Another machine for each line of the table.
				machineIndex := ((viewIndex*2+pointsIndex)*3 + namesIndex) % benchmarkMachineCount
				now := run.clock.Now()
				query := Query{
					MachineID: benchmarkMachineID(machineIndex), Namespace: metrics.CoreNamespace,
					From: now.Add(-view.length).UnixMilli(), To: now.UnixMilli(), Points: points,
				}
				seriesCount := 0
				for _, name := range names {
					seriesCount += seriesCountByName[name]
				}
				uncachedMilliseconds, cachedMilliseconds := run.measure(func() error {
					returnedCount := 0
					for _, query.Name = range names {
						answer, readError := run.store.ReadHistory(context.Background(), query)
						if readError != nil {
							return readError
						}
						returnedCount += len(answer.Series)
					}
					if returnedCount != seriesCount {
						return fmt.Errorf("%d series in the answers, want %d", returnedCount, seriesCount)
					}
					return nil
				})
				run.report("| %s | %d | %d | %d | %.1f | %.1f |", view.name, points, seriesCount, len(names), uncachedMilliseconds, cachedMilliseconds)
			}
		}
	}
	for _, name := range []string{metrics.CPUUsageRatio, metrics.CPUCoreUsageRatio} {
		uncachedMilliseconds, cachedMilliseconds := run.measure(func() error {
			samples, readError := run.store.ReadLatest(context.Background(), LatestQuery{Namespace: metrics.CoreNamespace, Names: []string{name}})
			if readError == nil && len(samples) != benchmarkMachineCount*seriesCountByName[name] {
				return fmt.Errorf("%d latest samples", len(samples))
			}
			return readError
		})
		run.report("| latest | | %d | 1 | %.1f | %.1f |", benchmarkMachineCount*seriesCountByName[name], uncachedMilliseconds, cachedMilliseconds)
	}
}

// measure returns how long read takes in milliseconds: once with nothing of
// metrics.db in memory, and then the median of nine times with what it needs
// cached.
func (run *benchmarkRun) measure(read func() error) (uncachedMilliseconds, cachedMilliseconds float64) {
	const cachedRunCount = 9
	run.emptyCaches()
	durations := make([]float64, 0, cachedRunCount)
	for attempt := range 1 + cachedRunCount {
		startedAt := time.Now()
		if readError := read(); readError != nil {
			run.Fatal(readError)
		}
		milliseconds := time.Since(startedAt).Seconds() * 1000
		if attempt == 0 {
			uncachedMilliseconds = milliseconds
		} else {
			durations = append(durations, milliseconds)
		}
	}
	slices.Sort(durations)
	return uncachedMilliseconds, durations[cachedRunCount/2]
}

// emptyCaches has SQLite and the system forget what they hold of metrics.db.
// What lies below the system, such as a disk's own cache, keeps it.
func (run *benchmarkRun) emptyCaches() {
	// SQLite's cache goes with the connections that are closed.
	run.store.reader.SetMaxIdleConns(0)
	run.store.reader.SetMaxIdleConns(maximumConcurrentReads)
	if evictError := run.evictFromSystemCache(); evictError != nil {
		run.Fatal(evictError)
	}
}

// evictFromSystemCache has the system forget what it holds of metrics.db.
func (run *benchmarkRun) evictFromSystemCache() (evictError error) {
	file, openError := os.Open(run.path)
	if openError != nil {
		return openError
	}
	defer func() { evictError = errors.Join(evictError, file.Close()) }()
	// Only what has been written out can be forgotten.
	return errors.Join(file.Sync(), unix.Fadvise(int(file.Fd()), 0, 0, unix.FADV_DONTNEED))
}
