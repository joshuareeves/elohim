package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/database"
	"elohim/internal/hub/database/databasetest"
	"elohim/internal/hub/restore"
)

// Tests for spec m2/upgrade, ACs 3 and 4: what "restore" prints about the data from before updates.
// AC numbers refer to it. internal/hub has the tests of what it does.

// updatedDataDirectory returns the data folder of a hub that has worked in version v0.1.0-beta.1 and
// then in the made-up v0.9.0, with the marks "old" and "new", and the name of its only snapshot. The
// time of that is 2026-12-01 09:15 UTC.
func updatedDataDirectory(test *testing.T) (dataDirectory, snapshotName string) {
	test.Helper()
	dataDirectory = startedDataDirectory(test)
	markWith(test, dataDirectory, "old")
	databasePath, snapshotDirectory := filepath.Join(dataDirectory, "elohim.db"), filepath.Join(dataDirectory, "snapshots")
	pool, openError := database.Open(context.Background(), databasePath)
	if openError != nil {
		test.Fatal(openError)
	}
	recordError := database.RecordStart(context.Background(), pool, "v0.1.0-beta.1")
	migrations := databasetest.NewerMainMigrations(test, database.MainMigrations(), 90_001)
	migrateError := database.MigrateMain(context.Background(), pool, migrations, "v0.9.0", snapshotDirectory, slog.New(slog.DiscardHandler))
	updateError := errors.Join(recordError, migrateError, database.RecordStart(context.Background(), pool, "v0.9.0"), pool.Close())
	if updateError != nil {
		test.Fatal(updateError)
	}
	markWith(test, dataDirectory, "new")
	snapshots, listError := os.ReadDir(snapshotDirectory)
	if listError != nil || len(snapshots) != 1 {
		test.Fatalf("the update has left %v (%v), want one snapshot", snapshots, listError)
	}
	_, schemaVersion, _ := strings.Cut(snapshots[0].Name(), "-v")
	renameError := os.Rename(filepath.Join(snapshotDirectory, snapshots[0].Name()), filepath.Join(snapshotDirectory, "elohim-20261201T091500Z-v"+schemaVersion))
	if renameError != nil {
		test.Fatal(renameError)
	}
	return dataDirectory, "before-update-20261201T091500Z-v0.1.0-beta.1"
}

// AC-3: the list has the snapshots after the backups, the newest first, with name, version, time and
// size, and which other master key one needs. It says what to do for a version that isn't there, and
// names a file that can't be read. It changes nothing.
func TestRestoreListsTheSnapshots(test *testing.T) {
	test.Parallel()
	dataDirectory, snapshotName := updatedDataDirectory(test)
	otherDirectory, _ := updatedDataDirectory(test)
	snapshotDirectory := filepath.Join(dataDirectory, "snapshots")
	otherSnapshots, globError := filepath.Glob(filepath.Join(otherDirectory, "snapshots", "*"))
	if globError != nil || len(otherSnapshots) != 1 {
		test.Fatalf("the other hub has the snapshots %v (%v)", otherSnapshots, globError)
	}
	otherName := strings.Replace(filepath.Base(otherSnapshots[0]), "20261201", "20261101", 1)
	moveError := os.Rename(otherSnapshots[0], filepath.Join(snapshotDirectory, otherName))
	if writeError := errors.Join(moveError, os.WriteFile(filepath.Join(snapshotDirectory, "elohim-20261001T000000Z-v5.db"), []byte("damaged"), 0o600)); writeError != nil {
		test.Fatal(writeError)
	}
	want := fmt.Sprintf(`There are no backups in the folder. One that was renamed isn't listed.

The hub's data from before its updates, the newest first:

  %s
      Before the update from v0.1.0-beta.1, 2026-12-01 09:15 UTC, <size>
  before-update-20261101T091500Z-v0.1.0-beta.1
      Before the update from v0.1.0-beta.1, 2026-11-01 09:15 UTC, <size>
      needs the master key with the ID %s, which the hub doesn't have

To go back to a version that isn't listed here, start that version again. If
it can't use the hub's data, it changes nothing and says so in its log.

The hub can't read these files with data from before an update:

  elohim-20261001T000000Z-v5.db
      file is not a database (26)

To restore one, stop the hub and give its name, with the same settings:

  elohim-hub restore <name>
`, snapshotName, hubKey(test, otherDirectory).MasterKeyID())
	filesBefore := everythingIn(test, dataDirectory)

	exitCode, printed, message := runRestoreCommand(test, dataDirectory, test.TempDir(), "")

	if listed := sizePattern.ReplaceAllString(printed, "<size>"); exitCode != 0 || message != "" || listed != want {
		test.Errorf("exit code %d, want 0, and the list is\n%s%s\nwant\n%s", exitCode, listed, message, want)
	}
	if files := everythingIn(test, dataDirectory); !maps.Equal(files, filesBefore) {
		test.Errorf("the list has changed something: the data folder has %v, want %v", files, filesBefore)
	}
}

