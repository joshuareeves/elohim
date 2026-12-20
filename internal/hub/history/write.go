package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"elohim/internal/hub/database"
	"elohim/internal/shared/agentprotocol"
)

const (
	// maximumSampleAge is how old a sample may be when it is stored. The
	// retention settings can't go below it: a repeat is recognized by the
	// raw sample it repeats.
	maximumSampleAge = 24 * time.Hour
	// maximumSampleLead is how far ahead of the hub's clock a sample may be,
	// for an agent whose clock is a little fast.
	maximumSampleLead = 60 * time.Second
)

// Lengths of time in milliseconds, the unit of timestamps.
const (
	millisecondsPerSecond     = int64(time.Second / time.Millisecond)
	millisecondsPerMinute     = int64(time.Minute / time.Millisecond)
	millisecondsPerTenMinutes = 10 * millisecondsPerMinute
)

const (
	findSeriesStatement = "SELECT id FROM series WHERE namespace = ? AND name = ? AND machine_id = ? AND labels = ?"
	// createSeriesStatement creates a series and returns its ID, or no row
	// if the machine has as many as it may.
	createSeriesStatement = `
		INSERT INTO series (namespace, name, machine_id, labels)
		SELECT ?1, ?2, ?3, ?4 WHERE (SELECT COUNT(*) FROM series WHERE machine_id = ?3) < ?5
		RETURNING id`
	findSampleStatement   = "SELECT time FROM samples WHERE series_id = ? AND time >= ? AND time < ?"
	insertSampleStatement = "INSERT INTO samples (series_id, time, value) VALUES (?, ?, ?)"

	// The rollups' statements differ only in their table. ?4 is the largest
	// finite number, which a sum stays at rather than become infinite.
	addToOneMinuteStatement = `
		INSERT INTO one_minute_buckets (series_id, start, minimum, maximum, sum, count) VALUES (?1, ?2, ?3, ?3, ?3, 1)
		ON CONFLICT (series_id, start) DO UPDATE SET
			minimum = min(minimum, excluded.minimum), maximum = max(maximum, excluded.maximum),
			sum = max(-?4, min(?4, sum + excluded.sum)), count = count + 1`
	addToTenMinuteStatement = `
		INSERT INTO ten_minute_buckets (series_id, start, minimum, maximum, sum, count) VALUES (?1, ?2, ?3, ?3, ?3, 1)
		ON CONFLICT (series_id, start) DO UPDATE SET
			minimum = min(minimum, excluded.minimum), maximum = max(maximum, excluded.maximum),
			sum = max(-?4, min(?4, sum + excluded.sum)), count = count + 1`
)

// Write implements MetricsStore.
func (store *SQLiteStore) Write(ctx context.Context, machineID string, samples []*agentprotocol.MetricSample) (
	stored []*agentprotocol.MetricSample, drops Drops, writeError error,
) {
	stored = make([]*agentprotocol.MetricSample, 0, len(samples))
	writeError = database.InTransaction(ctx, store.writer, func(transaction *sql.Tx) error {
		batch, prepareError := newBatch(ctx, transaction, machineID)
		if prepareError != nil {
			return prepareError
		}
		// Read here, once the transaction has the one connection that
		// writes: retention can't delete a raw sample after this that a
		// repeat in the batch would still be accepted for.
		now := store.now()
		batch.oldestTime = now.Add(-maximumSampleAge).UnixMilli()
		batch.newestTime = now.Add(maximumSampleLead).UnixMilli()
		for _, sample := range samples {
			isStored, storeError := batch.store(ctx, sample)
			if storeError != nil {
				return storeError
			}
			if isStored {
				stored = append(stored, sample)
			}
		}
		drops = batch.drops
		return nil
	})
	if writeError != nil {
		return nil, Drops{}, store.explain(fmt.Errorf("storing metric samples of machine %s: %w", machineID, writeError))
	}
	return stored, drops, nil
}

// batch is one batch being stored, in one transaction.
type batch struct {
	machineID string
	// oldestTime and newestTime are the first and the last timestamp that is
	// stored.
	oldestTime, newestTime int64
	drops                  Drops

	findSeries, createSeries, findSample, insertSample, addToOneMinute, addToTenMinute *sql.Stmt
}

// newBatch prepares the statements that store a batch. The transaction
// closes them when it ends.
func newBatch(ctx context.Context, transaction *sql.Tx, machineID string) (*batch, error) {
	batch := &batch{machineID: machineID}
	for _, preparation := range []struct {
		statement **sql.Stmt
		query     string
	}{
		{&batch.findSeries, findSeriesStatement},
		{&batch.createSeries, createSeriesStatement},
		{&batch.findSample, findSampleStatement},
		{&batch.insertSample, insertSampleStatement},
		{&batch.addToOneMinute, addToOneMinuteStatement},
		{&batch.addToTenMinute, addToTenMinuteStatement},
	} {
		//nolint:sqlclosecheck // database/sql closes a transaction's statements when it commits or rolls back.
		statement, prepareError := transaction.PrepareContext(ctx, preparation.query)
		if prepareError != nil {
			return nil, fmt.Errorf("preparing a statement: %w", prepareError)
		}
		*preparation.statement = statement
	}
	return batch, nil
}

