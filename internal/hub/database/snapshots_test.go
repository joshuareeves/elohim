package database

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"elohim/internal/hub/database/databasetest"
)

// Tests for spec m2/upgrade; AC numbers refer to it.

// The versions of the hub in these tests, and the schema versions that the newer two bring.
const (
	oldHub, newHub, newestHub                    = "v0.1.0-beta.1", "v0.2.0", "v0.3.0"
	firstNewSchema, secondNewSchema, thirdSchema = 99_001, 99_002, 99_003
)

// writeSnapshotDatabase writes a snapshot called name into snapshotDirectory. It has schemaVersion,
// and a hub has started last with startedSchemaVersion, or none has if that is 0.
func writeSnapshotDatabase(test *testing.T, snapshotDirectory, name string, schemaVersion, startedSchemaVersion int64) {
	test.Helper()
	path := filepath.Join(snapshotDirectory, name)
	if createDirectoryError := os.MkdirAll(snapshotDirectory, 0o700); createDirectoryError != nil {
		test.Fatal(createDirectoryError)
	}
	pool, openError := open(context.Background(), path, map[string][]string{})
	if openError != nil {
		test.Fatal(openError)
	}
	_, writeError := pool.ExecContext(context.Background(), `
		CREATE TABLE goose_db_version (version_id INTEGER);
		INSERT INTO goose_db_version VALUES (?);
		CREATE TABLE version_record (started_version TEXT, started_schema_version INTEGER, migrating_version TEXT);`, schemaVersion)
	if writeError == nil && startedSchemaVersion != 0 {
		_, writeError = pool.ExecContext(context.Background(), "INSERT INTO version_record VALUES (?, ?, NULL)", oldHub, startedSchemaVersion)
	}
	if closeError := errors.Join(writeError, pool.Close()); closeError != nil {
		test.Fatal(closeError)
	}
}

// trialHub is the main database of a hub that is updated in a test.
type trialHub struct {
	path, snapshotDirectory string
	updateCount             int
}

func newTrialHub(test *testing.T) *trialHub {
	test.Helper()
	dataDirectory := test.TempDir()
	return &trialHub{path: filepath.Join(dataDirectory, "elohim.db"), snapshotDirectory: filepath.Join(dataDirectory, "snapshots")}
}

// update migrates the database as a hub of hubVersion does, and records the start if the hub
// startsUp. It gives a new snapshot a date of its own, so that the next one can't have the same name.
func (hub *trialHub) update(test *testing.T, migrations fs.FS, hubVersion string, startsUp bool) error {
	test.Helper()
	pool, openError := Open(test.Context(), hub.path)
	if openError != nil {
		test.Fatal(openError)
	}
	updateError := MigrateMain(test.Context(), pool, migrations, hubVersion, hub.snapshotDirectory, discardLogger())
	if updateError == nil && startsUp {
		updateError = RecordStart(test.Context(), pool, hubVersion)
	}
	if closeError := pool.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	hub.updateCount++
	for _, name := range snapshotFileNames(test, hub.snapshotDirectory) {
		if strings.HasPrefix(name, "elohim-2000") || !snapshotNamePattern.MatchString(name) {
			continue
		}
		datedName := fmt.Sprintf("elohim-200001%02dT000000Z%s", hub.updateCount, name[strings.LastIndex(name, "-"):])
		if renameError := os.Rename(filepath.Join(hub.snapshotDirectory, name), filepath.Join(hub.snapshotDirectory, datedName)); renameError != nil {
			test.Fatal(renameError)
		}
	}
	return updateError
}

func (hub *trialHub) mustUpdate(test *testing.T, migrations fs.FS, hubVersion string, startsUp bool) {
	test.Helper()
	if updateError := hub.update(test, migrations, hubVersion, startsUp); updateError != nil {
		test.Fatal(updateError)
	}
}

// record returns the record in the hub's database.
func (hub *trialHub) record(test *testing.T) VersionRecord {
	test.Helper()
	record, readError := ReadVersionRecord(test.Context(), openForTest(test, hub.path))
	if readError != nil {
		test.Fatal(readError)
	}
	return record
}

