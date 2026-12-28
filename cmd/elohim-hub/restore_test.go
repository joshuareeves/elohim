package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/database"
	"elohim/internal/hub/database/databasetest"
	"elohim/internal/hub/vault"
)

// Tests for spec m2/backup, ACs 7 to 9 and 11: the command "restore" as a process. AC numbers refer
// to the spec. internal/hub has the tests with a share that hangs, and the container tests those
// with Docker.

// runRestoreCommand runs "restore" for the hub in dataDirectory with arguments and input, which goes
// in through a pipe, and returns the exit code and what it printed.
func runRestoreCommand(test *testing.T, dataDirectory, backupDirectory, input string, arguments ...string) (exitCode int, printed, message string) {
	test.Helper()
	command := newRestoreCommand(test, dataDirectory, backupDirectory, arguments...)
	command.Stdin = strings.NewReader(input)
	var standardOutput, standardError bytes.Buffer
	command.Stdout, command.Stderr = &standardOutput, &standardError
	runError := command.Run()
	if _, isExitError := errors.AsType[*exec.ExitError](runError); runError != nil && !isExitError {
		test.Fatal(runError)
	}
	return command.ProcessState.ExitCode(), standardOutput.String(), standardError.String()
}

// newRestoreCommand returns "restore" for the hub in dataDirectory, to be started.
func newRestoreCommand(test *testing.T, dataDirectory, backupDirectory string, arguments ...string) *exec.Cmd {
	test.Helper()
	executable, executableError := os.Executable()
	if executableError != nil {
		test.Fatal(executableError)
	}
	commandContext, cancel := context.WithTimeout(context.Background(), time.Minute)
	test.Cleanup(cancel)
	//nolint:gosec // G204: the "variable" is this test binary, re-run as the hub (see TestMain), and the arguments are the test's own.
	command := exec.CommandContext(commandContext, executable, append([]string{"restore"}, arguments...)...)
	command.Env = []string{runMainVariable + "=1", "ELOHIM_DATA_DIR=" + dataDirectory, "ELOHIM_BACKUP_DIR=" + backupDirectory}
	return command
}

// mustRestore restores what is called name, which has to succeed without a message, and returns what
// that printed with single spaces.
func mustRestore(test *testing.T, dataDirectory, backupDirectory, name string) string {
	test.Helper()
	exitCode, printed, message := runRestoreCommand(test, dataDirectory, backupDirectory, "", name)
	if exitCode != 0 || message != "" {
		test.Fatalf("restoring %s: exit code %d, want 0 and no message:\n%s", name, exitCode, message)
	}
	return singleSpaced(printed)
}

func singleSpaced(text string) string { return strings.Join(strings.Fields(text), " ") }

// backUpInto makes a backup of the hub in dataDirectory, as one of hubVersion makes it at a time,
// and returns its name.
func backUpInto(test *testing.T, dataDirectory, backupDirectory, hubVersion string, createdAt time.Time, includesHistory bool) (name string) {
	test.Helper()
	backupFolder := backup.NewFolder(backup.FolderConfig{Path: backupDirectory, DataDirectory: dataDirectory, MountTable: "/proc/self/mountinfo", BlockDevices: "/sys/dev/block"})
	file, backupError := backupFolder.Backup(context.Background(), backup.Config{
		DataDirectory: dataDirectory, KeyVault: hubKey(test, dataDirectory), HubVersion: hubVersion, Now: func() time.Time { return createdAt },
	}, includesHistory)
	if backupError != nil {
		test.Fatal(backupError)
	}
	return file.Name
}

// hubKey returns a vault with the master key of the hub in dataDirectory.
func hubKey(test *testing.T, dataDirectory string) *vault.Vault {
	test.Helper()
	keyVault, openError := vault.OpenExisting(context.Background(), nil, filepath.Join(dataDirectory, "master.key"))
	if openError != nil {
		test.Fatal(openError)
	}
	return keyVault
}

// masterKeyLine returns the line that the user page has a user save.
func masterKeyLine(test *testing.T, dataDirectory string) string {
	test.Helper()
	content, readError := os.ReadFile(filepath.Clean(filepath.Join(dataDirectory, "master.key")))
	if readError != nil {
		test.Fatal(readError)
	}
	return strings.TrimSpace(string(content))
}

// writeClaimedBackup writes a file that begins as a backup with this manifest, and is a hole after
// that, of restSize bytes.
func writeClaimedBackup(test *testing.T, folder, name, manifestText string, restSize int64) {
	test.Helper()
	var content bytes.Buffer
	archive := tar.NewWriter(&content)
	headerError := archive.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "manifest.json", Size: int64(len(manifestText)), Mode: 0o600, Format: tar.FormatGNU})
	_, contentError := io.WriteString(archive, manifestText)
	path := filepath.Join(folder, name)
	writeError := errors.Join(headerError, contentError, archive.Flush(), os.WriteFile(path, content.Bytes(), 0o600))
	if growError := errors.Join(writeError, os.Truncate(path, int64(content.Len())+restSize)); growError != nil {
		test.Fatal(growError)
	}
}

// writeHugeBackup writes what begins as a backup that the hub in dataDirectory has made, but that no
// disk has the space for, and returns its name.
func writeHugeBackup(test *testing.T, dataDirectory, folder string) (name string) {
	test.Helper()
	const hugeSize, blockSize = 1 << 43, 512
	manifest, encodeError := json.Marshal(backup.Manifest{
		FormatVersion: 1, HubVersion: "v0.1.0", CreatedAt: backupTime, MasterKeyID: hubKey(test, dataDirectory).MasterKeyID(),
		Databases: []backup.Database{{Name: "elohim.db", Size: hugeSize, SchemaVersion: 1}, {Name: "audit.db", Size: blockSize, SchemaVersion: 1}},
	})
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	name = "elohim-backup-20261220T184000Z-v0.1.0.tar"
	// A header for each of the databases and the seal, what is in them, and the end of the tar.
	writeClaimedBackup(test, folder, name, string(manifest), 3*blockSize+hugeSize+blockSize+blockSize+2*blockSize)
	return name
}

