package hub

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/database/databasetest"
	"elohim/internal/hub/restore"
)

// Tests for spec m2/upgrade, ACs 2 to 6, with the hub itself as the older version; AC numbers refer
// to it. Tests of this package run as version "dev". internal/hub/restore and internal/hub/database
// have the tests of the single parts, and cmd/elohim-hub those of what the command prints.

// firstNewerSchema and secondNewerSchema are the schema versions of made-up newer hubs.
const firstNewerSchema, secondNewerSchema = 90_001, 90_002

// newerMigrations returns the main migrations of a made-up newer hub.
func newerMigrations(test *testing.T, schemaVersions ...int64) fstest.MapFS {
	test.Helper()
	return databasetest.NewerMainMigrations(test, database.MainMigrations(), schemaVersions...)
}

// failingMigrations returns the main migrations of a made-up newer hub whose last one fails, after those
// to schemaVersions.
func failingMigrations(test *testing.T, schemaVersions ...int64) fstest.MapFS {
	test.Helper()
	migrations := newerMigrations(test, schemaVersions...)
	migrations[fmt.Sprintf("%d_failing.sql", secondNewerSchema)] = &fstest.MapFile{Data: []byte("-- +goose Up\nINSERT INTO nothing VALUES (1);\n")}
	return migrations
}

// startVersion does what a start of the hub does with its data, as a hub of hubVersion with these main
// migrations. In place of what the hub does while it runs, it stores mark in the main database.
func startVersion(test *testing.T, config Config, hubVersion string, migrations fs.FS, mark int) (startError error) {
	test.Helper()
	startContext, logger := context.Background(), slog.New(slog.DiscardHandler)
	data, openError := restore.Open(startContext, restore.Config{DataDirectory: config.DataDirectory, MasterKeyFile: config.MasterKeyFile, HubVersion: hubVersion, Now: time.Now})
	if openError != nil {
		return openError
	}
	defer func() { startError = errors.Join(startError, data.Close()) }()
	if finishError := finishRestore(startContext, data, logger); finishError != nil {
		return finishError
	}
	mainDatabase, openError := database.Open(startContext, mainDatabasePath(config.DataDirectory))
	if openError != nil {
		return openError
	}
	defer func() { startError = errors.Join(startError, mainDatabase.Close()) }()
	auditDatabase, openError := database.Open(startContext, auditDatabasePath(config.DataDirectory))
	if openError != nil {
		return openError
	}
	defer func() { startError = errors.Join(startError, auditDatabase.Close()) }()
	if migrateError := database.MigrateMain(startContext, mainDatabase, migrations, hubVersion, snapshotDirectory(config.DataDirectory), logger); migrateError != nil {
		return migrateError
	}
	if _, restoreError := completeRestore(startContext, data, mainDatabase, audit.New(auditDatabase), logger); restoreError != nil {
		return restoreError
	}
	if recordError := database.RecordStart(startContext, mainDatabase, hubVersion); recordError != nil {
		return recordError
	}
	_, tableError := mainDatabase.ExecContext(startContext, "CREATE TABLE IF NOT EXISTS test_marks (mark INTEGER)")
	_, markError := mainDatabase.ExecContext(startContext, "INSERT INTO test_marks VALUES (?)", mark)
	return errors.Join(tableError, markError, data.Confirm())
}

// storedMark returns the newest mark in the hub's main database.
func storedMark(test *testing.T, config Config) int64 {
	test.Helper()
	return queryNumber(test, mainDatabasePath(config.DataDirectory), "SELECT mark FROM test_marks ORDER BY rowid DESC LIMIT 1")
}

// usableSnapshots returns the names of the snapshots that this version of the hub can go back to.
func usableSnapshots(test *testing.T, config Config) []string {
	test.Helper()
	snapshots, findError := restore.FindUpdateSnapshots(context.Background(), config.DataDirectory)
	if findError != nil || len(snapshots.Unreadable) != 0 {
		test.Fatalf("found %+v (%v)", snapshots, findError)
	}
	names := make([]string, 0, len(snapshots.Usable))
	for _, snapshot := range snapshots.Usable {
		names = append(names, snapshot.Name)
	}
	return names
}

// restoreNamed is the command "restore" with name, for a hub whose key nobody has to type.
func restoreNamed(test *testing.T, config Config, name string) RestoredData {
	test.Helper()
	restored, restoreError := RestoreData(context.Background(), RestoreConfig{Hub: config, Name: name}, &testConsole{}, slog.New(slog.DiscardHandler))
	if restoreError != nil {
		test.Fatalf("restoring %s: %v", name, restoreError)
	}
	return restored
}