// snapshotRecords returns the records in the hub's snapshots, the newest first.
func (hub *trialHub) snapshotRecords(test *testing.T) []VersionRecord {
	test.Helper()
	snapshots, readError := ReadSnapshots(test.Context(), hub.snapshotDirectory)
	if readError != nil {
		test.Fatal(readError)
	}
	records := make([]VersionRecord, 0, len(snapshots))
	for _, snapshot := range snapshots {
		if snapshot.ReadError != nil {
			test.Errorf("reading %s: %v", snapshot.Name, snapshot.ReadError)
		}
		records = append(records, snapshot.Record)
	}
	return records
}

// withFailing returns migrations with another one, to schemaVersion, that fails.
func withFailing(migrations fstest.MapFS, schemaVersion int64) fstest.MapFS {
	failingMigrations := maps.Clone(migrations)
	failingMigrations[fmt.Sprintf("%d_failing.sql", schemaVersion)] = &fstest.MapFile{Data: []byte("-- +goose Up\nCREATE TABLE goose_db_version (id INTEGER);\n")}
	return failingMigrations
}

// AC-2, and AC-3's snapshots from the middle of an update: a snapshot says which version worked with
// the database until then, and whether the database was still as that version left it. The database
// says which version has begun to change it, also after a failure. That holds however the updates
// before went.
func TestSnapshotsKnowTheVersionBeforeTheUpdate(test *testing.T) {
	currentMigrations := databasetest.NewerMainMigrations(test, MainMigrations())
	knownSchema, versionError := NewestVersion(currentMigrations)
	if versionError != nil {
		test.Fatal(versionError)
	}
	newerMigrations := databasetest.NewerMainMigrations(test, MainMigrations(), firstNewSchema, secondNewSchema)
	newestMigrations := databasetest.NewerMainMigrations(test, MainMigrations(), firstNewSchema, secondNewSchema, thirdSchema)
	halfNewerMigrations := databasetest.NewerMainMigrations(test, MainMigrations(), firstNewSchema)
	ofOldHub := VersionRecord{SchemaVersion: knownSchema, StartedVersion: oldHub, StartedSchemaVersion: knownSchema, MigratingVersion: oldHub}
	ofNewHub := VersionRecord{SchemaVersion: secondNewSchema, StartedVersion: newHub, StartedSchemaVersion: secondNewSchema, MigratingVersion: newHub}
	halfUpdatedRecord := VersionRecord{SchemaVersion: firstNewSchema, StartedVersion: oldHub, StartedSchemaVersion: knownSchema, MigratingVersion: newHub}

	for _, testCase := range []struct {
		name          string
		update        func(test *testing.T, hub *trialHub)
		wantSnapshots []VersionRecord
		wantRecord    VersionRecord
	}{
		{"updated once", func(test *testing.T, hub *trialHub) {
			hub.mustUpdate(test, newerMigrations, newHub, true)
		}, []VersionRecord{ofOldHub}, ofNewHub},
		{"started again without an update", func(test *testing.T, hub *trialHub) {
			hub.mustUpdate(test, currentMigrations, "v0.1.0-rc.1", true)
		}, []VersionRecord{}, VersionRecord{SchemaVersion: knownSchema, StartedVersion: "v0.1.0-rc.1", StartedSchemaVersion: knownSchema, MigratingVersion: oldHub}},
		{"updated twice", func(test *testing.T, hub *trialHub) {
			hub.mustUpdate(test, newerMigrations, newHub, true)
			hub.mustUpdate(test, newestMigrations, newestHub, true)
		}, []VersionRecord{ofNewHub, ofOldHub}, VersionRecord{SchemaVersion: thirdSchema, StartedVersion: newestHub, StartedSchemaVersion: thirdSchema, MigratingVersion: newestHub}},
		{"updated, but never started", func(test *testing.T, hub *trialHub) {
			hub.mustUpdate(test, newerMigrations, newHub, false)
		}, []VersionRecord{ofOldHub}, VersionRecord{SchemaVersion: secondNewSchema, StartedVersion: oldHub, StartedSchemaVersion: knownSchema, MigratingVersion: newHub}},
		{"failed at once, twice", func(test *testing.T, hub *trialHub) {
			for range 2 {
				if updateError := hub.update(test, withFailing(currentMigrations, firstNewSchema), newHub, true); updateError == nil {
					test.Fatal("the update didn't fail")
				}
			}
		}, []VersionRecord{{SchemaVersion: knownSchema, StartedVersion: oldHub, StartedSchemaVersion: knownSchema, MigratingVersion: newHub}},
			VersionRecord{SchemaVersion: knownSchema, StartedVersion: oldHub, StartedSchemaVersion: knownSchema, MigratingVersion: newHub}},
		{"failed halfway, and tried again", func(test *testing.T, hub *trialHub) {
			for range 4 {
				if updateError := hub.update(test, withFailing(halfNewerMigrations, secondNewSchema), newHub, true); updateError == nil {
					test.Fatal("the update didn't fail")
				}
			}
			hub.mustUpdate(test, newerMigrations, newHub, true)
		}, []VersionRecord{halfUpdatedRecord, ofOldHub}, ofNewHub},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			hub := newTrialHub(test)
			hub.mustUpdate(test, currentMigrations, oldHub, true)

			testCase.update(test, hub)

			if record := hub.record(test); record != testCase.wantRecord {
				test.Errorf("the database says %+v, want %+v", record, testCase.wantRecord)
			}
			records := hub.snapshotRecords(test)
			if !slices.Equal(records, testCase.wantSnapshots) {
				test.Errorf("the snapshots say %+v, want %+v", records, testCase.wantSnapshots)
			}
			for _, record := range records {
				if isHalfUpdated := record == halfUpdatedRecord; record.HasWorked() == isHalfUpdated {
					test.Errorf("%+v is a way back: %t", record, record.HasWorked())
				}
			}
		})
	}
}