// backupTime is the time of the backups in these tests, unless they say so.
var backupTime = time.Date(2026, time.December, 20, 18, 40, 0, 0, time.UTC)

// checkHubStarts starts the hub in dataDirectory, fails the test unless it serves, and stops it.
func checkHubStarts(test *testing.T, dataDirectory string) {
	test.Helper()
	address := freeLoopbackAddress(test)
	process := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+address)
	waitUntilServing(test, process, address)
	process.stop(test)
}

// newEmptyDirectory returns the data folder of a hub that has never started.
func newEmptyDirectory(test *testing.T) string {
	test.Helper()
	dataDirectory := filepath.Join(test.TempDir(), "data")
	if createError := os.Mkdir(dataDirectory, 0o700); createError != nil {
		test.Fatal(createError)
	}
	return dataDirectory
}

// markWith marks the hub's data, so that a test can tell it from other data.
func markWith(test *testing.T, dataDirectory, mark string) {
	test.Helper()
	executeOn(test, filepath.Join(dataDirectory, "elohim.db"), "CREATE TABLE IF NOT EXISTS test_marks (mark TEXT)")
	executeOn(test, filepath.Join(dataDirectory, "elohim.db"), "DELETE FROM test_marks")
	executeOn(test, filepath.Join(dataDirectory, "elohim.db"), "INSERT INTO test_marks (mark) VALUES (?)", mark)
}

// checkMark fails the test unless the hub's data has the mark.
func checkMark(test *testing.T, dataDirectory, wantMark string) {
	test.Helper()
	pool, openError := database.OpenExisting(context.Background(), filepath.Join(dataDirectory, "elohim.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	var mark string
	queryError := pool.QueryRowContext(context.Background(), "SELECT mark FROM test_marks").Scan(&mark)
	if closeError := pool.Close(); queryError != nil || closeError != nil {
		test.Fatal(errors.Join(queryError, closeError))
	}
	if mark != wantMark {
		test.Errorf("the hub has the data %q, want %q", mark, wantMark)
	}
}

// sizePattern finds the sizes in what the command prints, which depend on the version of the hub.
var sizePattern = regexp.MustCompile(`[0-9]+\.[0-9] MiB`)

// AC-7, AC-8 and the decision "Backups that can't be restored here": the list has the backups with
// the newest first, each with its time, version and size, whether the history is in it, and why it
// can't be restored. It has the replaced data, and says how to restore one. As long as the hub hasn't
// started with the restored data, it warns that the replaced data may be the only copy that works.
// It works while the hub runs, and changes nothing. A new hub without a key has the same list.
func TestRestoreListsTheBackups(test *testing.T) {
	test.Parallel()
	if os.Geteuid() == 0 {
		test.Skip("root can read every file")
	}
	dataDirectory, otherDirectory, backupDirectory := startedDataDirectory(test), startedDataDirectory(test), test.TempDir()
	backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime.AddDate(0, 0, -7), true)
	mustRestore(test, dataDirectory, backupDirectory, "elohim-backup-20261213T184000Z-v0.1.0.tar")
	backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime, false)
	otherKeyID := hubKey(test, otherDirectory).MasterKeyID()
	backUpInto(test, otherDirectory, backupDirectory, "v0.2.0-rc.1", backupTime.Add(time.Hour), false)
	cutName := backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime.Add(2*time.Hour), true)
	if cutError := os.Truncate(filepath.Join(backupDirectory, cutName), 3<<20); cutError != nil {
		test.Fatal(cutError)
	}
	writeClaimedBackup(test, backupDirectory, "elohim-backup-20271231T235959Z-v9.0.0.tar", `{"formatVersion":2,"hubVersion":"v9.0.0","createdAt":"2027-12-31T23:59:59Z"}`, 5<<20)
	closedName := backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime.Add(3*time.Hour), false)
	if modeError := os.Chmod(filepath.Join(backupDirectory, closedName), 0); modeError != nil {
		test.Fatal(modeError)
	}
	const wantStart = `The backups in the folder, the newest first:

  elohim-backup-20271231T235959Z-v9.0.0.tar
      2027-12-31 23:59 UTC, v9.0.0, <size>
      can't be restored here: it's from a newer version of the hub
  elohim-backup-20261220T204000Z-v0.1.0.tar
      2026-12-20 20:40 UTC, v0.1.0, <size>, with the metric history
      can't be restored: the backup is incomplete or was changed: it doesn't have the size that its manifest says
  elohim-backup-20261220T194000Z-v0.2.0-rc.1.tar
      2026-12-20 19:40 UTC, v0.2.0-rc.1, <size>, without the metric history
      needs the master key with the ID %s, which the hub doesn't have
`
	const wantUnreadable = `
The hub can't read these files:

  elohim-backup-20261220T214000Z-v0.1.0.tar
      opening the backup: permission denied
`
	const wantEnd = `
To restore one, stop the hub and give its name, with the same settings:

  elohim-hub restore <name>
`
	const wantWarning = `
The hub hasn't started with its current data yet, so it isn't known whether
that works. The replaced data is the last that the hub has worked with:
deleting it could delete the only copy that works. Start the hub first, and
see whether it works.
`
	wantReplaced := fmt.Sprintf(wantStart, otherKeyID) + `  elohim-backup-20261220T184000Z-v0.1.0.tar
      2026-12-20 18:40 UTC, v0.1.0, <size>, without the metric history
  elohim-backup-20261213T184000Z-v0.1.0.tar
      2026-12-13 18:40 UTC, v0.1.0, <size>, with the metric history
` + wantUnreadable + `
The data that the last restore replaced:

  replaced-data
      the hub's data until <time>, <size>
`
	ownKeyID := hubKey(test, dataDirectory).MasterKeyID()
	wantNew := fmt.Sprintf(wantStart, otherKeyID) + fmt.Sprintf(`  elohim-backup-20261220T184000Z-v0.1.0.tar
      2026-12-20 18:40 UTC, v0.1.0, <size>, without the metric history
      needs the master key with the ID %[1]s, which the hub doesn't have
  elohim-backup-20261213T184000Z-v0.1.0.tar
      2026-12-13 18:40 UTC, v0.1.0, <size>, with the metric history
      needs the master key with the ID %[1]s, which the hub doesn't have
`, ownKeyID) + wantUnreadable + wantEnd
	timePattern := regexp.MustCompile(`until [0-9-]+ [0-9:]+ UTC`)
	checkList := func(occasion, listedDirectory, want string) {
		test.Helper()
		exitCode, printed, message := runRestoreCommand(test, listedDirectory, backupDirectory, "")
		listed := timePattern.ReplaceAllString(sizePattern.ReplaceAllString(printed, "<size>"), "until <time>")
		if exitCode != 0 || message != "" || listed != want {
			test.Errorf("%s: exit code %d, want 0, and the list is\n%s%s\nwant\n%s", occasion, exitCode, listed, message, want)
		}
	}

	filesBefore := everythingIn(test, dataDirectory)
	checkList("while the hub is stopped", dataDirectory, wantReplaced+wantWarning+wantEnd)
	if files := everythingIn(test, dataDirectory); !maps.Equal(files, filesBefore) {
		test.Errorf("the list has changed something: the data folder has %v, want %v", files, filesBefore)
	}
	emptyDirectory := newEmptyDirectory(test)
	checkList("on a new machine", emptyDirectory, wantNew)
	if files := everythingIn(test, emptyDirectory); len(files) != 1 {
		test.Errorf("the list has created %v", files)
	}
	address := freeLoopbackAddress(test)
	process := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+address)
	waitUntilServing(test, process, address)
	checkList("while the hub runs with the restored data", dataDirectory, wantReplaced+wantEnd)
	process.stop(test)
}