// contentIn returns the hash of every file in folder by its path, and "" for each folder.
func contentIn(test *testing.T, folder string) map[string]string {
	test.Helper()
	hashByPath := map[string]string{}
	files := os.DirFS(folder)
	walkError := fs.WalkDir(files, ".", func(path string, entry fs.DirEntry, entryError error) error {
		if entryError != nil || entry.IsDir() {
			hashByPath[path] = ""
			return entryError
		}
		content, readError := fs.ReadFile(files, path)
		hashByPath[path] = fmt.Sprintf("%x", sha256.Sum256(content))
		return readError
	})
	if walkError != nil {
		test.Fatal(walkError)
	}
	return hashByPath
}

// checkFolderUnchanged fails the test unless folder has what contentIn returned before.
func checkFolderUnchanged(test *testing.T, folder string, before map[string]string) {
	test.Helper()
	if after := contentIn(test, folder); !maps.Equal(after, before) {
		test.Errorf("something has changed: %s has\n%v\nwant\n%v", folder, after, before)
	}
}

// AC-2, AC-4, AC-5, AC-6: a hub is updated, and the older version is started again. It refuses, names
// the version and the command, and changes nothing. The command brings back the main database from
// before the update, and the audit log and the history keep everything. Nothing that let somebody in
// at the time of the snapshot does so again, which the audit log and the Hosts page say. The newer
// version starts with the replaced data afterwards.
func TestGoingBackAfterAnUpdate(test *testing.T) {
	config := backupConfig(test)
	databasePath, metricsPath := mainDatabasePath(config.DataDirectory), metricsDatabasePath(config.DataDirectory)
	hub := startHubWithConfig(test, config)
	_, unusedPort := listenLoopback(test)
	registerMachine(test, hub.address, unusedPort)
	if stopError := hub.stop(); stopError != nil {
		test.Fatal(stopError)
	}
	if startCount := queryNumber(test, databasePath, "SELECT count(*) FROM version_record WHERE started_version = 'dev' AND started_schema_version = (SELECT max(version_id) FROM goose_db_version)"); startCount != 1 {
		test.Fatal("the hub's start isn't recorded in its main database")
	}
	executeOn(test, databasePath, addUnfinishedSignIn)
	executeOn(test, databasePath, "UPDATE users SET temporary_password_at = unixepoch() * 1000")
	userCount := queryNumber(test, databasePath, countUsers)
	storeSampleAt(test, metricsPath, time.Now().Add(-time.Hour))

	if updateError := startVersion(test, config, "v0.9.0", newerMigrations(test, firstNewerSchema), 1); updateError != nil {
		test.Fatal(updateError)
	}
	executeOn(test, databasePath, "UPDATE users SET username = 'since-the-update'")
	storeSampleAt(test, metricsPath, time.Now())
	executeOn(test, auditDatabasePath(config.DataDirectory), "INSERT INTO audit_entries (occurred_at, actor_type, action, result) VALUES ('2026-12-28T00:00:00.000000000Z', 'system', 'test.since_the_update', 'success')")
	const countAuditRecords, countSamples = "SELECT count(*) FROM audit_entries", "SELECT count(*) FROM samples"
	auditCount, sampleCount := queryNumber(test, auditDatabasePath(config.DataDirectory), countAuditRecords), queryNumber(test, metricsPath, countSamples)
	before := contentIn(test, config.DataDirectory)

	refusal, _ := refusedStart(test, config)

	names := usableSnapshots(test, config)
	if len(names) != 1 || !strings.HasSuffix(names[0], "-dev") {
		test.Fatalf("there are the snapshots %v, want one from dev", names)
	}
	newestSchema, versionError := database.NewestVersion(database.MainMigrations())
	if versionError != nil {
		test.Fatal(versionError)
	}
	wantRefusal := fmt.Sprintf("the main database has schema version %d, newer than this hub's newest migration %d, because version v0.9.0 of the hub has changed it. This version has changed nothing. "+
		"To go on with the data as it is, start version v0.9.0 again. To go back to the data from before the update from dev, stop the hub and run this command with the hub's settings; "+
		"without the name, it lists everything that can be restored: elohim-hub restore %s", firstNewerSchema, newestSchema, names[0])
	if refusal != wantRefusal {
		test.Errorf("the hub refuses with\n%s\nwant\n%s", refusal, wantRefusal)
	}
	checkFolderUnchanged(test, config.DataDirectory, before)

	restored := restoreNamed(test, config, names[0])
	if restored.Content.HubVersion != "dev" || restored.ReplacedData == nil || restored.ReplacedData.HubVersion != "v0.9.0" {
		test.Errorf("the command says that it has restored %+v, and replaced %+v", restored.Content, restored.ReplacedData)
	}
	if sessionCount := queryNumber(test, databasePath, countSessions); sessionCount == 0 {
		test.Error("the snapshot has no session to end")
	}
	startAndStop(test, config.DataDirectory)

	for query, want := range map[string]int64{
		countUsers: userCount, countSessions: 0, countUnfinishedSignIns: 0,
		"SELECT count(*) FROM users WHERE temporary_password_at != 0":    0,
		"SELECT count(*) FROM users WHERE username = 'since-the-update'": 0,
		"SELECT count(*) FROM last_restore":                              1,
	} {
		if count := queryNumber(test, databasePath, query); count != want {
			test.Errorf("%s gives %d after going back, want %d", query, count, want)
		}
	}
	entries := restoredEntries(test, config.DataDirectory)
	if len(entries) != 1 || entries[0].TargetName != names[0] || entries[0].ActorType != audit.ActorSystem || entries[0].Details["hubVersion"] != "dev" {
		test.Errorf("the audit log has %+v about restores, want one of %s by the system", entries, names[0])
	}
	if count := queryNumber(test, auditDatabasePath(config.DataDirectory), countAuditRecords); count <= auditCount {
		test.Errorf("the audit log has %d entries, want more than the %d from before", count, auditCount)
	}
	if count := queryNumber(test, metricsPath, countSamples); count != sampleCount {
		test.Errorf("the history has %d samples, want the %d from before", count, sampleCount)
	}
	hub = startHubWithConfig(test, config)
	_, notice := get(test, fmt.Sprintf("https://%s/api/v1/restore-notice", hub.address))
	_, listed := get(test, fmt.Sprintf("https://%s/api/v1/machines", hub.address))
	if !strings.Contains(notice, `"restored":{"dataFrom":`) || strings.Count(listed, `"state":"tokenExpired"`) != 1 {
		test.Errorf("the notice is %s, and the hosts are %s; want one, and a host with an expired token", notice, listed)
	}
	if stopError := hub.stop(); stopError != nil {
		test.Error(stopError)
	}

	restoreNamed(test, config, restore.ReplacedDataName)
	if updateError := startVersion(test, config, "v0.9.0", newerMigrations(test, firstNewerSchema), 2); updateError != nil {
		test.Fatalf("the newer version doesn't start with the replaced data: %v", updateError)
	}
	if count := queryNumber(test, databasePath, "SELECT count(*) FROM users WHERE username = 'since-the-update'"); count != 1 {
		test.Error("the replaced data lacks what was changed since the update")
	}
}