// The way back for data that a newer version left: DataVersion names the version whose work it is,
// also from the middle of an update.
func TestDataVersion(test *testing.T) {
	for want, record := range map[string]VersionRecord{
		oldHub: {SchemaVersion: 23, StartedVersion: oldHub, StartedSchemaVersion: 23, MigratingVersion: newHub}, // it failed before it changed anything
		newHub: {SchemaVersion: 24, StartedVersion: oldHub, StartedSchemaVersion: 23, MigratingVersion: newHub},
		"":     {SchemaVersion: 22},
	} {
		if version := record.DataVersion(); version != want {
			test.Errorf("the data of %+v is from %q, want %q", record, version, want)
		}
	}
}

// AC-2: a database from before there was a record gets one with the first update, whose snapshot is
// no way back.
func TestUpdateFromBeforeTheRecord(test *testing.T) {
	hub := newTrialHub(test)
	hub.mustUpdate(test, databasetest.MigrationsBefore(test, MainMigrations(), "00023"), "v0.1.0-alpha.1", false)
	if record := hub.record(test); record != (VersionRecord{SchemaVersion: 22}) {
		test.Fatalf("the database says %+v before the update", record)
	}

	hub.mustUpdate(test, MainMigrations(), oldHub, false)

	if records := hub.snapshotRecords(test); len(records) != 1 || records[0] != (VersionRecord{SchemaVersion: 22}) || records[0].HasWorked() {
		test.Errorf("the snapshots say %+v, want one without a version", records)
	}
	if record := hub.record(test); record.MigratingVersion != oldHub || record.StartedVersion != "" {
		test.Errorf("the database says %+v, want that %s has changed it, and no start", record, oldHub)
	}
}

// AC-6: the refusal of a newer database has the version that wrote it.
func TestMigrateMainNamesTheVersionThatWroteTheDatabase(test *testing.T) {
	hub := newTrialHub(test)
	hub.mustUpdate(test, databasetest.NewerMainMigrations(test, MainMigrations(), firstNewSchema), newHub, true)
	recordBefore := hub.record(test)

	refusal := hub.update(test, MainMigrations(), oldHub, true)

	if newerError, isNewer := errors.AsType[*NewerSchemaError](refusal); !isNewer || newerError.MigratingVersion != newHub || newerError.SchemaVersion != firstNewSchema {
		test.Errorf("the refusal is %#v, want one that has %s", refusal, newHub)
	}
	if record := hub.record(test); record != recordBefore {
		test.Errorf("the refusal has changed the record to %+v", record)
	}
}