// store stores sample and adds it to its two buckets, or counts why it is
// dropped. isStored says which of the two it was.
func (batch *batch) store(ctx context.Context, sample *agentprotocol.MetricSample) (isStored bool, storeError error) {
	// Compared with the bounds and never subtracted: an untrusted timestamp
	// can be any int64, and a difference could overflow.
	sampleTime := sample.GetTimestampUnixMilliseconds()
	if sampleTime < batch.oldestTime {
		batch.drops.TooOldCount++
		return false, nil
	}
	if sampleTime > batch.newestTime {
		batch.drops.TooFarAheadCount++
		return false, nil
	}
	seriesID, hasPlace, seriesError := batch.seriesOf(ctx, sample)
	if seriesError != nil {
		return false, seriesError
	}
	if !hasPlace {
		batch.drops.OverSeriesLimitCount++
		return false, nil
	}

	second := startOfPeriod(sampleTime, millisecondsPerSecond)
	var storedTime int64
	findError := batch.findSample.QueryRowContext(ctx, seriesID, second, second+millisecondsPerSecond).Scan(&storedTime)
	if findError == nil {
		if storedTime == sampleTime {
			batch.drops.RepeatedCount++
		} else {
			batch.drops.TooFrequentCount++
		}
		return false, nil
	}
	if !errors.Is(findError, sql.ErrNoRows) {
		return false, fmt.Errorf("looking for a stored sample: %w", findError)
	}

	if _, insertError := batch.insertSample.ExecContext(ctx, seriesID, sampleTime, sample.GetValue()); insertError != nil {
		return false, fmt.Errorf("storing a sample: %w", insertError)
	}
	minute := startOfPeriod(sampleTime, millisecondsPerMinute)
	if _, addError := batch.addToOneMinute.ExecContext(ctx, seriesID, minute, sample.GetValue(), math.MaxFloat64); addError != nil {
		return false, fmt.Errorf("updating a one-minute bucket: %w", addError)
	}
	tenMinutes := startOfPeriod(sampleTime, millisecondsPerTenMinutes)
	if _, addError := batch.addToTenMinute.ExecContext(ctx, seriesID, tenMinutes, sample.GetValue(), math.MaxFloat64); addError != nil {
		return false, fmt.Errorf("updating a ten-minute bucket: %w", addError)
	}
	return true, nil
}

// seriesOf returns the ID of sample's series, which it creates if it's new.
// hasPlace is false if the series is new and the machine may have no more.
// A created series always gets the sample, since a new one has none that it
// could repeat.
func (batch *batch) seriesOf(ctx context.Context, sample *agentprotocol.MetricSample) (seriesID int64, hasPlace bool, seriesError error) {
	labels, encodeError := labelsText(sample.GetLabels())
	if encodeError != nil {
		return 0, false, encodeError
	}
	findError := batch.findSeries.QueryRowContext(ctx, sample.GetNamespace(), sample.GetName(), batch.machineID, labels).Scan(&seriesID)
	if findError == nil {
		return seriesID, true, nil
	}
	if !errors.Is(findError, sql.ErrNoRows) {
		return 0, false, fmt.Errorf("looking for a series: %w", findError)
	}
	createError := batch.createSeries.QueryRowContext(ctx,
		sample.GetNamespace(), sample.GetName(), batch.machineID, labels, agentprotocol.MaximumSeriesPerAgent).Scan(&seriesID)
	if errors.Is(createError, sql.ErrNoRows) {
		return 0, false, nil
	}
	if createError != nil {
		return 0, false, fmt.Errorf("creating a series: %w", createError)
	}
	return seriesID, true, nil
}

// labelsText returns the one text that stands for a label set in the
// database: a JSON object with its names sorted. A change to it would turn
// every stored series into a new one, so a test holds it to its exact bytes.
func labelsText(labels map[string]string) (string, error) {
	if len(labels) == 0 {
		// A nil map would become null, and no labels are a nil map or an
		// empty one, depending on who built the sample.
		return "{}", nil
	}
	encodedLabels, encodeError := json.Marshal(labels)
	if encodeError != nil {
		return "", fmt.Errorf("encoding labels: %w", encodeError)
	}
	return string(encodedLabels), nil
}

// startOfPeriod returns when the period that timestamp lies in starts, for
// periods of length milliseconds counted from the Unix epoch.
func startOfPeriod(timestamp, length int64) int64 {
	elapsed := timestamp % length
	if elapsed < 0 {
		// Before 1970, as the samples of a hub whose clock isn't set can be:
		// Go's remainder takes the sign of the timestamp.
		elapsed += length
	}
	return timestamp - elapsed
}
