package hub

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/database"
	"elohim/internal/hub/history"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/metrics-store; AC numbers refer to it.

const (
	metricsCreatedInformation = "created the metrics database"
	metricsMissingWarning     = "there was no metrics database: created an empty one, and any earlier metric history is gone"
)

// AC-8, AC-10: the hub creates metrics.db at its first start without a
// warning, deletes expired history as soon as it runs, closes the file when
// it stops, and warns when it starts again without the file.
func TestRunKeepsTheMetricsDatabase(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	metricsPath := metricsDatabasePath(dataDirectory)

	hub := startHub(test, dataDirectory, "127.0.0.1:0")
	if _, created := findLogEntry(test, hub.logs.String(), metricsCreatedInformation); !created {
		test.Errorf("the creation of metrics.db isn't logged; logs:\n%s", hub.logs.String())
	}
	if _, warned := findLogEntry(test, hub.logs.String(), metricsMissingWarning); warned {
		test.Error("the first start warns about a missing metrics.db")
	}
	stopAndCheckMetricsClosed(test, hub, metricsPath)

	// A sample that was stored two days ago, in all three tiers.
	storeSampleAt(test, metricsPath, time.Now().Add(-48*time.Hour))
	hub = startHub(test, dataDirectory, "127.0.0.1:0")
	waitForNoRawSamples(test, metricsPath)
	if _, warned := findLogEntry(test, hub.logs.String(), metricsMissingWarning); warned {
		test.Error("a start with a metrics.db warns that it's missing")
	}
	stopAndCheckMetricsClosed(test, hub, metricsPath)

	if removeError := os.Remove(metricsPath); removeError != nil {
		test.Fatal(removeError)
	}
	hub = startHub(test, dataDirectory, "127.0.0.1:0")
	warning, warned := findLogEntry(test, hub.logs.String(), metricsMissingWarning)
	if !warned || warning["level"] != "WARN" {
		test.Errorf("a later start without metrics.db logged %v, want a warning", warning)
	}
	stopAndCheckMetricsClosed(test, hub, metricsPath)
}

// AC-8: a metrics.db that can't be opened, for a reason other than its
// content, stops the hub.
func TestRunStopsWhenMetricsDatabaseCannotBeOpened(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	metricsPath := metricsDatabasePath(dataDirectory)
	if createError := os.Mkdir(metricsPath, 0o700); createError != nil {
		test.Fatal(createError)
	}

	// Run returns nil at the timeout if it started after all.
	timeoutContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	runError := Run(timeoutContext, testConfig(dataDirectory, "127.0.0.1:0"), slog.New(slog.DiscardHandler))

	if runError == nil || !strings.Contains(runError.Error(), metricsPath) {
		test.Errorf("Run returned %v, want an error naming %s", runError, metricsPath)
	}
}

// AC-10: the running hub takes the retention settings through the API, and
// refuses one outside its bounds.
func TestRunServesTheRetentionSettings(test *testing.T) {
	hub := startHub(test, ownerOnlyDirectory(test), "127.0.0.1:0")
	status, body := patchSettings(test, hub.address, `{"metricsRawRetentionHours": 48}`)
	want := `{"metricsOneMinuteRetentionHours":168,"metricsRawRetentionHours":48,"metricsTenMinuteRetentionHours":720}`
	if status != http.StatusOK || strings.TrimSpace(body) != want {
		test.Errorf("PATCH /api/v1/settings = %d %s, want 200 %s", status, body, want)
	}
	if status, body := patchSettings(test, hub.address, `{"metricsRawRetentionHours": 23}`); status != http.StatusBadRequest {
		test.Errorf("PATCH /api/v1/settings = %d %s, want 400", status, body)
	}
}

// stopAndCheckMetricsClosed stops hub, which must end without an error and
// with metrics.db closed, so that no write-ahead log is left beside it.
func stopAndCheckMetricsClosed(test *testing.T, hub runningHub, metricsPath string) {
	test.Helper()
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	if _, inspectError := os.Stat(metricsPath); inspectError != nil {
		test.Errorf("no metrics.db after the hub stopped: %v", inspectError)
	}
	if _, inspectError := os.Stat(metricsPath + "-wal"); !errors.Is(inspectError, os.ErrNotExist) {
		test.Errorf("a write-ahead log is left after the hub stopped (stat error: %v)", inspectError)
	}
}

// storeSampleAt stores one sample in metrics.db as a hub would have whose
// clock stood at sampleTime.
func storeSampleAt(test *testing.T, metricsPath string, sampleTime time.Time) {
	test.Helper()
	store, openError := history.Open(context.Background(), history.Config{
		Path: metricsPath, Now: func() time.Time { return sampleTime }, Logger: slog.New(slog.DiscardHandler),
	})
	if openError != nil {
		test.Fatal(openError)
	}
	drops, writeError := store.Write(context.Background(), "machine-1", []*agentprotocol.MetricSample{
		{Namespace: "core", Name: "uptime_seconds", TimestampUnixMilliseconds: sampleTime.UnixMilli(), Value: 1},
	})
	if closeError := errors.Join(writeError, store.Close()); closeError != nil || drops != (history.Drops{}) {
		test.Fatalf("storing a sample dropped %+v and returned %v", drops, closeError)
	}
}

// waitForNoRawSamples waits until metrics.db has no raw samples left, but
// still the sample's ten-minute bucket, which is kept for 30 days.
func waitForNoRawSamples(test *testing.T, metricsPath string) {
	test.Helper()
	pool, openError := database.Open(context.Background(), metricsPath)
	if openError != nil {
		test.Fatal(openError)
	}
	defer func() {
		if closeError := pool.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var sampleCount, bucketCount int
		scanError := pool.QueryRowContext(context.Background(), "SELECT (SELECT COUNT(*) FROM samples), (SELECT COUNT(*) FROM ten_minute_buckets)").
			Scan(&sampleCount, &bucketCount)
		if scanError != nil {
			test.Fatal(scanError)
		}
		if bucketCount != 1 {
			test.Fatalf("%d ten-minute buckets, want the 1 that hasn't expired", bucketCount)
		}
		if sampleCount == 0 {
			return
		}
		if time.Now().After(deadline) {
			test.Fatalf("%d expired raw samples are still there after 10s", sampleCount)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