// AC-6 and the decision on what the hub records: an older hub reads this table in the database of a
// newer one, so no migration may change it. Don't adapt this test to a new form.
func TestTheVersionRecordKeepsItsForm(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	if migrateError := MigrateMain(test.Context(), pool, MainMigrations(), oldHub, test.TempDir(), discardLogger()); migrateError != nil {
		test.Fatal(migrateError)
	}
	var form string
	queryError := pool.QueryRowContext(test.Context(), `
		SELECT group_concat(format('%s %s %d %d', name, type, "notnull", pk), ', ' ORDER BY cid) FROM pragma_table_info('version_record')`).Scan(&form)
	const want = "id INTEGER 0 1, started_version TEXT 0 0, started_schema_version INTEGER 0 0, migrating_version TEXT 0 0"
	if queryError != nil || form != want {
		test.Errorf("the table has the columns %s (%v), want still %s", form, queryError, want)
	}
	for _, version := range []string{oldHub, newHub} {
		if recordError := RecordStart(test.Context(), pool, version); recordError != nil {
			test.Fatal(recordError)
		}
	}
	var rowCount int
	if countError := pool.QueryRowContext(test.Context(), "SELECT COUNT(*) FROM version_record").Scan(&rowCount); countError != nil || rowCount != 1 {
		test.Errorf("two starts have left %d rows (%v), want 1", rowCount, countError)
	}
}

// Decision "Three entries are kept": the newest snapshot of each of the last three schemas that a hub
// has worked with. Of those from the middle of an update, only the newest is kept, and it doesn't
// count. A file that can't be read stays, and so do those of others. The one that was just taken always
// stays, also if the clock is behind, or was ahead when the others were taken.
func TestPruneSnapshots(test *testing.T) {
	type snapshotFile struct {
		name string
		// startedSchemaVersion is -1 for a file that is no database.
		schemaVersion, startedSchemaVersion int64
	}
	for _, testCase := range []struct {
		name string
		// kept begins with the snapshot that was just taken.
		kept, deleted []snapshotFile
	}{
		{"many updates",
			[]snapshotFile{{"elohim-20260501T000000Z-v11.db", 11, 11}, {"elohim-20260401T000000Z-v10.db", 10, 10}, {"elohim-20260301T000000Z-v9.db", 9, 9}},
			[]snapshotFile{{"elohim-20260101T000000Z-v7.db", 7, 7}, {"elohim-20260201T000000Z-v8.db", 8, 8}}},
		{"an older version again",
			[]snapshotFile{{"elohim-20260501T000000Z-v7.db", 7, 7}, {"elohim-20260401T000000Z-v10.db", 10, 10}, {"elohim-20260301T000000Z-v9.db", 9, 9}},
			[]snapshotFile{{"elohim-20260101T000000Z-v7.db", 7, 7}, {"elohim-20260201T000000Z-v8.db", 8, 8}}},
		{"updates that failed at different places",
			[]snapshotFile{{"elohim-20260304T000000Z-v11.db", 11, 7}, {"elohim-20260101T000000Z-v5.db", 5, 5}, {"elohim-20260201T000000Z-v6.db", 6, 6}, {"elohim-20260301T000000Z-v7.db", 7, 7}},
			[]snapshotFile{{"elohim-20260301T000001Z-v8.db", 8, 7}, {"elohim-20260302T000000Z-v9.db", 9, 7}, {"elohim-20260303T000000Z-v10.db", 10, 7}}},
		{"an update that changed nothing before it failed, and before that one from before the record",
			[]snapshotFile{{"elohim-20260401T000200Z-v7.db", 7, 7}, {"elohim-20260101T000000Z-v5.db", 5, 0}},
			[]snapshotFile{{"elohim-20251201T000000Z-v4.db", 4, 0}, {"elohim-20260401T000000Z-v7.db", 7, 7}, {"elohim-20260401T000100Z-v7.db", 7, 7}}},
		{"files that can't be read, and those of others",
			[]snapshotFile{{"elohim-20260101T000000Z-v5.db", 0, -1}, {"elohim-20260102T000000Z-v5.db", 0, -1}, {"notes.txt", 0, -1}, {"elohim-manual-copy.db", 5, 5}, {"elohim-20260101T000000Z-v5.db.bak", 5, 5}}, nil},
		{"a clock that is behind, and others of the same schema",
			[]snapshotFile{{"elohim-20260101T000000Z-v7.db", 7, 7}, {"elohim-20260301T000000Z-v6.db", 6, 6}},
			[]snapshotFile{{"elohim-20260401T000000Z-v7.db", 7, 7}, {"elohim-20251201T000000Z-v7.db", 7, 7}}},
		{"a clock that is behind, and three others",
			[]snapshotFile{{"elohim-20260101T000000Z-v10.db", 10, 10}, {"elohim-20260601T000000Z-v9.db", 9, 9}, {"elohim-20260501T000000Z-v8.db", 8, 8}},
			[]snapshotFile{{"elohim-20260701T000000Z-v7.db", 7, 7}}},
		{"a clock that is behind, and three others of newer schemas",
			[]snapshotFile{{"elohim-20260101T000000Z-v6.db", 6, 6}, {"elohim-20260601T000000Z-v9.db", 9, 9}, {"elohim-20260501T000000Z-v8.db", 8, 8}},
			[]snapshotFile{{"elohim-20260701T000000Z-v7.db", 7, 7}}},
		{"a clock that is behind in the middle of an update",
			[]snapshotFile{{"elohim-20260101T000000Z-v8.db", 8, 7}, {"elohim-20260301T000000Z-v7.db", 7, 7}},
			[]snapshotFile{{"elohim-20260401T000000Z-v8.db", 8, 7}, {"elohim-20260402T000000Z-v9.db", 9, 7}}},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			snapshotDirectory := test.TempDir()
			for _, file := range slices.Concat(testCase.kept, testCase.deleted) {
				if file.startedSchemaVersion >= 0 {
					writeSnapshotDatabase(test, snapshotDirectory, file.name, file.schemaVersion, file.startedSchemaVersion)
				} else if writeError := os.WriteFile(filepath.Join(snapshotDirectory, file.name), []byte("no database"), 0o600); writeError != nil {
					test.Fatal(writeError)
				}
			}

			if pruneError := pruneSnapshots(test.Context(), snapshotDirectory, testCase.kept[0].name); pruneError != nil {
				test.Fatal(pruneError)
			}

			wantNames := make([]string, 0, len(testCase.kept))
			for _, file := range testCase.kept {
				wantNames = append(wantNames, file.name)
			}
			slices.Sort(wantNames)
			if remainingNames := snapshotFileNames(test, snapshotDirectory); !slices.Equal(remainingNames, wantNames) {
				test.Errorf("kept %v, want %v", remainingNames, wantNames)
			}
		})
	}
}