// AC-2, decision "The record": a start that can't record its version fails, and stops listening.
// Otherwise the next update would take a snapshot that is no way back.
func TestRunFailsWithoutTheVersionRecord(test *testing.T) {
	config := backupConfig(test)
	startOnce(test, config)
	executeOn(test, mainDatabasePath(config.DataDirectory), "CREATE TRIGGER fail_record BEFORE UPDATE ON version_record BEGIN SELECT RAISE(ABORT, 'a full disk'); END")
	firstListener, firstListenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if firstListenError != nil {
		test.Fatal(firstListenError)
	}
	config.ListenAddress = firstListener.Addr().String()
	if closeError := firstListener.Close(); closeError != nil {
		test.Fatal(closeError)
	}

	refusal, _ := refusedStart(test, config)

	checkContains(test, refusal, "storing which version works with the main database", "a full disk")
	secondListener, secondListenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", config.ListenAddress)
	if secondListenError != nil {
		test.Fatalf("the hub still listens: %v", secondListenError)
	}
	if closeError := secondListener.Close(); closeError != nil {
		test.Error(closeError)
	}
	// It is only the start that has worked which counts.
	executeOn(test, mainDatabasePath(config.DataDirectory), "DROP TRIGGER fail_record")
	executeOn(test, mainDatabasePath(config.DataDirectory), "UPDATE version_record SET started_version = 'v0.0.1'")
	config.ListenAddress = "nowhere:none"
	refusedStart(test, config)
	if count := queryNumber(test, mainDatabasePath(config.DataDirectory), "SELECT count(*) FROM version_record WHERE started_version = 'v0.0.1'"); count != 1 {
		test.Error("a start that can't listen is recorded as one that has worked")
	}
}