// AC-7: the list ends at the newest 1000, and says that there are more. One that isn't in it can
// still be restored by its name.
func TestRestoreListIsLimited(test *testing.T) {
	test.Parallel()
	dataDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	markWith(test, dataDirectory, "from the oldest")
	oldestName := backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime, false)
	for fileNumber := range backup.MaximumListedFiles {
		createdAt := backupTime.AddDate(0, 0, fileNumber+1)
		writeClaimedBackup(test, backupDirectory, fmt.Sprintf("elohim-backup-%s-v0.1.0.tar", createdAt.Format("20060102T150405Z")),
			fmt.Sprintf(`{"formatVersion":2,"hubVersion":"v0.1.0","createdAt":%q}`, createdAt.Format(time.RFC3339)), 0)
	}
	exitCode, printed, _ := runRestoreCommand(test, dataDirectory, backupDirectory, "")
	if listedCount := strings.Count(printed, "  elohim-backup-"); exitCode != 0 || listedCount != backup.MaximumListedFiles || strings.Contains(printed, oldestName) {
		test.Errorf("exit code %d and %d backups in the list, want 0 and the newest %d", exitCode, listedCount, backup.MaximumListedFiles)
	}
	if want := "The list ends here, at the newest 1000. There are older ones in the folder"; !strings.Contains(singleSpaced(printed), want) {
		test.Errorf("the list doesn't say %q", want)
	}
	markWith(test, dataDirectory, "later")
	mustRestore(test, dataDirectory, backupDirectory, oldestName)
	checkMark(test, dataDirectory, "from the oldest")
}

// AC-7, decisions "The state of the folder has a text of its own" and "Replaced data": without a list, the command says why and what to do, and still names the replaced
// data.
func TestRestoreSaysWhatIsWrongWithTheFolder(test *testing.T) {
	test.Parallel()
	if os.Geteuid() == 0 {
		test.Skip("root can read every file")
	}
	dataDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	mustRestore(test, dataDirectory, backupDirectory, backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime, false))
	closedDirectory := filepath.Join(test.TempDir(), "closed")
	if createError := os.Mkdir(closedDirectory, 0); createError != nil {
		test.Fatal(createError)
	}
	for _, testCase := range []struct {
		name, backupDirectory string
		wantExitCode          int
		wantText              string
	}{
		{"no folder", "", 0, "No folder for backups is set up. Name it with --backup-dir or ELOHIM_BACKUP_DIR."},
		{"a missing one", filepath.Join(backupDirectory, "missing"), 1, "The folder of the backups is missing. If it's on another disk or a share, mount that first."},
		{"a closed one", closedDirectory, 1, fmt.Sprintf("The folder of the backups can't be read: opening it: permission denied. The user with the number %d has to be allowed to read it.", os.Geteuid())},
		{"an empty one", test.TempDir(), 0, "There are no backups in the folder. One that was renamed isn't listed."},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			exitCode, printed, message := runRestoreCommand(test, dataDirectory, testCase.backupDirectory, "")
			sentences := singleSpaced(printed)
			if exitCode != testCase.wantExitCode || message != "" || !strings.HasPrefix(sentences, testCase.wantText+" The data that the last restore replaced: replaced-data the hub's data until ") {
				test.Errorf("exit code %d, want %d, and the command says\n%s%s\nwant it to begin with\n%s", exitCode, testCase.wantExitCode, printed, message, testCase.wantText)
			}
		})
	}
	if exitCode, printed, _ := runRestoreCommand(test, newEmptyDirectory(test), test.TempDir(), ""); exitCode != 0 || strings.Contains(printed, "To restore one") {
		test.Errorf("without anything to restore: exit code %d, and the command says\n%s", exitCode, printed)
	}
}

