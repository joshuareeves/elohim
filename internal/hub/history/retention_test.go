package history

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/settings"
)

// tierTimes are the times left in each tier, in order.
type tierTimes struct {
	samples, oneMinuteBuckets, tenMinuteBuckets []int64
}

func (store testStore) tierTimes(test *testing.T) tierTimes {
	test.Helper()
	times := func(query string) []int64 {
		var rowTimes []int64
		store.readRows(test, query, func(rows *sql.Rows) error {
			var rowTime int64
			scanError := rows.Scan(&rowTime)
			rowTimes = append(rowTimes, rowTime)
			return scanError
		})
		return rowTimes
	}
	return tierTimes{
		samples:          times("SELECT time FROM samples ORDER BY time"),
		oneMinuteBuckets: times("SELECT start FROM one_minute_buckets ORDER BY start"),
		tenMinuteBuckets: times("SELECT start FROM ten_minute_buckets ORDER BY start"),
	}
}

// addRows creates the series core.load_average of testMachineID with a row
// in each tier at each of the ages, which Write would refuse.
func (store testStore) addRows(test *testing.T, ages ...time.Duration) {
	test.Helper()
	store.execute(test, "INSERT INTO series (id, namespace, name, machine_id, labels) VALUES (1, 'core', 'load_average', ?, '{}')", testMachineID)
	for _, age := range ages {
		rowTime := store.clock.Now().Add(-age).UnixMilli()
		store.execute(test, "INSERT INTO samples VALUES (1, ?, 1)", rowTime)
		store.execute(test, "INSERT INTO one_minute_buckets VALUES (1, ?, 1, 1, 1, 1)", rowTime)
		store.execute(test, "INSERT INTO ten_minute_buckets VALUES (1, ?, 1, 1, 1, 1)", rowTime)
	}
}

func (store testStore) mustExpire(test *testing.T) {
	test.Helper()
	if expireError := store.expire(context.Background()); expireError != nil {
		test.Fatal(expireError)
	}
}

func (store testStore) changeSettings(test *testing.T, update settings.Update) {
	test.Helper()
	if _, updateError := store.settings.Update(context.Background(), update, nil, audit.Caller{UserID: "mapleid", SessionID: "maplesessionid"}); updateError != nil {
		test.Fatal(updateError)
	}
}

const day = 24 * time.Hour

// AC-10: by default raw samples are kept for 24 hours, one-minute buckets for
// 7 days and ten-minute buckets for 30, to the millisecond; then each is
// deleted.
func TestExpireKeepsEachTierForItsDefaultAge(test *testing.T) {
	store := newTestStore(test)
	store.addRows(test, 0, day, day+time.Millisecond, 7*day, 7*day+time.Millisecond, 30*day, 30*day+time.Millisecond)

	store.mustExpire(test)

	timesAgo := func(ages ...time.Duration) []int64 {
		times := make([]int64, 0, len(ages))
		for _, age := range ages {
			times = append(times, testStart.Add(-age).UnixMilli())
		}
		return times
	}
	want := tierTimes{
		samples:          timesAgo(day, 0),
		oneMinuteBuckets: timesAgo(7*day, day+time.Millisecond, day, 0),
		tenMinuteBuckets: timesAgo(30*day, 7*day+time.Millisecond, 7*day, day+time.Millisecond, day, 0),
	}
	if times := store.tierTimes(test); !reflect.DeepEqual(times, want) {
		test.Errorf("left %v, want %v", times, want)
	}
}

// AC-10: each run uses the settings as they are then.
func TestExpireFollowsTheSettings(test *testing.T) {
	store := newTestStore(test)
	store.changeSettings(test, settings.Update{
		MetricsRawRetentionHours: &settings.HoursChange{Hours: 48}, MetricsOneMinuteRetentionHours: &settings.HoursChange{Hours: 72},
		MetricsTenMinuteRetentionHours: &settings.HoursChange{Hours: 96},
	})
	store.addRows(test, 1*day, 2*day, 3*day, 4*day, 5*day)
	rowsLeftPerTier := func() [3]int {
		times := store.tierTimes(test)
		return [3]int{len(times.samples), len(times.oneMinuteBuckets), len(times.tenMinuteBuckets)}
	}

	store.mustExpire(test)
	if counts := rowsLeftPerTier(); counts != [3]int{2, 3, 4} {
		test.Errorf("%v rows left per tier, want 2, 3 and 4 with ages of 2, 3 and 4 days", counts)
	}
	store.changeSettings(test, settings.Update{
		MetricsRawRetentionHours: &settings.HoursChange{Hours: 24}, MetricsOneMinuteRetentionHours: &settings.HoursChange{Hours: 24},
		MetricsTenMinuteRetentionHours: &settings.HoursChange{Hours: 24},
	})
	store.mustExpire(test)
	if counts := rowsLeftPerTier(); counts != [3]int{1, 1, 1} {
		test.Errorf("%v rows left per tier, want 1 each after lowering all ages to a day", counts)
	}
}