// onlySnapshot returns the path of the one snapshot of the hub with config.
func onlySnapshot(test *testing.T, config Config) string {
	test.Helper()
	folder := snapshotDirectory(config.DataDirectory)
	names := folderNames(test, folder)
	if len(names) != 1 {
		test.Fatalf("there are the snapshots %v, want one", names)
	}
	return filepath.Join(folder, names[0])
}

// addOlderSnapshot gives the hub with config, which has one snapshot, another from before an earlier
// update, during which the clock was far ahead.
func addOlderSnapshot(test *testing.T, config Config) {
	test.Helper()
	snapshotPath := onlySnapshot(test, config)
	copyFolder := test.TempDir()
	if copyError := os.CopyFS(copyFolder, os.DirFS(filepath.Dir(snapshotPath))); copyError != nil {
		test.Fatal(copyError)
	}
	copyPath := filepath.Join(copyFolder, filepath.Base(snapshotPath))
	executeOn(test, copyPath, "DELETE FROM goose_db_version WHERE version_id = (SELECT max(version_id) FROM goose_db_version)")
	executeOn(test, copyPath, "UPDATE version_record SET started_schema_version = (SELECT max(version_id) FROM goose_db_version)")
	if moveError := os.Rename(copyPath, filepath.Join(filepath.Dir(snapshotPath), "elohim-29990101T000000Z-v1.db")); moveError != nil {
		test.Fatal(moveError)
	}
	if names := usableSnapshots(test, config); len(names) != 2 {
		test.Fatalf("the hub can go back to %v, want two", names)
	}
}

// AC-4, AC-6: the clock was ahead during an update that failed at once, and is right again now, so it's
// behind that snapshot. The next update keeps its own snapshot all the same, and the way back leads to
// that one, with what has changed between the two.
func TestAnUpdateWithAClockThatWasSetBack(test *testing.T) {
	config := backupConfig(test)
	startOnce(test, config)
	if updateError := startVersion(test, config, "v0.9.0", failingMigrations(test), 1); updateError == nil {
		test.Fatal("the update works")
	}
	snapshotPath := onlySnapshot(test, config)
	_, schemaVersion, _ := strings.Cut(filepath.Base(snapshotPath), "-v")
	if renameError := os.Rename(snapshotPath, filepath.Join(filepath.Dir(snapshotPath), "elohim-29990101T000000Z-v"+schemaVersion)); renameError != nil {
		test.Fatal(renameError)
	}
	if startError := startVersion(test, config, "dev", database.MainMigrations(), 2); startError != nil {
		test.Fatal(startError)
	}
	if updateError := startVersion(test, config, "v0.9.0", newerMigrations(test, firstNewerSchema), 3); updateError != nil {
		test.Fatal(updateError)
	}

	refusal, _ := refusedStart(test, config)
	_, name, _ := strings.Cut(refusal, ": elohim-hub restore ")
	restoreNamed(test, config, name)

	if mark := storedMark(test, config); mark != 2 {
		test.Errorf("after going back to %s the hub has the data of step %d, want that of step 2, from right before the update", name, mark)
	}
}