// AC-7, AC-11: a backup takes the place of the hub's data, and the hub starts with it. The command
// says what it has restored, how to go back, that another hub with the data has to be stopped, and
// to start this one. The replaced data is restored in the same way, and back again.
func TestRestoreABackupAndGoBack(test *testing.T) {
	test.Parallel()
	dataDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	markWith(test, dataDirectory, "old")
	backupName := backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime, true)
	markWith(test, dataDirectory, "new")

	exitCode, printed, message := runRestoreCommand(test, dataDirectory, backupDirectory, "", backupName)

	now := time.Now().UTC().Format("2006-01-02 15:")
	timePattern := regexp.MustCompile(regexp.QuoteMeta(now) + "[0-9]{2} UTC")
	const want = `The hub's data is now that of the backup
elohim-backup-20261220T184000Z-v0.1.0.tar, from 2026-12-20 18:40 UTC.

The data that it had until <now> is kept, until the next restore has
worked. It takes up <size>. To go back to it, stop the hub and run this, with the same settings:

  elohim-hub restore replaced-data

If a hub with the same data runs elsewhere, for example on the old machine,
stop it for good before you start this one. Otherwise the two lock each other
out of the agents.

This data is from version v0.1.0 of the hub, and this command is from version dev. To go on
with v0.1.0, start the hub in that version. A newer version updates the data again. An older
one may not be able to use it, and changes nothing then.

Start the hub now.
`
	if readable := timePattern.ReplaceAllString(sizePattern.ReplaceAllString(printed, "<size>"), "<now>"); exitCode != 0 || message != "" || singleSpaced(readable) != singleSpaced(want) {
		test.Errorf("exit code %d, want 0, and the command says\n%s%s\nwant\n%s", exitCode, readable, message, want)
	}
	checkMark(test, dataDirectory, "old")
	checkHubStarts(test, dataDirectory)
	if restores := auditRecordsOf(test, dataDirectory, "backup.restored"); len(restores) != 1 || restores[0].ActorType != audit.ActorSystem || restores[0].TargetName != backupName {
		test.Errorf("audited %+v, want one restore of %s by the system", restores, backupName)
	}

	if sentences := mustRestore(test, dataDirectory, backupDirectory, "replaced-data"); !strings.HasPrefix(sentences, "The hub's data is now the one that it had until "+now) {
		test.Errorf("the command says %s", sentences)
	}
	checkMark(test, dataDirectory, "new")
	mustRestore(test, dataDirectory, "", "replaced-data")
	checkMark(test, dataDirectory, "old")
	checkHubStarts(test, dataDirectory)
}

