package history

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/settings"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/metrics-store; AC numbers refer to it.

const testMachineID = "machine-1"

// testStart is the hub's time at the start of a test: in the middle of an
// hour, a ten-minute bucket, a minute and a second.
var testStart = time.Date(2026, time.March, 14, 15, 33, 21, 500*int(time.Millisecond), time.UTC)

// testClock is a hub clock that stands still until it's set.
type testClock struct {
	mutex sync.Mutex // guards now
	now   time.Time
}

func (clock *testClock) Now() time.Time {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	return clock.now
}

func (clock *testClock) advance(duration time.Duration) {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	clock.now = clock.now.Add(duration)
}

// testStore is a store in a directory of its own, with the settings it
// reads, its clock and its log.
type testStore struct {
	*SQLiteStore
	settings *settings.Store
	clock    *testClock
	logs     *bytes.Buffer
}

func newTestStore(test *testing.T) testStore {
	test.Helper()
	clock := &testClock{now: testStart}
	settingsStore := newTestSettings(test)
	logs := &bytes.Buffer{}
	store, openError := Open(context.Background(), Config{
		Path: filepath.Join(test.TempDir(), "metrics.db"), IsFirstStart: true, Settings: settingsStore,
		Now: clock.Now, Logger: slog.New(slog.NewJSONHandler(logs, nil)),
	})
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := store.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	return testStore{SQLiteStore: store, settings: settingsStore, clock: clock, logs: logs}
}

// newTestSettings returns the settings of a new hub.
func newTestSettings(test testing.TB) *settings.Store {
	test.Helper()
	testContext := context.Background()
	directory := test.TempDir()
	logger := slog.New(slog.DiscardHandler)
	mainDatabase := openTestDatabase(test, filepath.Join(directory, "elohim.db"))
	migrateError := database.MigrateMain(testContext, mainDatabase, database.MainMigrations(), "v0.1.0", filepath.Join(directory, "snapshots"), logger)
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	auditDatabase := openTestDatabase(test, filepath.Join(directory, "audit.db"))
	if migrateAuditError := database.MigrateAudit(testContext, auditDatabase, database.AuditMigrations(), logger); migrateAuditError != nil {
		test.Fatal(migrateAuditError)
	}
	return settings.NewStore(mainDatabase, audit.New(auditDatabase), settings.Addresses{}, make(chan struct{}, 1))
}

func openTestDatabase(test testing.TB, path string) *sql.DB {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := pool.Close(); closeError != nil {
			test.Errorf("closing %s: %v", path, closeError)
		}
	})
	return pool
}

// write stores samples as one batch of machineID, failing the test on an
// error, and returns what was dropped. It also checks that Write returns as
// stored just the samples it added.
func (store testStore) write(test *testing.T, machineID string, samples ...*agentprotocol.MetricSample) Drops {
	test.Helper()
	for _, sample := range samples {
		if rejection := agentprotocol.CheckMetricSample(sample); rejection != "" {
			test.Fatalf("the test's sample %v breaks the protocol's limits: %s", sample, rejection)
		}
	}
	countBefore := store.count(test, "SELECT COUNT(*) FROM samples")
	stored, drops, writeError := store.Write(context.Background(), machineID, samples)
	if writeError != nil {
		test.Fatal(writeError)
	}
	if addedCount := store.count(test, "SELECT COUNT(*) FROM samples") - countBefore; len(stored) != addedCount || len(stored) != len(samples)-drops.Count() {
		test.Errorf("%d samples returned as stored, want the %d added, and all %d but the dropped %+v", len(stored), addedCount, len(samples), drops)
	}
	return drops
}

// execute runs statement on the store's file, to set up what Write can't.
func (store testStore) execute(test *testing.T, statement string, arguments ...any) {
	test.Helper()
	if _, executeError := store.writer.ExecContext(context.Background(), statement, arguments...); executeError != nil {
		test.Fatal(executeError)
	}
}

// count returns the single number query gives.
func (store testStore) count(test *testing.T, query string, arguments ...any) int {
	test.Helper()
	var count int
	if scanError := store.reader.QueryRowContext(context.Background(), query, arguments...).Scan(&count); scanError != nil {
		test.Fatal(scanError)
	}
	return count
}

// storedSample is a row of samples with its series written out.
type storedSample struct {
	series string
	time   int64
	value  float64
}

// storedSamples returns every raw sample, by series and time.
func (store testStore) storedSamples(test *testing.T) []storedSample {
	test.Helper()
	var samples []storedSample
	store.readRows(test, `
		SELECT machine_id || ' ' || namespace || '.' || name || labels AS series, time, value
		FROM samples JOIN series ON series.id = series_id ORDER BY series, time`,
		func(rows *sql.Rows) error {
			var sample storedSample
			scanError := rows.Scan(&sample.series, &sample.time, &sample.value)
			samples = append(samples, sample)
			return scanError
		})
	return samples
}

// storedBucket is a row of a rollup table with its series written out.
type storedBucket struct {
	series                string
	start                 int64
	minimum, maximum, sum float64
	count                 int
}

const (
	oneMinuteBucketsQuery = `
		SELECT machine_id || ' ' || namespace || '.' || name || labels AS series, start, minimum, maximum, sum, count
		FROM one_minute_buckets JOIN series ON series.id = series_id ORDER BY series, start`
	tenMinuteBucketsQuery = `
		SELECT machine_id || ' ' || namespace || '.' || name || labels AS series, start, minimum, maximum, sum, count
		FROM ten_minute_buckets JOIN series ON series.id = series_id ORDER BY series, start`
)

// storedBuckets returns the buckets query gives, one of the two above.
func (store testStore) storedBuckets(test *testing.T, query string) []storedBucket {
	test.Helper()
	var buckets []storedBucket
	store.readRows(test, query, func(rows *sql.Rows) error {
		var bucket storedBucket
		scanError := rows.Scan(&bucket.series, &bucket.start, &bucket.minimum, &bucket.maximum, &bucket.sum, &bucket.count)
		buckets = append(buckets, bucket)
		return scanError
	})
	return buckets
}

// readRows calls scan for each row of query.
func (store testStore) readRows(test *testing.T, query string, scan func(rows *sql.Rows) error, arguments ...any) {
	test.Helper()
	rows, queryError := store.reader.QueryContext(context.Background(), query, arguments...)
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := errors.Join(rows.Err(), rows.Close()); closeError != nil {
			test.Fatal(closeError)
		}
	}()
	for rows.Next() {
		if scanError := scan(rows); scanError != nil {
			test.Fatal(scanError)
		}
	}
}

// sampleAt is a sample of core.<name> without labels.
func sampleAt(name string, sampleTime time.Time, value float64) *agentprotocol.MetricSample {
	return &agentprotocol.MetricSample{Namespace: "core", Name: name, TimestampUnixMilliseconds: sampleTime.UnixMilli(), Value: value}
}

func samplesOf(samples ...*agentprotocol.MetricSample) []*agentprotocol.MetricSample {
	return samples
}