// AC-6: what the refusal says, which names the newest of two snapshots: in the container, without
// a snapshot to go back to, without the version that has changed the database, and if the folder of the
// snapshots can't be read. A stored version without the form of one isn't repeated.
func TestARefusedUpdateNamesTheWayBack(test *testing.T) {
	startedConfig := backupConfig(test)
	startOnce(test, startedConfig)
	if updateError := startVersion(test, startedConfig, "v0.9.0", newerMigrations(test, firstNewerSchema), 1); updateError != nil {
		test.Fatal(updateError)
	}
	snapshotName := usableSnapshots(test, startedConfig)[0]
	addOlderSnapshot(test, startedConfig)
	removeSnapshots := func(test *testing.T, config Config) {
		test.Helper()
		if removeError := os.RemoveAll(snapshotDirectory(config.DataDirectory)); removeError != nil {
			test.Fatal(removeError)
		}
	}
	setMigratingVersion := func(value string) func(test *testing.T, config Config) {
		return func(test *testing.T, config Config) {
			test.Helper()
			executeOn(test, mainDatabasePath(config.DataDirectory), fmt.Sprintf("UPDATE version_record SET migrating_version = %s", value))
		}
	}
	for _, testCase := range []struct {
		name        string
		inContainer bool
		prepare     func(test *testing.T, config Config)
		want        string
	}{
		{"in the container", true, nil, ", because version v0.9.0 of the hub has changed it. This version has changed nothing. To go on with the data as it is, start version v0.9.0 again. " +
			"To go back to the data from before the update from dev, stop the hub and run this command; without the name, it lists everything that can be restored: docker compose run --rm elohim-hub restore " + snapshotName},
		{"no snapshot", true, removeSnapshots, ", because version v0.9.0 of the hub has changed it. This version has changed nothing. " +
			"There is no data from before the update that it could go back to, so start version v0.9.0 again"},
		{"an unknown version", false, setMigratingVersion("NULL"), ", because a newer version of the hub has changed it. This version has changed nothing. To go on with the data as it is, start a newer version again. " +
			"To go back to the data from before the update from dev, stop the hub and run this command with the hub's settings; without the name, it lists everything that can be restored: elohim-hub restore " + snapshotName},
		{"no version at all", false, setMigratingVersion("'../SECRET'"), ", because a newer version of the hub has changed it. This version has changed nothing. To go on with the data as it is, start a newer version again. " +
			"To go back to the data from before the update from dev, stop the hub and run this command with the hub's settings; without the name, it lists everything that can be restored: elohim-hub restore " + snapshotName},
		{"an unreadable folder", false, func(test *testing.T, config Config) {
			test.Helper()
			removeSnapshots(test, config)
			if writeError := os.WriteFile(snapshotDirectory(config.DataDirectory), nil, 0o600); writeError != nil {
				test.Fatal(writeError)
			}
		}, ", because version v0.9.0 of the hub has changed it. This version has changed nothing. To go on, start version v0.9.0 again. " +
			"Whether there is data from before the update isn't known: looking for snapshots of the main database: not a directory"},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			dataDirectory, keyFolder := containerFolders(test)
			if copyError := os.CopyFS(dataDirectory, os.DirFS(startedConfig.DataDirectory)); copyError != nil {
				test.Fatal(copyError)
			}
			keyFile := filepath.Join(keyFolder, "master.key")
			if moveError := errors.Join(os.Rename(filepath.Join(dataDirectory, "master.key"), keyFile), os.Chmod(keyFile, 0o600)); moveError != nil {
				test.Fatal(moveError)
			}
			config := containerConfig(test, dataDirectory, keyFile, mountLine(dataVolumeRoot, dataDirectory), mountLine(keyVolumeRoot, keyFolder))
			config.InContainer = testCase.inContainer
			if testCase.prepare != nil {
				testCase.prepare(test, config)
			}
			before := contentIn(test, dataDirectory)

			refusal, _ := refusedStart(test, config)

			if !strings.HasSuffix(refusal, testCase.want) {
				test.Errorf("the hub refuses with\n%s\nwant at its end\n%s", refusal, testCase.want)
			}
			checkFolderUnchanged(test, dataDirectory, before)
		})
	}
}

// dateNewSnapshots gives the snapshots of the hub with config that were taken since the last call a date
// of their own, that of day: otherwise two that are taken within a second have the same name.
func dateNewSnapshots(test *testing.T, config Config, day int) {
	test.Helper()
	folder := snapshotDirectory(config.DataDirectory)
	for _, name := range folderNames(test, folder) {
		if strings.HasPrefix(name, "elohim-2000") {
			continue
		}
		datedName := fmt.Sprintf("elohim-200001%02dT000000Z%s", day, name[strings.LastIndex(name, "-"):])
		if renameError := os.Rename(filepath.Join(folder, name), filepath.Join(folder, datedName)); renameError != nil {
			test.Fatal(renameError)
		}
	}
}