// AC-8, AC-9 and decisions: whatever can't be restored is refused with a reason and what to do. The
// hub's data, its key and the folder of the backups are as before. What was typed as a name, which
// may be a key, isn't repeated, and neither is a key.
func TestRestoreRefusals(test *testing.T) {
	test.Parallel()
	startedDirectory, otherDirectory, backupDirectory := startedDataDirectory(test), startedDataDirectory(test), test.TempDir()
	goodName := backUpInto(test, startedDirectory, backupDirectory, "v0.1.0", backupTime.Add(time.Hour), false)
	otherName := backUpInto(test, otherDirectory, backupDirectory, "v0.2.0", backupTime, false)
	otherKey := hubKey(test, otherDirectory)
	hugeName := writeHugeBackup(test, startedDirectory, backupDirectory)
	const newerName = "elohim-backup-20271231T235959Z-v9.0.0.tar"
	writeClaimedBackup(test, backupDirectory, newerName, `{"formatVersion":2,"hubVersion":"v9.0.0","createdAt":"2027-12-31T23:59:59Z"}`, 0)
	changedNames := map[string]string{}
	for hour, change := range map[int]func(content []byte) []byte{
		2: func(content []byte) []byte { return content[:len(content)-512] },
		3: func(content []byte) []byte { content[len(content)/2] ^= 1; return content },
	} {
		name := backUpInto(test, startedDirectory, backupDirectory, "v0.1.0", backupTime.Add(time.Duration(hour)*time.Hour), false)
		path := filepath.Join(backupDirectory, name)
		content, readError := os.ReadFile(filepath.Clean(path))
		if readError != nil {
			test.Fatal(readError)
		}
		if writeError := os.WriteFile(path, change(content), 0o600); writeError != nil {
			test.Fatal(writeError)
		}
		changedNames[fmt.Sprint(hour)] = name
	}
	ownLine, otherLine := masterKeyLine(test, startedDirectory), masterKeyLine(test, otherDirectory)
	otherNeed := fmt.Sprintf("This data needs the master key with the ID %s, which the hub doesn't have. The key is read from standard input. If you type it, it can be shown.", otherKey.MasterKeyID())
	const unknownText = "elohim-hub restore: there is no backup with this name in the folder This lists the backups, or says what to do about the folder, with the same settings: elohim-hub restore Nothing was changed."
	const argumentText = "elohim-hub restore: unexpected flag or argument: give one name from the list, or --delete-replaced, or nothing for the list."
	for _, testCase := range []struct {
		name      string
		input     string
		arguments []string
		wantTexts []string
	}{
		{"an incomplete backup", "", []string{changedNames["2"]}, []string{"the backup is incomplete or was changed: it doesn't have the size that its manifest says", "Nothing was changed."}},
		{"a changed backup", "", []string{changedNames["3"]}, []string{"the backup is incomplete or was changed: its seal doesn't fit Nothing was changed."}},
		{"a newer backup", "", []string{newerName}, []string{"the backup comes from a newer version of the hub, v9.0.0 Nothing was changed."}},
		{"another key and none given", "", []string{otherName}, []string{otherNeed, "no master key was given: run this in a terminal, or give the key in a file or a pipe on standard input Nothing was changed."}},
		{"the wrong key", ownLine, []string{otherName}, []string{otherNeed, fmt.Sprintf("the backup was made with another master key: it needs the key with the ID %s, and this one is %s Nothing was changed.",
			otherKey.MasterKeyID(), hubKey(test, startedDirectory).MasterKeyID())}},
		{"half a key", otherLine[:len(otherLine)-10], []string{otherName}, []string{"this isn't a master key: give the whole line that you saved, with elohim-master-key-v1: at its start Nothing was changed."}},
		{"a key of a newer version", strings.Replace(otherLine, "-v1:", "-v2:", 1), []string{otherName}, []string{"this hub can't read this version of a master key: it reads only lines with elohim-master-key-v1: at their start Nothing was changed."}},
		{"a key that never ends", strings.Repeat(otherLine, 100), []string{otherName}, []string{"reading the master key: a line is longer than 1024 characters Nothing was changed."}},
		{"no space", "", []string{hugeName}, []string{"no space left on device", "MiB are needed", "Nothing was changed."}},
		{"an unknown name", "", []string{"elohim-backup-20260101T000000Z-v0.1.0.tar"}, []string{unknownText}},
		{"a key as the name", "", []string{otherLine}, []string{unknownText}},
		{"a path", "", []string{"../" + goodName}, []string{unknownText}},
		{"two names", "", []string{goodName, otherLine}, []string{argumentText}},
		{"a key as a flag", "", []string{"--" + otherLine}, []string{argumentText}},
		{"a name to delete", "", []string{goodName, "--delete-replaced"}, []string{argumentText}},
		{"no replaced data", "", []string{"replaced-data"}, []string{"there is no data that a restore has replaced Nothing was changed."}},
		{"none to delete", "", []string{"--delete-replaced"}, []string{"there is no data that a restore has replaced Nothing was changed."}},
		{"a mounted key file", otherLine, []string{otherName, "--master-key-file", "/proc"}, []string{
			"the hub can't replace its master key file, which is mounted from outside: put the master key with the ID " + otherKey.MasterKeyID() + " there",
			"keep the old key for as long as the data that this restore replaces", "Nothing was changed."}},
		{"a missing data folder", "", []string{goodName, "--data-dir", filepath.Join(backupDirectory, "missing")}, []string{"missing doesn't exist; for a new hub, create it"}},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			dataDirectory := copyDataDirectory(test, startedDirectory)
			// It's there after each start of the hub.
			if writeError := os.WriteFile(filepath.Join(dataDirectory, "hub.lock"), nil, 0o600); writeError != nil {
				test.Fatal(writeError)
			}
			dataBefore, namesBefore := everythingIn(test, dataDirectory), fileNames(test, backupDirectory)

			exitCode, printed, message := runRestoreCommand(test, dataDirectory, backupDirectory, testCase.input, testCase.arguments...)

			if exitCode != 1 || printed != "" {
				test.Errorf("exit code %d and standard output %q, want 1 and nothing", exitCode, printed)
			}
			for _, want := range testCase.wantTexts {
				if !strings.Contains(singleSpaced(message), want) {
					test.Errorf("the command says\n%s\nwant %q in it", message, want)
				}
			}
			for _, keyLine := range []string{ownLine, otherLine} {
				if _, key, _ := strings.Cut(keyLine, ":"); strings.Contains(message, key[:20]) {
					test.Error("the message has a key in it")
				}
			}
			if dataAfter := everythingIn(test, dataDirectory); !maps.Equal(dataAfter, dataBefore) {
				test.Errorf("the data folder has\n%v\nwant what it had before:\n%v", dataAfter, dataBefore)
			}
			if names := fileNames(test, backupDirectory); names != namesBefore {
				test.Errorf("the folder of the backups has %s, want %s", names, namesBefore)
			}
		})
	}
}

// fileNames returns the names of what is in folder.
func fileNames(test *testing.T, folder string) string {
	test.Helper()
	entries, listError := os.ReadDir(folder)
	if listError != nil {
		test.Fatal(listError)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return strings.Join(names, "\n")
}

// AC-7: while the hub runs, the command restores and deletes nothing, and says to stop it.
func TestRestoreRefusesWhileTheHubRuns(test *testing.T) {
	test.Parallel()
	dataDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	backupName := backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime, false)
	mustRestore(test, dataDirectory, backupDirectory, backupName)
	markWith(test, dataDirectory, "of the running hub")
	address := freeLoopbackAddress(test)
	process := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+address)
	waitUntilServing(test, process, address)
	for _, argument := range []string{backupName, "replaced-data", "--delete-replaced"} {
		exitCode, printed, message := runRestoreCommand(test, dataDirectory, backupDirectory, "", argument)
		if want := "elohim-hub restore: a hub is running with this data folder, or a restore is under way in it Stop the hub first. Nothing was changed."; exitCode != 1 || printed != "" || singleSpaced(message) != want {
			test.Errorf("%s: exit code %d, and the command says %q, want 1 and %q", argument, exitCode, printed+message, want)
		}
	}
	process.stop(test)
	checkMark(test, dataDirectory, "of the running hub")
	if _, inspectError := os.Stat(filepath.Join(dataDirectory, "replaced-data")); inspectError != nil {
		test.Errorf("the replaced data is gone: %v", inspectError)
	}
}