// AC-3: in the container, the advice is about compose.yaml. If the hub can't tell which snapshots there
// are, the list says so and ends with 1, as it does for the replaced data.
func TestRestoreListAboutSnapshotsInTheContainer(test *testing.T) {
	command, _ := commandInContainer(true)
	emptyFolder := backup.View{State: backup.StateUsable}
	for _, testCase := range []struct {
		name         string
		restorable   hub.Restorable
		wantComplete bool
		wantText     string
	}{
		{"a snapshot", hub.Restorable{Folder: emptyFolder, MasterKeyID: "one", UpdateSnapshots: restore.UpdateSnapshots{
			Usable: []restore.UpdateSnapshot{{Name: "before-update-20261220T184000Z-v0.1.0", TakenAt: backupTime, HubVersion: "v0.1.0", Size: 3 << 20, MasterKeyID: "one"}},
		}}, true, "The hub's data from before its updates, the newest first: before-update-20261220T184000Z-v0.1.0 Before the update from v0.1.0, 2026-12-20 18:40 UTC, 3.0 MiB " +
			"To go back to a version that isn't listed here, put its image: line back into compose.yaml and start the hub. If that version can't use the hub's data, it changes nothing and says so in its log. " +
			"To restore one, stop the hub and give its name: docker compose stop docker compose run --rm elohim-hub restore <name>"},
		{"unknown", hub.Restorable{Folder: emptyFolder, SnapshotsError: errors.New("input/output error")}, false,
			"The hub can't tell which data from before updates there is: input/output error."},
		{"unfinished", hub.Restorable{Folder: emptyFolder, IsUnfinished: true}, true,
			"A restore is under way, or was interrupted. The next start of the hub finishes one that was interrupted, and so does this command before it restores something. " +
				"Afterwards, replaced-data is the data that the hub had before that restore. It isn't listed until then, and neither is the data from before updates."},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			text, isComplete := command.listText(testCase.restorable)
			want := "There are no backups in the folder. One that was renamed isn't listed. " + testCase.wantText
			if singleSpaced(text) != want || isComplete != testCase.wantComplete {
				test.Errorf("complete: %t, want %t, and the list is\n%s\nwant\n%s", isComplete, testCase.wantComplete, text, want)
			}
		})
	}
}

