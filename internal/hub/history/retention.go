package history

import (
	"context"
	"fmt"
	"time"
)

// retentionInterval is the time between two retention runs.
const retentionInterval = 10 * time.Minute

// rowsPerDeletion is the most rows one statement of a retention run deletes.
// Samples that arrive meanwhile are stored between two statements.
const rowsPerDeletion = 5000

// The deletions go through the series and, within each, through its oldest
// rows only (CROSS JOIN keeps SQLite to that order), so a run costs what it
// deletes and not what is stored.
const (
	expireSamplesStatement = `
		DELETE FROM samples WHERE (series_id, time) IN (
			SELECT samples.series_id, samples.time
			FROM series CROSS JOIN samples ON samples.series_id = series.id
			WHERE samples.time < ? LIMIT ?)`
	expireOneMinuteBucketsStatement = `
		DELETE FROM one_minute_buckets WHERE (series_id, start) IN (
			SELECT one_minute_buckets.series_id, one_minute_buckets.start
			FROM series CROSS JOIN one_minute_buckets ON one_minute_buckets.series_id = series.id
			WHERE one_minute_buckets.start < ? LIMIT ?)`
	expireTenMinuteBucketsStatement = `
		DELETE FROM ten_minute_buckets WHERE (series_id, start) IN (
			SELECT ten_minute_buckets.series_id, ten_minute_buckets.start
			FROM series CROSS JOIN ten_minute_buckets ON ten_minute_buckets.series_id = series.id
			WHERE ten_minute_buckets.start < ? LIMIT ?)`
	// deleteEmptySeriesStatement reads the whole series table, which has a
	// few hundred rows per machine, and at most one row of the others for
	// each.
	deleteEmptySeriesStatement = `
		DELETE FROM series
		WHERE NOT EXISTS (SELECT 1 FROM samples WHERE series_id = series.id)
			AND NOT EXISTS (SELECT 1 FROM one_minute_buckets WHERE series_id = series.id)
			AND NOT EXISTS (SELECT 1 FROM ten_minute_buckets WHERE series_id = series.id)`
)

// RunRetention deletes what is older than the retention settings allow, at
// once and then every 10 minutes, until ctx is cancelled. Run it in the
// background as long as the store is open, and wait for it to return before
// Close. A run that fails is logged, and the next one tries again.
func (store *SQLiteStore) RunRetention(ctx context.Context) {
	ticker := time.NewTicker(retentionInterval)
	defer ticker.Stop()
	for {
		// A run cut short by the shutdown isn't a failure.
		if expireError := store.expire(ctx); expireError != nil && ctx.Err() == nil {
			store.logger.Error("couldn't delete expired metric history; trying again at the next run", "error", expireError)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// expire deletes the samples and buckets that are older than the retention
// settings allow, and the series that have none left in any tier. A sample's
// age is its timestamp's, a bucket's its start's.
func (store *SQLiteStore) expire(ctx context.Context) error {
	values, settingsError := store.settings.Get(ctx)
	if settingsError != nil {
		return settingsError
	}
	now := store.now()
	for _, tier := range []struct {
		name           string
		statement      string
		retentionHours int
	}{
		{"raw samples", expireSamplesStatement, values.MetricsRawRetentionHours},
		{"one-minute buckets", expireOneMinuteBucketsStatement, values.MetricsOneMinuteRetentionHours},
		{"ten-minute buckets", expireTenMinuteBucketsStatement, values.MetricsTenMinuteRetentionHours},
	} {
		oldestKept := now.Add(-time.Duration(tier.retentionHours) * time.Hour).UnixMilli()
		if deleteError := store.deleteBefore(ctx, tier.statement, oldestKept); deleteError != nil {
			return store.explain(fmt.Errorf("deleting expired %s: %w", tier.name, deleteError))
		}
	}
	if _, deleteError := store.writer.ExecContext(ctx, deleteEmptySeriesStatement); deleteError != nil {
		return store.explain(fmt.Errorf("deleting series without samples: %w", deleteError))
	}
	return nil
}

// deleteBefore runs statement, one of the expire statements, until nothing
// before oldestKept is left. Each time is a transaction of its own, after
// which the connection goes to a batch that waits for it.
func (store *SQLiteStore) deleteBefore(ctx context.Context, statement string, oldestKept int64) error {
	for {
		result, deleteError := store.writer.ExecContext(ctx, statement, oldestKept, rowsPerDeletion)
		if deleteError != nil {
			return deleteError
		}
		deletedCount, countError := result.RowsAffected()
		if countError != nil {
			return countError
		}
		if deletedCount < rowsPerDeletion {
			return nil
		}
	}
}