// AC-9: on a new machine, with an empty folder and no key, the command takes the key from standard
// input, in the form in which the user page has it saved, with empty lines and spaces around it. The
// key is stored for the hub's user only, and the hub starts with it.
func TestRestoreOnANewMachine(test *testing.T) {
	test.Parallel()
	oldDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	markWith(test, oldDirectory, "of the old machine")
	backupName := backUpInto(test, oldDirectory, backupDirectory, "v0.1.0", backupTime, true)
	keyLine := masterKeyLine(test, oldDirectory)
	for name, input := range map[string]string{
		"the line": keyLine + "\n", "without its end": keyLine, "with space around it": "\n  \t\n \t" + keyLine + " \u00a0\r\n\r\nsomething else",
	} {
		test.Run(name, func(test *testing.T) {
			dataDirectory := newEmptyDirectory(test)
			exitCode, printed, message := runRestoreCommand(test, dataDirectory, backupDirectory, input, backupName)
			if exitCode != 0 || strings.Contains(printed, "replaced-data") {
				test.Errorf("exit code %d, want 0 and nothing about replaced data:\n%s%s", exitCode, printed, message)
			}
			keyFile := filepath.Join(dataDirectory, "master.key")
			details, inspectError := os.Stat(keyFile)
			if inspectError != nil {
				test.Fatal(inspectError)
			}
			if storedLine := masterKeyLine(test, dataDirectory); storedLine != keyLine || details.Mode().Perm() != 0o400 {
				test.Errorf("the key's file has the mode %o and the right key: %t", details.Mode().Perm(), storedLine == keyLine)
			}
			checkMark(test, dataDirectory, "of the old machine")
			checkHubStarts(test, dataDirectory)
		})
	}
}

// AC-7: a backup of an older version is accepted, and the next start updates it.
func TestRestoreABackupOfAnOlderVersion(test *testing.T) {
	test.Parallel()
	oldDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	if removeError := os.Remove(filepath.Join(oldDirectory, "elohim.db")); removeError != nil {
		test.Fatal(removeError)
	}
	createOlderDatabase(test, filepath.Join(oldDirectory, "elohim.db"))
	backupName := backUpInto(test, oldDirectory, backupDirectory, "v0.0.9", backupTime, false)
	dataDirectory := startedDataDirectory(test)

	exitCode, _, message := runRestoreCommand(test, dataDirectory, backupDirectory, masterKeyLine(test, oldDirectory), backupName)

	if exitCode != 0 {
		test.Fatalf("exit code %d, want 0:\n%s", exitCode, message)
	}
	useMainVersions(test, dataDirectory, func(currentVersion, newestVersion int64) {
		if currentVersion >= newestVersion {
			test.Errorf("the restored database has the version %d, want an older one than %d", currentVersion, newestVersion)
		}
	})
	checkHubStarts(test, dataDirectory)
	useMainVersions(test, dataDirectory, func(currentVersion, newestVersion int64) {
		if currentVersion != newestVersion {
			test.Errorf("after a start the database has the version %d, want %d", currentVersion, newestVersion)
		}
	})
}