// AC-4, decision "The command's last text": the command says which data the hub has now, how to get the
// other back, and which version has to start. The data from after the update comes back with its own
// version. A name that no snapshot has gets the way to the list, and changes nothing.
func TestRestoreGoesBackToBeforeAnUpdate(test *testing.T) {
	test.Parallel()
	dataDirectory, snapshotName := updatedDataDirectory(test)
	filesBefore := everythingIn(test, dataDirectory)
	exitCode, printed, message := runRestoreCommand(test, dataDirectory, "", "", "before-update-20261201T091500Z-v0.1.0-beta.2")
	const wantRefusal = "elohim-hub restore: there is no snapshot with this name that this version of the hub can use " +
		"This lists what can be restored, with the same settings: elohim-hub restore Nothing was changed."
	if exitCode != 1 || printed != "" || singleSpaced(message) != wantRefusal {
		test.Errorf("another name: exit code %d, and the command says\n%s\nwant 1 and\n%s", exitCode, printed+message, wantRefusal)
	}
	if files := everythingIn(test, dataDirectory); !maps.Equal(files, filesBefore) {
		test.Errorf("another name has changed something: the data folder has %v, want %v", files, filesBefore)
	}

	exitCode, printed, message = runRestoreCommand(test, dataDirectory, "", "", snapshotName)

	const want = `The hub's main database is now the one from before the update from
v0.1.0-beta.1, from 2026-12-01 09:15 UTC.

The data that it had until <now> is kept, until the next restore has
worked. It takes up <size>. To go back to it, stop the hub and run this, with the same settings:

  elohim-hub restore replaced-data

If a hub with the same data runs elsewhere, for example on the old machine,
stop it for good before you start this one. Otherwise the two lock each other
out of the agents.

This data is from version v0.1.0-beta.1 of the hub, and this command is from version dev.
To go on with v0.1.0-beta.1, start the hub in that version. A newer version updates the data
again. An older one may not be able to use it, and changes nothing then.

Start the hub now.
`
	timePattern := regexp.MustCompile(regexp.QuoteMeta(time.Now().UTC().Format("2006-01-02 15:")) + "[0-9]{2} UTC")
	if printedList := timePattern.ReplaceAllString(sizePattern.ReplaceAllString(printed, "<size>"), "<now>"); exitCode != 0 || message != "" || singleSpaced(printedList) != singleSpaced(want) {
		test.Errorf("exit code %d, want 0, and the command says\n%s%s\nwant\n%s", exitCode, printedList, message, want)
	}
	checkMark(test, dataDirectory, "old")
	checkHubStarts(test, dataDirectory)
	if restores := auditRecordsOf(test, dataDirectory, "backup.restored"); len(restores) != 1 || restores[0].TargetName != snapshotName {
		test.Errorf("audited %+v, want one restore of %s", restores, snapshotName)
	}

	if sentences := mustRestore(test, dataDirectory, "", "replaced-data"); !strings.Contains(sentences, "This data is from version v0.9.0 of the hub, and this command is from version dev. To go on with v0.9.0, start the hub in that version.") {
		test.Errorf("restoring the replaced data says\n%s\nwant the version that it is from", sentences)
	}
	checkMark(test, dataDirectory, "new")
}

// Decision "The command's last text": in the container it's the image in compose.yaml that has to fit,
// and data of the command's own version gets no such advice.
func TestRestoredTextNamesTheVersionToStart(test *testing.T) {
	command, _ := commandInContainer(true)
	const wantAdvice = "This data is from version v0.1.0 of the hub, and this command is from version dev. To go on with v0.1.0, its image has to be in the image: line of compose.yaml before you start the hub. " +
		"A newer version updates the data again. An older one may not be able to use it, and changes nothing then. Start the hub now: docker compose up -d"
	for hubVersion, isAdvised := range map[string]bool{"v0.1.0": true, "dev": false} {
		text := singleSpaced(command.restoredText(hub.RestoredData{Content: restore.Content{BackupName: "before-update-20261220T184000Z-" + hubVersion, CreatedAt: backupTime, HubVersion: hubVersion}}))
		if strings.HasSuffix(text, wantAdvice) != isAdvised || strings.Contains(text, "This data is from version") != isAdvised {
			test.Errorf("for data of %s the command says\n%s\nwant advice about the version: %t", hubVersion, text, isAdvised)
		}
	}
}

// Decision "Another master key": the command asks for the key of the snapshot as for that of a backup.
func TestRestoreASnapshotWithAnotherKey(test *testing.T) {
	test.Parallel()
	dataDirectory, snapshotName := updatedDataDirectory(test)
	neededKey, keyLine := hubKey(test, dataDirectory), masterKeyLine(test, dataDirectory)
	if removeError := os.Remove(filepath.Join(dataDirectory, "master.key")); removeError != nil {
		test.Fatal(removeError)
	}
	needText := fmt.Sprintf("This data needs the master key with the ID %s, which the hub doesn't have. The key is read from standard input. If you type it, it can be shown.", neededKey.MasterKeyID())

	exitCode, _, message := runRestoreCommand(test, dataDirectory, "", "", snapshotName)
	if exitCode != 1 || !strings.HasPrefix(singleSpaced(message), needText) || !strings.HasSuffix(singleSpaced(message), "Nothing was changed.") {
		test.Errorf("without a key: exit code %d, and the command says\n%s\nwant 1, the ID, and that nothing was changed", exitCode, message)
	}
	checkMark(test, dataDirectory, "new")
	exitCode, printed, message := runRestoreCommand(test, dataDirectory, "", keyLine, snapshotName)
	if exitCode != 0 || singleSpaced(message) != needText || strings.Contains(printed+message, keyLine) {
		test.Errorf("with the key: exit code %d, and the command says\n%s\nwant 0, the ID, and never the key", exitCode, printed+message)
	}
	checkMark(test, dataDirectory, "old")
	checkHubStarts(test, dataDirectory)
}