// AC-2 to AC-6: updates, failed updates, going back, and restores of a backup and of the replaced data,
// in the rows that a user can bring about. The older version goes on with the data that is wanted, and
// whenever it refuses to start, the command that it names helps.
func TestUpdatesAndRestoresInARow(test *testing.T) {
	const (
		start      = "start"        // the older version
		update     = "update"       // a newer one
		nextUpdate = "next update"  // a still newer one
		failUpdate = "fail update"  // that one, but its last migration fails
		failAtOnce = "fail at once" // that one, but its first migration fails
		goBack     = "go back"      // the command, with the name that the refusal has
		repeat     = "repeat"       // the command, with that name again, which is unknown since an update has begun
		backup     = "backup"       // the command, with a backup of the data from step 0
		replaced   = "replaced"     // the command, with the replaced data
		interrupt  = "interrupt"    // the command before, in its last step
	)
	for _, testCase := range []struct {
		// steps come after step 0, a start of the older version.
		steps []string
		// wantMark is the step whose data the hub has in the end.
		wantMark int64
		// wantSnapshotCount is how many snapshots the older version can go back to then.
		wantSnapshotCount int
	}{
		{[]string{update, goBack}, 0, 0},
		{[]string{update, nextUpdate, goBack}, 0, 0},
		{[]string{failUpdate, goBack}, 0, 0},
		{[]string{failUpdate, failUpdate, goBack}, 0, 0},
		{[]string{failUpdate, nextUpdate, goBack}, 0, 0},
		{[]string{update, failUpdate, failUpdate, goBack}, 0, 0},
		{[]string{update, goBack, start, update, goBack}, 3, 0},
		{[]string{update, goBack, start, failUpdate, goBack}, 3, 0},
		{[]string{update, goBack, update}, 3, 1},
		{[]string{update, goBack, update, goBack}, 0, 0},
		{[]string{update, goBack, interrupt, update, goBack}, 0, 0},
		{[]string{update, goBack, interrupt, start}, 4, 0},
		{[]string{update, goBack, replaced, interrupt, nextUpdate, goBack}, 0, 0},
		{[]string{update, goBack, replaced}, 1, 1},
		{[]string{update, goBack, replaced, goBack}, 0, 0},
		{[]string{update, goBack, start, replaced, goBack}, 0, 0},
		{[]string{update, goBack, update, replaced}, 1, 1},
		{[]string{update, backup}, 0, 0},
		{[]string{update, backup, replaced, goBack}, 0, 0},
		{[]string{update, backup, start, update, goBack}, 3, 0},
		{[]string{start, backup, update, goBack}, 0, 0},
		{[]string{start, backup, replaced, update, goBack}, 1, 0},
		{[]string{update, goBack, failUpdate, repeat, goBack}, 0, 0},
		{[]string{update, goBack, failUpdate, repeat, nextUpdate, goBack}, 0, 0},
		{[]string{update, goBack, failAtOnce, repeat, start}, 5, 1},
		{[]string{update, goBack, failAtOnce, repeat, update, goBack}, 0, 0},
	} {
		test.Run(strings.Join(testCase.steps, ", "), func(test *testing.T) {
			test.Parallel()
			config := backupConfig(test)
			startOnce(test, config)
			startOlder := func(mark int) {
				if startError := startVersion(test, config, "dev", database.MainMigrations(), mark); startError != nil {
					test.Fatal(startError)
				}
			}
			startOlder(0)
			backupName := backUp(test, config).backup.Name
			lastName := "" // of the snapshot that the command has restored last
			for stepIndex, step := range testCase.steps {
				mark := stepIndex + 1
				switch step {
				case start:
					startOlder(mark)
				case update, nextUpdate:
					schemaVersions, hubVersion := []int64{firstNewerSchema}, "v0.8.0"
					if step == nextUpdate {
						schemaVersions, hubVersion = append(schemaVersions, secondNewerSchema), "v0.9.0"
					}
					if updateError := startVersion(test, config, hubVersion, newerMigrations(test, schemaVersions...), mark); updateError != nil {
						test.Fatal(updateError)
					}
					dateNewSnapshots(test, config, mark)
				case failUpdate, failAtOnce:
					migrations := failingMigrations(test, firstNewerSchema)
					if step == failAtOnce {
						migrations = failingMigrations(test)
					}
					if updateError := startVersion(test, config, "v0.9.0", migrations, mark); updateError == nil {
						test.Fatal("the update works")
					}
					dateNewSnapshots(test, config, mark)
				case goBack:
					refusal, _ := refusedStart(test, config)
					_, lastName, _ = strings.Cut(refusal, ": elohim-hub restore ")
					restoreNamed(test, config, lastName)
				case repeat:
					before := contentIn(test, config.DataDirectory)
					restored, restoreError := RestoreData(context.Background(), RestoreConfig{Hub: config, Name: lastName}, &testConsole{}, slog.New(slog.DiscardHandler))
					if !errors.Is(restoreError, restore.ErrUnknownUpdateSnapshot) {
						test.Errorf("the same command again says that it has restored %+v (%v), want ErrUnknownUpdateSnapshot", restored.Content, restoreError)
					}
					checkFolderUnchanged(test, config.DataDirectory, before)
				case backup:
					restoreNamed(test, config, backupName)
				case replaced:
					restoreNamed(test, config, restore.ReplacedDataName)
				case interrupt:
					interruptRestore(test, config)
				}
			}

			if mark := storedMark(test, config); mark != testCase.wantMark {
				test.Errorf("the hub has the data of step %d, want that of step %d", mark, testCase.wantMark)
			}
			if names := usableSnapshots(test, config); len(names) != testCase.wantSnapshotCount {
				test.Errorf("the older version can go back to %v, want %d", names, testCase.wantSnapshotCount)
			}
			if testCase.wantSnapshotCount == 0 {
				startAndStop(test, config.DataDirectory)
			}
		})
	}
}

