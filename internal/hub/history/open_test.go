package history

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/database"
	"elohim/internal/hub/database/databasetest"
)

// openAt opens the store at path with the test's clock and returns it, its
// log and Open's error.
func openAt(test *testing.T, path string, isFirstStart bool) (*SQLiteStore, []map[string]any, error) {
	test.Helper()
	var logs bytes.Buffer
	clock := &testClock{now: testStart}
	store, openError := Open(context.Background(), Config{
		Path: path, IsFirstStart: isFirstStart, Settings: newTestSettings(test), Now: clock.Now, Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
	})
	var entries []map[string]any
	for line := range strings.Lines(logs.String()) {
		var entry map[string]any
		if decodeError := json.Unmarshal([]byte(line), &entry); decodeError != nil {
			test.Fatal(decodeError)
		}
		entries = append(entries, entry)
	}
	return store, entries, openError
}

// mustOpenAt is openAt for a file that Open must be able to deal with.
func mustOpenAt(test *testing.T, path string, isFirstStart bool) (testStore, []map[string]any) {
	test.Helper()
	store, entries, openError := openAt(test, path, isFirstStart)
	if openError != nil {
		test.Fatal(openError)
	}
	return testStore{SQLiteStore: store}, entries
}

func (store testStore) mustClose(test *testing.T) {
	test.Helper()
	if closeError := store.Close(); closeError != nil {
		test.Fatal(closeError)
	}
}

// entriesAbove returns the log entries at level WARN or ERROR.
func entriesAbove(entries []map[string]any) []map[string]any {
	var seriousEntries []map[string]any
	for _, entry := range entries {
		if entry["level"] == "WARN" || entry["level"] == "ERROR" {
			seriousEntries = append(seriousEntries, entry)
		}
	}
	return seriousEntries
}

// createStore creates metrics.db in a new directory with one sample in it,
// and returns its path.
func createStore(test *testing.T) string {
	test.Helper()
	path := filepath.Join(test.TempDir(), "metrics.db")
	store, _ := mustOpenAt(test, path, true)
	store.write(test, testMachineID, sampleAt("uptime_seconds", testStart, 1))
	store.mustClose(test)
	return path
}

// createNewerStore is createStore for a file that a newer hub has migrated since. The table that
// it added has a row of the sample's series.
func createNewerStore(test *testing.T) string {
	test.Helper()
	path := createStore(test)
	pool := openTestDatabase(test, path)
	newerMigrations := databasetest.NewerMetricsMigrations(test, database.MetricsMigrations())
	_, migrateError := database.MigrateMetrics(context.Background(), pool, newerMigrations, slog.New(slog.DiscardHandler))
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	if _, insertError := pool.ExecContext(context.Background(), "INSERT INTO one_hour_buckets SELECT id, 0, 1 FROM series"); insertError != nil {
		test.Fatal(insertError)
	}
	if closeError := pool.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	return path
}