// AC-4: without the snapshot that was just taken there is no way back, so nothing is deleted, and the
// error ends the update.
func TestPruneSnapshotsNeedsTheNewOne(test *testing.T) {
	snapshotDirectory := test.TempDir()
	names := []string{"elohim-20260101T000000Z-v7.db", "elohim-20260201T000000Z-v7.db"}
	for _, name := range names {
		writeSnapshotDatabase(test, snapshotDirectory, name, 7, 7)
	}

	pruneError := pruneSnapshots(test.Context(), snapshotDirectory, "elohim-20260301T000000Z-v7.db")

	if remainingNames := snapshotFileNames(test, snapshotDirectory); !errors.Is(pruneError, fs.ErrNotExist) || !slices.Equal(remainingNames, names) {
		test.Errorf("the error is %v, and %v is left, want that the new one is missing, and nothing deleted", pruneError, remainingNames)
	}
}

// folderContent returns the content of each file in a folder by its name.
func folderContent(test *testing.T, folder string) map[string]string {
	test.Helper()
	contents := map[string]string{}
	for _, name := range snapshotFileNames(test, folder) {
		content, readError := os.ReadFile(filepath.Clean(filepath.Join(folder, name)))
		if readError != nil {
			test.Fatal(readError)
		}
		contents[name] = string(content)
	}
	return contents
}