// interruptRestore makes the data of the hub with config that of a restore that was interrupted in its
// last step.
func interruptRestore(test *testing.T, config Config) {
	test.Helper()
	renameError := os.Rename(filepath.Join(config.DataDirectory, "restore-awaiting-start.json"), filepath.Join(config.DataDirectory, "unfinished-restore.json"))
	if renameError != nil {
		test.Fatal(renameError)
	}
}

// AC-4: the same command again, after one that was interrupted or has worked, changes nothing more,
// as long as the hub hasn't started. So does a wrong order: the command while a hub runs.
func TestGoingBackWithTheSameCommandAgain(test *testing.T) {
	config := backupConfig(test)
	startOnce(test, config)
	if updateError := startVersion(test, config, "v0.9.0", newerMigrations(test, firstNewerSchema), 1); updateError != nil {
		test.Fatal(updateError)
	}
	name := usableSnapshots(test, config)[0]
	firstResult := restoreNamed(test, config, name)
	before := contentIn(test, config.DataDirectory)

	if repeatedResult := restoreNamed(test, config, name); repeatedResult.Content != firstResult.Content || repeatedResult.ReplacedData == nil || *repeatedResult.ReplacedData != *firstResult.ReplacedData {
		test.Errorf("the second time the command has restored %+v and replaced %+v, want %+v and %+v", repeatedResult.Content, repeatedResult.ReplacedData, firstResult.Content, firstResult.ReplacedData)
	}
	checkFolderUnchanged(test, config.DataDirectory, before)

	interruptRestore(test, config)
	console := &testConsole{}
	restored, restoreError := RestoreData(context.Background(), RestoreConfig{Hub: config, Name: name}, console, slog.New(slog.DiscardHandler))
	if restoreError != nil || restored.Content != firstResult.Content || console.finishedRestoreCount != 1 {
		test.Errorf("after an interruption the command has restored %+v (%v), and finished %d restores", restored.Content, restoreError, console.finishedRestoreCount)
	}
	checkFolderUnchanged(test, config.DataDirectory, before)

	// The newer version again by mistake, which fails before it has changed anything.
	if writeError := os.WriteFile(snapshotDirectory(config.DataDirectory), nil, 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	if updateError := startVersion(test, config, "v0.9.0", newerMigrations(test, firstNewerSchema), 2); updateError == nil {
		test.Fatal("the update works without a snapshot")
	}
	if removeError := os.Remove(snapshotDirectory(config.DataDirectory)); removeError != nil {
		test.Fatal(removeError)
	}
	if resultAfterFailure := restoreNamed(test, config, name); resultAfterFailure.Content != firstResult.Content {
		test.Errorf("after an update that has changed nothing the command has restored %+v, want %+v", resultAfterFailure.Content, firstResult.Content)
	}

	hub := startHubWithConfig(test, config)
	_, runningError := RestoreData(context.Background(), RestoreConfig{Hub: config, Name: restore.ReplacedDataName}, console, slog.New(slog.DiscardHandler))
	if !errors.Is(runningError, restore.ErrInUse) {
		test.Errorf("while a hub runs the command returns %v, want %v", runningError, restore.ErrInUse)
	}
	if status, _ := get(test, fmt.Sprintf("https://%s/api/v1/machines", hub.address)); status != http.StatusOK {
		test.Errorf("the hub answers with %d", status)
	}
	if stopError := hub.stop(); stopError != nil {
		test.Error(stopError)
	}
	// Now the snapshot is what the hub works with, and there is none of it any more.
	_, unknownError := RestoreData(context.Background(), RestoreConfig{Hub: config, Name: name}, console, slog.New(slog.DiscardHandler))
	if !errors.Is(unknownError, restore.ErrUnknownUpdateSnapshot) {
		test.Errorf("after the hub's start the command returns %v, want %v", unknownError, restore.ErrUnknownUpdateSnapshot)
	}
}

// checkNoSnapshots fails the test unless snapshots has none, and no nil slice.
func checkNoSnapshots(test *testing.T, occasion string, snapshots restore.UpdateSnapshots) {
	test.Helper()
	if snapshots.Usable == nil || len(snapshots.Usable) != 0 || snapshots.Unreadable == nil || len(snapshots.Unreadable) != 0 {
		test.Errorf("%s, the list has %#v, want two empty slices", occasion, snapshots)
	}
}

// AC-3: the list has the snapshots, also while the hub runs, and with a folder that lasts it changes
// nothing in it. While a restore is unfinished, it has none, and neither with an error.
func TestListRestorableHasTheSnapshots(test *testing.T) {
	config := backupConfig(test)
	startOnce(test, config)
	if updateError := startVersion(test, config, "v0.9.0", newerMigrations(test, firstNewerSchema), 1); updateError != nil {
		test.Fatal(updateError)
	}
	name, before := usableSnapshots(test, config)[0], contentIn(test, config.DataDirectory)

	restorable, listError := ListRestorable(context.Background(), RestoreConfig{Hub: config})

	if listError != nil || len(restorable.UpdateSnapshots.Usable) != 1 || restorable.UpdateSnapshots.Usable[0].Name != name || restorable.UpdateSnapshots.Usable[0].MasterKeyID != restorable.MasterKeyID {
		test.Errorf("the list has %+v (%v), want %s with the hub's key", restorable.UpdateSnapshots, listError, name)
	}
	checkFolderUnchanged(test, config.DataDirectory, before)
	if writeError := os.WriteFile(filepath.Join(config.DataDirectory, "unfinished-restore.json"), []byte("{}"), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	restorable, listError = ListRestorable(context.Background(), RestoreConfig{Hub: config})
	if listError != nil || !restorable.IsUnfinished {
		test.Errorf("with an unfinished restore the list is %+v (%v)", restorable, listError)
	}
	checkNoSnapshots(test, "with an unfinished restore", restorable.UpdateSnapshots)
	config.DataDirectory = filepath.Join(config.DataDirectory, "missing")
	restorable, listError = ListRestorable(context.Background(), RestoreConfig{Hub: config})
	if listError == nil {
		test.Error("without a data folder there is no error")
	}
	checkNoSnapshots(test, "without a data folder", restorable.UpdateSnapshots)
}

// AC-9: what docs/updating-the-hub.md says for an older version whose SQLite can't parse the newer
// schema: it changes nothing, and the command still lists and restores the data from before the update.
func TestGoingBackFromASchemaThatCannotBeRead(test *testing.T) {
	const wantReason = "malformed database schema"
	guide, readError := os.ReadFile("../../docs/updating-the-hub.md")
	if readError != nil || !strings.Contains(string(guide), wantReason) {
		test.Errorf("the page about updating doesn't have %q (%v)", wantReason, readError)
	}
	config := backupConfig(test)
	startOnce(test, config)
	if updateError := startVersion(test, config, "v0.9.0", newerMigrations(test, firstNewerSchema), 1); updateError != nil {
		test.Fatal(updateError)
	}
	executeOn(test, mainDatabasePath(config.DataDirectory), fmt.Sprintf("PRAGMA writable_schema = ON; UPDATE sqlite_schema SET sql = sql || ' FROM_THE_FUTURE' WHERE name = '%s'", databasetest.NewerTable(firstNewerSchema)))
	before := contentIn(test, config.DataDirectory)

	refusal, _ := refusedStart(test, config)

	checkContains(test, refusal, wantReason)
	checkFolderUnchanged(test, config.DataDirectory, before)
	restorable, listError := ListRestorable(context.Background(), RestoreConfig{Hub: config})
	if listError != nil || len(restorable.UpdateSnapshots.Usable) != 1 {
		test.Fatalf("the command lists %+v (%v), want one snapshot", restorable.UpdateSnapshots, listError)
	}
	restoreNamed(test, config, restorable.UpdateSnapshots.Usable[0].Name)
	startAndStop(test, config.DataDirectory)
}