// AC-5, AC-10: a series goes with its last row in any tier, and gives its
// place back; until then it keeps it, however long it has been silent.
func TestExpireDeletesASeriesWithItsLastBucket(test *testing.T) {
	store := newTestStore(test)
	store.write(test, testMachineID, numberedSamples(testStart, 0, 500)...)
	store.write(test, testMachineID, numberedSamples(testStart.Add(-20*time.Minute), 0, 499)...)
	store.clock.advance(30*day - 10*time.Minute)
	store.mustExpire(test)

	// Only number 499's newest ten-minute bucket, and the others', is left.
	now := store.clock.Now()
	if times := store.tierTimes(test); len(times.samples) != 0 || len(times.oneMinuteBuckets) != 0 || len(times.tenMinuteBuckets) != 500 {
		test.Fatalf("%d samples, %d one-minute and %d ten-minute buckets left, want 0, 0 and 500",
			len(times.samples), len(times.oneMinuteBuckets), len(times.tenMinuteBuckets))
	}
	if drops := store.write(test, testMachineID, numberedSamples(now, 500, 501)...); drops != (Drops{OverSeriesLimitCount: 1}) {
		test.Errorf("dropped %+v, want a new series refused while all 500 have a bucket", drops)
	}
	if drops := store.write(test, testMachineID, numberedSamples(now, 0, 499)...); drops != (Drops{}) {
		test.Errorf("dropped %+v, want the silent series to have kept their places", drops)
	}

	store.clock.advance(10 * time.Minute)
	store.mustExpire(test)

	if count := store.count(test, "SELECT COUNT(*) FROM series"); count != 499 {
		test.Errorf("%d series left, want 499 without the one that has no rows", count)
	}
	highestID := store.count(test, "SELECT seq FROM sqlite_sequence WHERE name = 'series'")
	if drops := store.write(test, testMachineID, numberedSamples(store.clock.Now(), 499, 501)...); drops != (Drops{OverSeriesLimitCount: 1}) {
		test.Errorf("dropped %+v, want the one free place taken", drops)
	}
	if newest := store.count(test, "SELECT MAX(id) FROM series"); newest != highestID+1 {
		test.Errorf("the new series has ID %d, want %d: IDs are never reused", newest, highestID+1)
	}
}

// AC-9, AC-10: a sample sent again is recognized until it's too old to be
// stored, right after retention too, with raw samples kept for the least
// time allowed.
func TestExpireNeverLetsARepeatCountTwice(test *testing.T) {
	store := newTestStore(test)
	sample := sampleAt("load_average", testStart, 1)
	store.write(test, testMachineID, sample)

	store.clock.advance(day)
	store.mustExpire(test)
	if drops := store.write(test, testMachineID, sample); drops != (Drops{RepeatedCount: 1}) {
		test.Errorf("dropped %+v at 24 hours, want it repeated", drops)
	}
	store.clock.advance(time.Millisecond)
	store.mustExpire(test)
	if drops := store.write(test, testMachineID, sample); drops != (Drops{TooOldCount: 1}) {
		test.Errorf("dropped %+v past 24 hours, want it too old", drops)
	}
	if buckets := store.storedBuckets(test, oneMinuteBucketsQuery); len(buckets) != 1 || buckets[0].count != 1 {
		test.Errorf("buckets %v, want one with a single sample", buckets)
	}
}

// AC-10: a run deletes in pieces, so that a batch waits for one piece at
// most, and still deletes everything that has expired.
func TestExpireDeletesInPieces(test *testing.T) {
	store := newTestStore(test)
	store.addRows(test, 0)
	expiredStart := testStart.Add(-31 * day).UnixMilli()
	const expiredCount = 2*rowsPerDeletion + 1
	store.execute(test, `
		WITH RECURSIVE numbers (number) AS (SELECT 1 UNION ALL SELECT number + 1 FROM numbers WHERE number < ?)
		INSERT INTO samples SELECT 1, ? + number, 1 FROM numbers`, expiredCount, expiredStart)

	result, deleteError := store.writer.ExecContext(context.Background(), expireSamplesStatement, testStart.UnixMilli(), rowsPerDeletion)
	if deleteError != nil {
		test.Fatal(deleteError)
	}
	if deletedCount, countError := result.RowsAffected(); countError != nil || deletedCount != rowsPerDeletion {
		test.Errorf("one statement deleted %d rows (%v), want %d", deletedCount, countError, rowsPerDeletion)
	}
	store.mustExpire(test)
	if times := store.tierTimes(test); len(times.samples) != 1 {
		test.Errorf("%d samples left, want only the new one", len(times.samples))
	}
}