func fileNames(test *testing.T, directory string) []string {
	test.Helper()
	entries, readError := os.ReadDir(directory)
	if readError != nil {
		test.Fatal(readError)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func writeFile(test *testing.T, path string, content []byte) {
	test.Helper()
	if writeError := os.WriteFile(path, content, 0o600); writeError != nil {
		test.Fatal(writeError)
	}
}

func readFile(test *testing.T, path string) []byte {
	test.Helper()
	content, readError := os.ReadFile(path) //nolint:gosec // G304: the path is the test's own.
	if readError != nil {
		test.Fatal(readError)
	}
	return content
}

// AC-8: a new metrics.db is in WAL mode and takes samples, and what was
// stored is there after a restart, which logs nothing.
func TestOpenKeepsTheHistory(test *testing.T) {
	path := createStore(test)

	store, entries := mustOpenAt(test, path, false)
	defer store.mustClose(test)

	if len(entries) != 0 {
		test.Errorf("opening an up-to-date file logged %v, want nothing", entries)
	}
	if samples := store.storedSamples(test); len(samples) != 1 {
		test.Errorf("stored samples %v after a restart, want the one written before", samples)
	}
	var journalMode string
	if scanError := store.reader.QueryRowContext(context.Background(), "PRAGMA journal_mode").Scan(&journalMode); scanError != nil {
		test.Fatal(scanError)
	}
	if journalMode != "wal" {
		test.Errorf("journal mode %s, want wal", journalMode)
	}
}

// AC-8: a missing file is recreated empty with a warning, but without one
// on the hub's first start. A write-ahead log left over from the missing
// file isn't read into the new one.
func TestOpenCreatesAMissingFile(test *testing.T) {
	for name, testCase := range map[string]struct {
		isFirstStart bool
		wantLevel    string
	}{
		"first start": {isFirstStart: true, wantLevel: "INFO"},
		"later start": {isFirstStart: false, wantLevel: "WARN"},
	} {
		test.Run(name, func(test *testing.T) {
			path := filepath.Join(test.TempDir(), "metrics.db")
			writeFile(test, path+"-wal", leftoverWriteAheadLog(test))

			store, entries := mustOpenAt(test, path, testCase.isFirstStart)
			defer store.mustClose(test)

			last := entries[len(entries)-1]
			if last["level"] != testCase.wantLevel || last["path"] != path || !strings.Contains(last["msg"].(string), "created") {
				test.Errorf("logged %v, want the creation of %s at level %s", last, path, testCase.wantLevel)
			}
			if !testCase.isFirstStart != (len(entriesAbove(entries)) == 1) {
				test.Errorf("logged %v, want a warning only on a later start", entries)
			}
			if samples := store.storedSamples(test); len(samples) != 0 {
				test.Errorf("a new file holds %v, want nothing", samples)
			}
			if drops := store.write(test, testMachineID, sampleAt("uptime_seconds", testStart, 1)); drops != (Drops{}) {
				test.Errorf("a new file dropped %+v, want the sample stored", drops)
			}
		})
	}
}

// leftoverWriteAheadLog returns the write-ahead log of a store that has a
// sample and wasn't closed, as after a power cut.
func leftoverWriteAheadLog(test *testing.T) []byte {
	test.Helper()
	path := filepath.Join(test.TempDir(), "metrics.db")
	store, _ := mustOpenAt(test, path, true)
	defer store.mustClose(test)
	store.write(test, testMachineID, sampleAt("uptime_seconds", testStart, 1))
	content := readFile(test, path+"-wal")
	if len(content) == 0 {
		test.Fatal("an open store has no write-ahead log")
	}
	return content
}

// overwrite replaces the bytes of the file at path from offset.
func overwrite(test *testing.T, path string, offset int64, content []byte) {
	test.Helper()
	file, openError := os.OpenFile(path, os.O_WRONLY, 0) //nolint:gosec // G304: the path is the test's own.
	if openError != nil {
		test.Fatal(openError)
	}
	_, writeError := file.WriteAt(content, offset)
	if closeError := errors.Join(writeError, file.Close()); closeError != nil {
		test.Fatal(closeError)
	}
}

// AC-8: a file that SQLite says isn't a database, or is corrupt, whether
// that shows on opening or on migrating, is renamed aside unchanged, with
// the files beside it, and replaced, and an error is logged. The same goes for
// one with the schema of a newer hub (AC-1 of m2/upgrade).
func TestOpenSetsAnUnreadableFileAside(test *testing.T) {
	const pageSize = 4096
	cases := map[string]func(test *testing.T, path string){
		"not a database": func(test *testing.T, path string) {
			writeFile(test, path, bytes.Repeat([]byte("not a database. "), pageSize))
		},
		"a corrupt first page": func(test *testing.T, path string) {
			overwrite(test, path, 100, bytes.Repeat([]byte{0xff}, pageSize-100))
		},
		// The header and the schema are intact, so opening it works.
		"a corrupt version table": func(test *testing.T, path string) {
			overwrite(test, path, pageOf(test, path, "goose_db_version")*pageSize, bytes.Repeat([]byte{0xff}, pageSize))
		},
	}
	check := func(name string, create func(test *testing.T) string, damage func(test *testing.T, path string)) {
		test.Run(name, func(test *testing.T) {
			path := create(test)
			directory := filepath.Dir(path)
			damage(test, path)
			damagedContent := readFile(test, path)

			store, entries := mustOpenAt(test, path, false)

			wantSetAside := filepath.Join(directory, "metrics-set-aside-20260314T153321Z.db")
			seriousEntries := entriesAbove(entries)
			if len(seriousEntries) != 1 || seriousEntries[0]["level"] != "ERROR" || seriousEntries[0]["set_aside_as"] != wantSetAside || seriousEntries[0]["error"] == nil {
				test.Errorf("logged %v, want one error with the path %s and the reason", seriousEntries, wantSetAside)
			}
			if content := readFile(test, wantSetAside); !bytes.Equal(content, damagedContent) {
				test.Error("the file that was set aside isn't the damaged one, unchanged")
			}
			if samples := store.storedSamples(test); len(samples) != 0 {
				test.Errorf("the new file holds %v, want nothing", samples)
			}
			if drops := store.write(test, testMachineID, sampleAt("uptime_seconds", testStart, 1)); drops != (Drops{}) {
				test.Errorf("the new file dropped %+v, want the sample stored", drops)
			}
			store.mustClose(test)
			if names := fileNames(test, directory); !slices.Equal(names, []string{filepath.Base(wantSetAside), "metrics.db"}) {
				test.Errorf("files %v, want the new one and the one set aside", names)
			}
		})
	}
	for name, damage := range cases {
		check(name, createStore, damage)
		check(name+" of a newer hub", createNewerStore, damage)
	}
}

// pageOf returns the number, from 0, of the first page of table in the
// database at path.
func pageOf(test *testing.T, path, table string) int64 {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	var rootPage int64
	scanError := pool.QueryRowContext(context.Background(), "SELECT rootpage FROM sqlite_schema WHERE name = ?", table).Scan(&rootPage)
	if closeError := errors.Join(scanError, pool.Close()); closeError != nil {
		test.Fatal(closeError)
	}
	return rootPage - 1
}

// AC-8: the files SQLite keeps beside the database go with it.
func TestSetAsideTakesTheFilesBesideTheDatabase(test *testing.T) {
	directory := test.TempDir()
	path := filepath.Join(directory, "metrics.db")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		writeFile(test, path+suffix, []byte("content"+suffix))
	}

	setAsidePath, setAsideError := setAside(path, testStart)

	if setAsideError != nil {
		test.Fatal(setAsideError)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if content := readFile(test, setAsidePath+suffix); string(content) != "content"+suffix {
			test.Errorf("%s%s holds %q, want what was beside the database", setAsidePath, suffix, content)
		}
	}
	if names := fileNames(test, directory); len(names) != 3 {
		test.Errorf("files %v, want only the three set aside", names)
	}
}

// AC-8: a file set aside earlier is never replaced: Open fails instead, and
// leaves every file as it was.
func TestOpenNeverReplacesAFileSetAsideEarlier(test *testing.T) {
	for _, takenName := range []string{"metrics-set-aside-20260314T153321Z.db", "metrics-set-aside-20260314T153321Z.db-wal"} {
		test.Run(takenName, func(test *testing.T) {
			directory := test.TempDir()
			path := filepath.Join(directory, "metrics.db")
			damagedContent := bytes.Repeat([]byte("not a database. "), 4096)
			writeFile(test, path, damagedContent)
			writeFile(test, filepath.Join(directory, takenName), []byte("set aside earlier"))

			_, _, openError := openAt(test, path, false)

			if openError == nil || !strings.Contains(openError.Error(), takenName) {
				test.Errorf("Open returned %v, want an error naming %s", openError, takenName)
			}
			if content := readFile(test, filepath.Join(directory, takenName)); string(content) != "set aside earlier" {
				test.Errorf("%s was replaced", takenName)
			}
			if content := readFile(test, path); !bytes.Equal(content, damagedContent) {
				test.Error("metrics.db changed")
			}
		})
	}
}

// AC-1 of m2/upgrade: a file with the schema of a newer hub is used, with a warning that names both
// versions. Its samples are shown, new ones are stored and rolled up, and expired ones are deleted.
func TestOpenGoesOnWithANewerSchema(test *testing.T) {
	path := createNewerStore(test)
	newestKnownVersion, versionError := database.NewestVersion(database.MetricsMigrations())
	if versionError != nil {
		test.Fatal(versionError)
	}

	store, entries := mustOpenAt(test, path, false)
	defer store.mustClose(test)

	if len(entries) != 1 || entries[0]["level"] != "WARN" || entries[0]["schema_version"] != float64(databasetest.NewerVersion) || entries[0]["newest_known_version"] != float64(newestKnownVersion) {
		test.Errorf("logged %v, want one warning with the versions %d and %d", entries, databasetest.NewerVersion, newestKnownVersion)
	}

	// createStore has written the uptime 1. These go into the same buckets, and into a new series.
	secondTime := testStart.Add(15 * time.Second)
	if drops := store.write(test, testMachineID, sampleAt("uptime_seconds", secondTime, 3), sampleAt("load_average", secondTime, 5)); drops != (Drops{}) {
		test.Errorf("dropped %+v, want both samples stored", drops)
	}

	query := queryOf("uptime_seconds", testStart.Add(-time.Hour), secondTime.Add(time.Second), 1000)
	wantPoints := []Point{{testStart.UnixMilli(), 1, 1, 1}, {secondTime.UnixMilli(), 3, 3, 3}}
	if series := store.readHistory(test, query).Series; len(series) != 1 || !slices.Equal(series[0].Points, wantPoints) {
		test.Errorf("the history is %+v, want the points %v", series, wantPoints)
	}
	latest, latestError := store.ReadLatest(context.Background(), LatestQuery{Namespace: "core", Names: []string{"uptime_seconds", "load_average"}})
	if latestError != nil || len(latest) != 2 || latest[0].Value != 5 || latest[1].Value != 3 {
		test.Errorf("the latest samples are %+v (%v), want 5 and 3", latest, latestError)
	}
	averages, averagesError := store.ReadAverages(context.Background(), AverageQuery{Namespace: "core", Name: "uptime_seconds", Period: time.Minute, Maximum: 10})
	if averagesError != nil || averages[testMachineID] != 2 {
		test.Errorf("the averages are %v (%v), want 2", averages, averagesError)
	}
	const loadSeries, uptimeSeries = "machine-1 core.load_average{}", "machine-1 core.uptime_seconds{}"
	for bucketQuery, length := range map[string]int64{oneMinuteBucketsQuery: millisecondsPerMinute, tenMinuteBucketsQuery: millisecondsPerTenMinutes} {
		start := startOfPeriod(testStart.UnixMilli(), length)
		want := []storedBucket{{loadSeries, start, 5, 5, 5, 1}, {uptimeSeries, start, 1, 3, 4, 2}}
		if buckets := store.storedBuckets(test, bucketQuery); !slices.Equal(buckets, want) {
			test.Errorf("the buckets are %v, want %v", buckets, want)
		}
	}

	store.now = func() time.Time { return testStart.Add(2 * day) }
	store.mustExpire(test)
	if times := store.tierTimes(test); len(times.samples) != 0 || len(times.oneMinuteBuckets) != 2 || len(times.tenMinuteBuckets) != 2 {
		test.Errorf("after 2 days %+v is left, want only the buckets", times)
	}
	store.now = func() time.Time { return testStart.Add(31 * day) }
	store.mustExpire(test)
	if times := store.tierTimes(test); len(times.oneMinuteBuckets) != 0 || len(times.tenMinuteBuckets) != 0 || store.count(test, "SELECT COUNT(*) FROM series") != 0 {
		test.Errorf("after 31 days %+v is left, want nothing", times)
	}
	if rowCount := store.count(test, "SELECT COUNT(*) FROM one_hour_buckets"); rowCount != 1 {
		test.Errorf("the newer hub's own table has %d rows, want its 1", rowCount)
	}
}

// AC-8: any other failure stops the hub and leaves the file where it is,
// since it may hold good history.
func TestOpenFailsWithoutTouchingAFileItCannotOpenOrMigrate(test *testing.T) {
	cases := map[string]func(test *testing.T, path string){
		"a directory in its place": func(test *testing.T, path string) {
			if createError := os.Mkdir(path, 0o700); createError != nil {
				test.Fatal(createError)
			}
		},
		// Migration 1 creates a table that is already there.
		"a failing migration": func(test *testing.T, path string) {
			pool, openError := database.Open(context.Background(), path)
			if openError != nil {
				test.Fatal(openError)
			}
			_, createError := pool.ExecContext(context.Background(), "CREATE TABLE samples (id INTEGER PRIMARY KEY)")
			if closeError := errors.Join(createError, pool.Close()); closeError != nil {
				test.Fatal(closeError)
			}
		},
	}
	for name, prepare := range cases {
		test.Run(name, func(test *testing.T) {
			path := filepath.Join(test.TempDir(), "metrics.db")
			prepare(test, path)

			_, entries, openError := openAt(test, path, false)

			if openError == nil {
				test.Fatal("Open accepted it")
			}
			if seriousEntries := entriesAbove(entries); len(seriousEntries) != 0 {
				test.Errorf("logged %v, want only the returned error", seriousEntries)
			}
			if names := fileNames(test, filepath.Dir(path)); !slices.Equal(names, []string{"metrics.db"}) {
				test.Errorf("files %v, want only metrics.db, with no connection left open", names)
			}
		})
	}
}

// AC-8: corruption that shows only once the store is open gives an error
// that says what to do.
func TestLaterCorruptionSaysWhatToDo(test *testing.T) {
	path := createStore(test)
	overwrite(test, path, pageOf(test, path, "samples")*4096, bytes.Repeat([]byte{0xff}, 4096))
	store, _ := mustOpenAt(test, path, false)
	defer store.mustClose(test)

	_, _, writeError := store.Write(context.Background(), testMachineID, nil)
	if writeError != nil {
		test.Fatalf("an empty batch gave %v", writeError)
	}
	_, _, writeError = store.Write(context.Background(), testMachineID, samplesOf(sampleAt("uptime_seconds", testStart, 1)))

	if !database.IsUnreadable(writeError) || !strings.Contains(writeError.Error(), "remove or rename "+path) {
		test.Errorf("Write returned %v, want the corruption and the advice to remove %s", writeError, path)
	}
	if _, inspectError := os.Stat(path); errors.Is(inspectError, fs.ErrNotExist) {
		test.Error("the store removed its file")
	}
}