// useMainVersions calls check with the version of elohim.db and the newest one.
func useMainVersions(test *testing.T, dataDirectory string, check func(currentVersion, newestVersion int64)) {
	test.Helper()
	pool, openError := database.OpenExisting(context.Background(), filepath.Join(dataDirectory, "elohim.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	currentVersion, newestVersion, versionsError := database.SchemaVersions(context.Background(), pool, database.MainMigrations())
	if closeError := pool.Close(); versionsError != nil || closeError != nil {
		test.Fatal(errors.Join(versionsError, closeError))
	}
	check(currentVersion, newestVersion)
}

// createOlderDatabase creates a main database of an older version at path.
func createOlderDatabase(test *testing.T, path string) {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	migrations := databasetest.MigrationsBefore(test, database.MainMigrations(), "00018")
	migrateError := database.MigrateMain(context.Background(), pool, migrations, "v0.1.0", test.TempDir(), slog.New(slog.DiscardHandler))
	if closeError := pool.Close(); migrateError != nil || closeError != nil {
		test.Fatal(errors.Join(migrateError, closeError))
	}
}

// AC-11: the replaced data comes back with the master key that it had, also after a restore with
// another key. If that key isn't there any more, the command asks for it, and refuses another.
// Deleting the data deletes its key too, and is in the audit log.
func TestRestoreReplacedDataWithItsKey(test *testing.T) {
	test.Parallel()
	oldDirectory, dataDirectory, backupDirectory := startedDataDirectory(test), startedDataDirectory(test), test.TempDir()
	markWith(test, oldDirectory, "of the other hub")
	markWith(test, dataDirectory, "of this hub")
	backupName := backUpInto(test, oldDirectory, backupDirectory, "v0.1.0", backupTime, false)
	ownLine, otherLine := masterKeyLine(test, dataDirectory), masterKeyLine(test, oldDirectory)
	ownKeyID, otherKeyID := hubKey(test, dataDirectory).MasterKeyID(), hubKey(test, oldDirectory).MasterKeyID()
	checkHub := func(wantMark, wantLine string) {
		test.Helper()
		checkMark(test, dataDirectory, wantMark)
		if masterKeyLine(test, dataDirectory) != wantLine {
			test.Error("the hub has the wrong master key")
		}
		checkHubStarts(test, dataDirectory)
	}
	if exitCode, _, message := runRestoreCommand(test, dataDirectory, backupDirectory, otherLine, backupName); exitCode != 0 {
		test.Fatalf("exit code %d, want 0:\n%s", exitCode, message)
	}
	checkHub("of the other hub", otherLine)
	mustRestore(test, dataDirectory, backupDirectory, "replaced-data")
	checkHub("of this hub", ownLine)
	mustRestore(test, dataDirectory, backupDirectory, "replaced-data")
	checkHub("of the other hub", otherLine)

	if removeError := os.Remove(filepath.Join(dataDirectory, "master.key.replaced-"+ownKeyID)); removeError != nil {
		test.Fatal(removeError)
	}
	exitCode, _, message := runRestoreCommand(test, dataDirectory, backupDirectory, otherLine, "replaced-data")
	if want := fmt.Sprintf("the data needs another master key, the one with the ID %s Nothing was changed.", ownKeyID); exitCode != 1 || !strings.HasSuffix(singleSpaced(message), want) {
		test.Errorf("with the wrong key: exit code %d, and the command says\n%s\nwant 1 and %q", exitCode, message, want)
	}
	if exitCode, _, message = runRestoreCommand(test, dataDirectory, backupDirectory, ownLine, "replaced-data"); exitCode != 0 {
		test.Fatalf("exit code %d, want 0:\n%s", exitCode, message)
	}
	checkHub("of this hub", ownLine)

	exitCode, printed, message := runRestoreCommand(test, dataDirectory, backupDirectory, "", "--delete-replaced")
	if exitCode != 0 || printed != "The replaced data is deleted.\n" || message != "" {
		test.Errorf("exit code %d, and the command says %q, want 0 and that the data is deleted", exitCode, printed+message)
	}
	if names := fileNames(test, dataDirectory); strings.Contains(names, "replaced") || strings.Contains(names, otherKeyID) || strings.Contains(names, "deleted-data") {
		test.Errorf("after deleting the replaced data there is still\n%s", names)
	}
	if deletions := auditRecordsOf(test, dataDirectory, "replaced_data.deleted"); len(deletions) != 1 || deletions[0].ActorType != audit.ActorSystem || deletions[0].Details["hubVersion"] != "dev" {
		test.Errorf("audited %+v, want one deletion by the system", deletions)
	}
	checkHub("of this hub", ownLine)
}

// The decision "When the disk is short of space": the command says how much the replaced data takes,
// and how to delete it. Until the hub has started with the restored data, it first warns that this may
// be the only copy that works. AC-11: that works also while the hub's audit log can't be used.
func TestRestoreWithoutTheSpace(test *testing.T) {
	test.Parallel()
	dataDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	mustRestore(test, dataDirectory, backupDirectory, backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime.Add(time.Hour), true))
	hugeName := writeHugeBackup(test, dataDirectory, backupDirectory)

	checkAdvice := func(occasion, wantWarning string) {
		test.Helper()
		exitCode, _, message := runRestoreCommand(test, dataDirectory, backupDirectory, "", hugeName)
		wantPattern := regexp.MustCompile(`no space left on device: [0-9]+ MiB are free, and [0-9]+ MiB are needed, which includes 64 MiB that have to stay free ` +
			`The data that the last restore replaced takes up ([1-9][0-9]*\.[0-9]|0\.[1-9]) MiB\. ` + regexp.QuoteMeta(wantWarning) +
			`If you don't need the replaced data any more, this deletes it for good, with the same settings: elohim-hub restore --delete-replaced Nothing was changed\.$`)
		if exitCode != 1 || !wantPattern.MatchString(singleSpaced(message)) {
			test.Errorf("%s: exit code %d, and the command says\n%s\nwant 1 and how to get space, with the warning %q", occasion, exitCode, message, wantWarning)
		}
	}
	checkAdvice("before the hub has started with the restored data", "The hub hasn't started with its current data yet, so it isn't known whether that works. "+
		"The replaced data is the last that the hub has worked with: deleting it could delete the only copy that works. Start the hub first, and see whether it works. ")
	checkHubStarts(test, dataDirectory)
	checkAdvice("afterwards", "")

	if writeError := os.WriteFile(filepath.Join(dataDirectory, "audit.db"), []byte("damaged"), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	exitCode, _, message := runRestoreCommand(test, dataDirectory, backupDirectory, "", "--delete-replaced")
	if _, inspectError := os.Stat(filepath.Join(dataDirectory, "replaced-data")); exitCode != 0 || !errors.Is(inspectError, os.ErrNotExist) ||
		!strings.Contains(message, "couldn't write into the hub's audit log that the replaced data is deleted") {
		test.Errorf("exit code %d, and the replaced data: %v; want 0 and none, and a warning:\n%s", exitCode, inspectError, message)
	}
}

// interruptRestore makes the data folder that of a restore whose last step was interrupted.
func interruptRestore(test *testing.T, dataDirectory string) {
	test.Helper()
	if renameError := os.Rename(filepath.Join(dataDirectory, "restore-awaiting-start.json"), filepath.Join(dataDirectory, "unfinished-restore.json")); renameError != nil {
		test.Fatal(renameError)
	}
}

// AC-11: a restore that was interrupted is finished first, which the command says, and then what was
// asked for is restored. The list changes nothing, and says that. Nothing is deleted then: the
// replaced data is another than the user may have seen.
func TestRestoreFinishesAnInterruptedOneFirst(test *testing.T) {
	test.Parallel()
	startedDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	markWith(test, startedDirectory, "old")
	backupName := backUpInto(test, startedDirectory, backupDirectory, "v0.1.0", backupTime, false)
	markWith(test, startedDirectory, "new")
	const finishedText = "An earlier restore was interrupted. It's finished now."
	for _, testCase := range []struct {
		argument, wantMark string
		wantExitCode       int
		wantText           string
	}{
		{backupName, "old", 0, finishedText},
		{"replaced-data", "new", 0, finishedText},
		{"unknown", "old", 1, finishedText + " elohim-hub restore: there is no backup with this name in the folder This lists the backups, or says what to do about the folder, with the same settings: elohim-hub restore Nothing else was changed."},
		{"--delete-replaced", "old", 1, finishedText + " elohim-hub restore: the restore that is finished now has replaced other data than before, so nothing was deleted This says what replaced-data is now, with the same settings: elohim-hub restore"},
	} {
		test.Run(testCase.argument, func(test *testing.T) {
			dataDirectory := copyDataDirectory(test, startedDirectory)
			mustRestore(test, dataDirectory, backupDirectory, backupName)
			interruptRestore(test, dataDirectory)

			filesBefore := everythingIn(test, dataDirectory)
			exitCode, printed, _ := runRestoreCommand(test, dataDirectory, backupDirectory, "")
			if exitCode != 0 || !strings.Contains(printed, "A restore is under way, or was interrupted.") || strings.Contains(printed, "The data that the last restore replaced:") {
				test.Errorf("exit code %d, and the list is\n%s\nwant 0, that a restore was interrupted, and no replaced data", exitCode, printed)
			}
			if files := everythingIn(test, dataDirectory); !maps.Equal(files, filesBefore) {
				test.Errorf("the list has changed something: the data folder has %v, want %v", files, filesBefore)
			}

			exitCode, _, message := runRestoreCommand(test, dataDirectory, backupDirectory, "", testCase.argument)
			if exitCode != testCase.wantExitCode || singleSpaced(message) != testCase.wantText {
				test.Errorf("exit code %d, and the command says\n%s\nwant %d and\n%s", exitCode, message, testCase.wantExitCode, testCase.wantText)
			}
			checkMark(test, dataDirectory, testCase.wantMark)
			if names := fileNames(test, dataDirectory); !strings.Contains(names, "replaced-data") || strings.Contains(names, "unfinished-restore.json") {
				test.Errorf("the data folder has\n%s\nwant the replaced data and no unfinished restore", names)
			}
			checkHubStarts(test, dataDirectory)
		})
	}
}

// Decision "Until the seal fits, everything read is untrusted": no file in the folder of the backups
// gets a character to the terminal that isn't an ordinary one, neither by its name nor by its
// manifest.
func TestRestoreListShowsNoControlCharacters(test *testing.T) {
	test.Parallel()
	dataDirectory, backupDirectory := newEmptyDirectory(test), test.TempDir()
	const goodName = "elohim-backup-20261220T184000Z-v0.1.0.tar"
	manifest := func(version, createdAt, keyID string) string {
		return fmt.Sprintf(`{"formatVersion":1,"hubVersion":"%s","createdAt":"%s","masterKeyId":"%s","databases":[{"name":"elohim.db","size":1,"schemaVersion":1},{"name":"audit.db","size":1,"schemaVersion":1}]}`,
			version, createdAt, keyID)
	}
	const goodTime, goodKeyID = "2026-12-20T18:40:00Z", "0123456789abcdef"
	writeClaimedBackup(test, backupDirectory, goodName, manifest("v0.1.0", goodTime, goodKeyID), 0)
	for name, manifestText := range map[string]string{
		"elohim-backup-20261220T184000Z-v0.1.0\x1b[2J.tar": manifest(`v0.1.0\u001b[2J`, goodTime, goodKeyID),
		"elohim-backup-20261220T184000Z-v0.1.1.tar\n":      manifest("v0.1.1", goodTime, goodKeyID),
		"elohim-backup-20261220T184000Z-v0.1.2.tar":        manifest("v0.1.2", goodTime, `0123456789\u001b[2J`),
		"elohim-backup-20261220T184000Z-v0.1.3\u202e.tar":  manifest(`v0.1.3\u202e`, goodTime, goodKeyID),
		"elohim-backup-20261220T184000Z-v0.1.4.tar":        manifest("v0.1.4", `2026-12-20T18:40:00Z\u001b[2J`, goodKeyID),
		"elohim-backup-20261220T184000Z-v0.1.5.tar":        manifest(`v0.1.5\r`, goodTime, goodKeyID),
	} {
		writeClaimedBackup(test, backupDirectory, name, manifestText, 0)
	}
	exitCode, printed, message := runRestoreCommand(test, dataDirectory, backupDirectory, "")
	if exitCode != 0 || strings.Count(printed, "elohim-backup-") != 1 || !strings.Contains(printed, goodName) {
		test.Errorf("exit code %d, and the list is\n%q\nwant 0 and only %s", exitCode, printed+message, goodName)
	}
	for _, character := range printed + message {
		if character != '\n' && !unicode.IsPrint(character) {
			test.Errorf("the output has the character %q", character)
		}
	}
}

// The last guard in front of the terminal, for what a check of a text may miss.
func TestPrintable(test *testing.T) {
	const text = "a \x1b[31mred\x1b[0m line\r\n\tand \u202eanother\u200b, 7 °C, \x9b2J\x00"
	const want = "a ?[31mred?[0m line?\n?and ?another?, 7 °C, \uFFFD2J?" // a byte that isn't UTF-8 becomes the character for that
	if printed := printable(text); printed != want {
		test.Errorf("%q becomes %q, want %q", text, printed, want)
	}
}

// AC-7: a restore whose message can't be printed says that the data is restored all the same.
func TestARestoreThatCannotBePrinted(test *testing.T) {
	test.Parallel()
	dataDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	backupName := backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime, false)
	reader, writer, pipeError := os.Pipe()
	if pipeError != nil {
		test.Fatal(pipeError)
	}
	if closeError := reader.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	command := newRestoreCommand(test, dataDirectory, backupDirectory, backupName)
	var standardError bytes.Buffer
	command.Stdout, command.Stderr = writer, &standardError
	runError := command.Run()
	if closeError := writer.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	if command.ProcessState.ExitCode() != 1 || !strings.Contains(standardError.String(), "the data is restored, but printing that failed: write /dev/stdout: broken pipe") {
		test.Errorf("the command ends with %v and says\n%s", runError, &standardError)
	}
	if _, inspectError := os.Stat(filepath.Join(dataDirectory, "replaced-data")); inspectError != nil {
		test.Errorf("nothing was restored: %v", inspectError)
	}
}