// AC-10, AC-11, AC-12: no statement that runs all the time reads a whole table of samples
// or buckets, which hold millions of rows. Only the series table, with a few
// hundred rows per machine, is read whole.
func TestStatementsDoNotScanTheDataTables(test *testing.T) {
	store := newTestStore(test)
	for _, statement := range []string{
		findSeriesStatement, createSeriesStatement, findSampleStatement, addToOneMinuteStatement, addToTenMinuteStatement,
		expireSamplesStatement, expireOneMinuteBucketsStatement, expireTenMinuteBucketsStatement, deleteEmptySeriesStatement,
		readSamplesStatement, readOneMinuteBucketsStatement, readTenMinuteBucketsStatement, listSeriesStatement, readLatestStatement,
		readAveragesStatement,
	} {
		// EXPLAIN runs nothing, so any value will do for the parameters.
		arguments := make([]any, parameterCount(statement))
		store.readRows(test, "EXPLAIN QUERY PLAN "+statement, func(rows *sql.Rows) error {
			var id, parent, unusedColumn int
			var detail string
			scanError := rows.Scan(&id, &parent, &unusedColumn, &detail)
			// A CONSTANT ROW is a SELECT without a table, and json_each reads
			// what it's given.
			if strings.HasPrefix(detail, "SCAN") && !strings.HasPrefix(detail, "SCAN series") && !strings.HasPrefix(detail, "SCAN json_each") &&
				detail != "SCAN CONSTANT ROW" {
				test.Errorf("%s\nreads a whole table: %s", statement, detail)
			}
			return scanError
		}, arguments...)
	}
}

// parameterCount returns how many parameters statement has: the highest
// number if they're numbered, and otherwise how many question marks.
func parameterCount(statement string) int {
	for number := 9; number > 0; number-- {
		if strings.Contains(statement, "?"+string(rune('0'+number))) {
			return number
		}
	}
	return strings.Count(statement, "?")
}

// AC-10: retention runs at start and every 10 minutes until it's stopped. A
// run that fails is logged, and the next one tries again.
func TestRunRetentionRunsEveryTenMinutes(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		store := newTestStore(test)
		store.addRows(test, 0, 25*time.Hour)
		runContext, stop := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			store.RunRetention(runContext)
		}()
		samplesLeft := func() int { return store.count(test, "SELECT COUNT(*) FROM samples") }

		synctest.Wait()
		if count := samplesLeft(); count != 1 {
			test.Errorf("%d samples after the start, want 1", count)
		}

		store.clock.advance(25 * time.Hour)
		time.Sleep(10*time.Minute - time.Nanosecond)
		synctest.Wait()
		if count := samplesLeft(); count != 1 {
			test.Errorf("%d samples just before the second run, want 1", count)
		}
		store.execute(test, "ALTER TABLE samples RENAME TO hidden")
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if logs := store.logs.String(); strings.Count(logs, `"level":"ERROR"`) != 1 || !strings.Contains(logs, "deleting expired raw samples") {
			test.Errorf("logged %s, want one error for the failed run", logs)
		}

		store.execute(test, "ALTER TABLE hidden RENAME TO samples")
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if count := samplesLeft(); count != 0 {
			test.Errorf("%d samples after the third run, want none", count)
		}

		stop()
		<-stopped
		if count := strings.Count(store.logs.String(), `"level":"ERROR"`); count != 1 {
			test.Errorf("%d errors logged, want stopping to add none", count)
		}
	})
}

// AC-10: a run that is stopped part-way ends at once.
func TestExpireStopsWhenCancelled(test *testing.T) {
	store := newTestStore(test)
	cancelledContext, cancel := context.WithCancel(context.Background())
	cancel()
	if expireError := store.expire(cancelledContext); !errors.Is(expireError, context.Canceled) {
		test.Errorf("expire returned %v, want context.Canceled", expireError)
	}
}