// AC-3: the snapshots are read with the newest first: the one with the highest schema, whatever the clock
// said, and of the same schema the one with the latest time. One that is damaged comes last, with the
// reason, which names no path. Reading them changes nothing in the folder, and leaves nothing there.
func TestReadSnapshots(test *testing.T) {
	snapshotDirectory := filepath.Join(test.TempDir(), "snapshots")
	if snapshots, readError := ReadSnapshots(test.Context(), snapshotDirectory); readError != nil || len(snapshots) != 0 {
		test.Errorf("without a folder, there are %v (%v)", snapshots, readError)
	}
	writeSnapshotDatabase(test, snapshotDirectory, "elohim-20260601T101112Z-v5.db", 5, 5)
	writeSnapshotDatabase(test, snapshotDirectory, "elohim-20260301T000000Z-v7.db", 7, 6)
	writeSnapshotDatabase(test, snapshotDirectory, "elohim-20260201T000000Z-v7.db", 7, 7)
	writeSnapshotDatabase(test, snapshotDirectory, "elohim-20260401T000000Z-v8.db.partial", 8, 8)
	writeSnapshotDatabase(test, snapshotDirectory, "elohim-20260231T000000Z-v8.db", 8, 8) // no such day
	if writeError := os.WriteFile(filepath.Join(snapshotDirectory, "elohim-20260701T000000Z-v6.db"), []byte("damaged"), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	contentBefore := folderContent(test, snapshotDirectory)

	snapshots, readError := ReadSnapshots(test.Context(), snapshotDirectory)

	if readError != nil || len(snapshots) != 4 {
		test.Fatalf("%v (%v), want 4 snapshots", snapshots, readError)
	}
	newestSnapshot, secondSnapshot, oldestSnapshot, damagedSnapshot := snapshots[0], snapshots[1], snapshots[2], snapshots[3]
	if secondSnapshot.Name != "elohim-20260201T000000Z-v7.db" {
		test.Errorf("the second is %+v, want the other one of the same schema", secondSnapshot)
	}
	if newestSnapshot.Name != "elohim-20260301T000000Z-v7.db" || newestSnapshot.Record.HasWorked() || newestSnapshot.ReadError != nil {
		test.Errorf("the newest is %+v", newestSnapshot)
	}
	if !IsUnreadable(damagedSnapshot.ReadError) || strings.Contains(damagedSnapshot.ReadError.Error(), snapshotDirectory) {
		test.Errorf("the damaged one has the error %v, want SQLite's without the path", damagedSnapshot.ReadError)
	}
	wantOldest := Snapshot{
		Name: "elohim-20260601T101112Z-v5.db", TakenAt: time.Date(2026, time.June, 1, 10, 11, 12, 0, time.UTC),
		Size: int64(len(contentBefore["elohim-20260601T101112Z-v5.db"])), Record: VersionRecord{SchemaVersion: 5, StartedVersion: oldHub, StartedSchemaVersion: 5},
	}
	if oldestSnapshot != wantOldest {
		test.Errorf("the oldest is %+v, want %+v", oldestSnapshot, wantOldest)
	}
	if contentAfter := folderContent(test, snapshotDirectory); !maps.Equal(contentAfter, contentBefore) {
		test.Errorf("the folder has %d files, or other content than before", len(contentAfter))
	}
	cancelledContext, cancel := context.WithCancel(test.Context())
	cancel()
	if _, cancelledError := ReadSnapshots(cancelledContext, snapshotDirectory); !errors.Is(cancelledError, context.Canceled) {
		test.Errorf("with a cancelled context, the error is %v, want that and no damaged snapshots", cancelledError)
	}
}

// AC-4: an interruption while a snapshot is written leaves nothing that looks like one. The next
// snapshot deletes what is left, and nothing else.
func TestAnInterruptedSnapshotIsNone(test *testing.T) {
	hub := newTrialHub(test)
	hub.mustUpdate(test, MainMigrations(), oldHub, true)
	const partialName = "elohim-20000101T000000Z-v5.db.partial"
	for _, name := range []string{partialName, partialName + "-journal", "notes.partial"} {
		if createError := errors.Join(os.MkdirAll(hub.snapshotDirectory, 0o700), os.WriteFile(filepath.Join(hub.snapshotDirectory, name), nil, 0o600)); createError != nil {
			test.Fatal(createError)
		}
	}
	if records := hub.snapshotRecords(test); len(records) != 0 {
		test.Errorf("the rest of a snapshot is taken for one: %+v", records)
	}

	hub.mustUpdate(test, databasetest.NewerMainMigrations(test, MainMigrations(), firstNewSchema), newHub, true)

	names := snapshotFileNames(test, hub.snapshotDirectory)
	if len(names) != 2 || names[1] != "notes.partial" || !snapshotNamePattern.MatchString(names[0]) {
		test.Errorf("the folder has %v, want the new snapshot and the file of somebody else", names)
	}
	details, inspectError := os.Stat(filepath.Join(hub.snapshotDirectory, names[0]))
	if inspectError != nil || details.Mode().Perm() != 0o600 {
		test.Errorf("the snapshot has the mode %v (%v), want one for its owner only", details.Mode(), inspectError)
	}
}

// AC-4: a snapshot has its name only once it's complete: until then, it's written under another, which a
// folder takes up here. The update fails then, before it has changed anything.
func TestASnapshotIsWrittenUnderAnotherNameFirst(test *testing.T) {
	hub := newTrialHub(test)
	hub.mustUpdate(test, MainMigrations(), oldHub, true)
	synctest.Test(test, func(test *testing.T) { // whose clock stands still, so that the name is known
		newestVersion, versionError := NewestVersion(MainMigrations())
		if versionError != nil {
			test.Fatal(versionError)
		}
		partialName := fmt.Sprintf("elohim-%s-v%d.db.partial", time.Now().UTC().Format(snapshotTimeLayout), newestVersion)
		if createError := os.MkdirAll(filepath.Join(hub.snapshotDirectory, partialName), 0o700); createError != nil {
			test.Fatal(createError)
		}

		updateError := hub.update(test, databasetest.NewerMainMigrations(test, MainMigrations(), firstNewSchema), newHub, true)

		if names := snapshotFileNames(test, hub.snapshotDirectory); updateError == nil || !slices.Equal(names, []string{partialName}) {
			test.Errorf("the update gives %v, and the folder has %v, want an error and nothing new", updateError, names)
		}
	})
}

// AC-4: what a hub that was killed has only written to its WAL is read from there, and neither the
// database nor the WAL changes.
func TestOpenForReadingLeavesAKilledHubsDatabase(test *testing.T) {
	runningDirectory, killedDirectory := test.TempDir(), test.TempDir()
	runningDatabase := openForTest(test, filepath.Join(runningDirectory, "elohim.db"))
	if _, writeError := runningDatabase.ExecContext(test.Context(), "CREATE TABLE words (word TEXT); INSERT INTO words VALUES ('new')"); writeError != nil {
		test.Fatal(writeError)
	}
	contentBefore := folderContent(test, runningDirectory)
	for name, content := range contentBefore {
		if writeError := os.WriteFile(filepath.Join(killedDirectory, name), []byte(content), 0o600); writeError != nil {
			test.Fatal(writeError)
		}
	}
	pool, openError := OpenForReading(test.Context(), filepath.Join(killedDirectory, "elohim.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	var word string
	queryError := pool.QueryRowContext(test.Context(), "SELECT word FROM words").Scan(&word)
	_, writeError := pool.ExecContext(test.Context(), "DELETE FROM words")
	if closeError := pool.Close(); closeError != nil || queryError != nil || word != "new" || writeError == nil {
		test.Errorf("read %q (%v), closed with %v, and writing gives %v, want an error", word, queryError, closeError, writeError)
	}
	contentAfter := folderContent(test, killedDirectory)
	for _, name := range []string{"elohim.db", "elohim.db-wal"} {
		if contentBefore[name] == "" || contentAfter[name] != contentBefore[name] {
			test.Errorf("%s has changed, or there was none", name)
		}
	}
}

func TestIsFull(test *testing.T) {
	pool := openForTest(test, filepath.Join(test.TempDir(), "elohim.db"))
	pool.SetMaxOpenConns(1) // the limit is the connection's
	_, fullError := pool.ExecContext(test.Context(), "PRAGMA max_page_count = 2; CREATE TABLE words (word TEXT); CREATE TABLE more_words (word TEXT)")
	if !IsFull(fullError) || IsFull(errors.New("something else")) {
		test.Errorf("a full database gives %v, want it told from other errors", fullError)
	}
}
