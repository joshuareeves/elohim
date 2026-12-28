package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/restore"
)

// Tests for spec m2/backup, ACs 7, 9 and 11: what "restore" says in states that a test of the whole
// command can't bring about, or only slowly.

// commandInContainer returns a run of "restore" in the hub's container, or outside it, and what it
// writes to standard error.
func commandInContainer(isInContainer bool) (command *restoreCommand, standardError *bytes.Buffer) {
	standardError = &bytes.Buffer{}
	return &restoreCommand{config: hub.RestoreConfig{Hub: hub.Config{InContainer: isInContainer}}, standardOutput: &bytes.Buffer{}, standardError: standardError}, standardError
}

// AC-7, decision "The state of the folder has a text of its own": without a list of the backups, the
// command says why, and never that there are none. Only without a folder is that no fault.
func TestRestoreListSaysWhyThereIsNoList(test *testing.T) {
	for _, testCase := range []struct {
		name          string
		view          backup.View
		isInContainer bool
		wantComplete  bool
		wantText      string
	}{
		{"unanswered", backup.View{State: backup.StateUnanswered}, false, false,
			"The folder of the backups doesn't answer. If it's on a share, check that the share can be reached. If its disk was asleep, try again."},
		{"too slow", backup.View{State: backup.StateUsable, IsListingOld: true}, false, false,
			"The folder of the backups is too slow to list what is in it. A backup whose name you know can still be restored."},
		{"too slow and can only be read", backup.View{State: backup.StateReadOnly, IsListingOld: true}, false, false,
			"The folder of the backups is too slow to list what is in it. A backup whose name you know can still be restored."},
		{"unreadable", backup.View{State: backup.StateUnreadable, Reason: errors.New("input/output error")}, false, false,
			"The folder of the backups can't be read: input/output error."},
		{"no right to read", backup.View{State: backup.StateUnreadable, Reason: fs.ErrPermission}, true, false,
			fmt.Sprintf("The folder of the backups can't be read: permission denied. The user with the number %d has to be allowed to read it.", os.Geteuid())},
		{"missing in the container", backup.View{State: backup.StateMissing}, true, false,
			`The folder "backups" is missing in the folder of the machine that compose.yaml names for the backups, so usually /mnt/elohim/backups. If the backups are on another disk or a share, mount that there.`},
		{"not set up in the container", backup.View{State: backup.StateNotSetUp}, true, true,
			"No folder for backups is set up. In compose.yaml, take away the # in front of the line with /var/lib/elohim-hub-backup."},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			command, _ := commandInContainer(testCase.isInContainer)
			text, isComplete := command.listText(hub.Restorable{Folder: testCase.view})
			if singleSpaced(text) != testCase.wantText || isComplete != testCase.wantComplete {
				test.Errorf("complete: %t, want %t, and the list is\n%s\nwant\n%s", isComplete, testCase.wantComplete, text, testCase.wantText)
			}
		})
	}
}

// Decision "If the key is a Docker secret": after a restore the command says to keep the old key, but
// only if the key file is mounted and data was replaced.
func TestRestoreSaysToKeepAMountedKey(test *testing.T) {
	const keepText = "docker compose run --rm elohim-hub restore replaced-data It needs the master key that the hub had then. " +
		"If you put another one in its place for this restore, keep the old one for as long as this data."
	replacedData := &restore.ReplacedData{ReplacedAt: backupTime, Size: 3 << 20}
	command, _ := commandInContainer(true)
	for _, testCase := range []struct {
		name      string
		restored  hub.RestoredData
		wantsText bool
	}{
		{"mounted", hub.RestoredData{ReplacedData: replacedData, IsKeyFileMounted: true}, true},
		{"not mounted", hub.RestoredData{ReplacedData: replacedData}, false},
		{"nothing replaced", hub.RestoredData{IsKeyFileMounted: true}, false},
	} {
		if text := command.restoredText(testCase.restored); strings.Contains(singleSpaced(text), keepText) != testCase.wantsText || strings.Contains(text, "It needs the master key") != testCase.wantsText {
			test.Errorf("%s: the command says\n%s\nwant that the old key is to be kept: %t", testCase.name, text, testCase.wantsText)
		}
	}
}

// AC-7, AC-11: what the command says when it fails has all of the error, also what is joined to the
// one that the advice is for. It says that nothing was changed unless a restore counts already.
func TestRestoreFailureTexts(test *testing.T) {
	removeError := errors.New("deleting what was read: input/output error")
	const listAdvice = "This lists the backups, or says what to do about the folder"
	for _, testCase := range []struct {
		name          string
		failure       error
		isInContainer bool
		want          string
	}{
		{"interrupted", errors.Join(context.Canceled, removeError), false,
			"it was interrupted: context canceled deleting what was read: input/output error Nothing was changed."},
		{"in use", errors.Join(restore.ErrInUse, removeError), false,
			"a hub is running with this data folder, or a restore is under way in it deleting what was read: input/output error Stop the hub first. Nothing was changed."},
		{"in use in the container", restore.ErrInUse, true,
			"a hub is running with this data folder, or a restore is under way in it Stop the hub first: docker compose stop Nothing was changed."},
		{"in use while finishing", fmt.Errorf("%w: %w", restore.ErrUnfinished, restore.ErrInUse), false,
			"the restore isn't finished yet; the next start of the hub finishes it: a hub is running with this data folder, or a restore is under way in it Stop the hub first."},
		{"an unusable folder", fmt.Errorf("%w: it is missing", backup.ErrUnusable), false,
			"the folder of the backups can't be used: it is missing " + listAdvice + ", with the same settings: elohim-hub restore Nothing was changed."},
		{"an unusable folder in the container", fmt.Errorf("%w: it is missing", backup.ErrUnusable), true,
			"the folder of the backups can't be used: it is missing " + listAdvice + ": docker compose run --rm elohim-hub restore Nothing was changed."},
		{"a folder that stops answering", backup.ErrUnanswered, false, backup.ErrUnanswered.Error() + " Nothing was changed."},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			command, standardError := commandInContainer(testCase.isInContainer)
			exitCode := command.reportFailure(testCase.failure)
			if message := singleSpaced(standardError.String()); exitCode != 1 || message != "elohim-hub restore: "+testCase.want {
				test.Errorf("exit code %d, and the command says\n%s\nwant 1 and\n%s", exitCode, standardError, testCase.want)
			}
		})
	}
}

// The decision "When the disk is short of space": the reason has all of the error, also what is
// joined to the one about the space.
func TestRestoreWithoutTheSpaceShowsEveryError(test *testing.T) {
	test.Parallel()
	dataDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	mustRestore(test, dataDirectory, backupDirectory, backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime.Add(time.Hour), false))
	command, standardError := commandInContainer(false)
	command.config = hub.RestoreConfig{Name: writeHugeBackup(test, dataDirectory, backupDirectory), Hub: hub.Config{
		DataDirectory: dataDirectory, MasterKeyFile: filepath.Join(dataDirectory, "master.key"), BackupDirectory: backupDirectory, MountTable: "/proc/self/mountinfo", BlockDevices: "/sys/dev/block",
	}}
	_, restoreError := hub.RestoreData(context.Background(), command.config, command, slog.New(slog.DiscardHandler))
	if _, isWithoutSpace := errors.AsType[*restore.NoSpaceError](restoreError); !isWithoutSpace {
		test.Fatalf("the error is %v, want a NoSpaceError", restoreError)
	}

	command.reportFailure(errors.Join(restoreError, errors.New("deleting what was read: input/output error")))

	if message := singleSpaced(standardError.String()); !strings.Contains(message, "that have to stay free deleting what was read: input/output error The data that the last restore replaced takes up ") {
		test.Errorf("the command says\n%s\nwant the space and what couldn't be deleted", standardError)
	}
}

// AC-11, decisions "Replaced data with a damaged note" and "If the disk is short of space and the
// replaced data has a damaged note": the list says that the hub can't use the data, and ends with 1.
// The advice about the space names the folder to delete by hand, and not the command, which refuses.
// Then it has deleted nothing, and the audit log doesn't say that it has.
func TestRestoreWithADamagedNote(test *testing.T) {
	test.Parallel()
	restoredDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	mustRestore(test, restoredDirectory, backupDirectory, backUpInto(test, restoredDirectory, backupDirectory, "v0.1.0", backupTime.Add(time.Hour), false))
	hugeName := writeHugeBackup(test, restoredDirectory, backupDirectory)
	const outdatedName = "outdated-data-abcdefghijklmnopqrstuvwxyz"
	for _, testCase := range []struct {
		folderName string
		// wantListed is whether the replaced data is in the list: its own note is whole.
		wantListed bool
	}{{restore.ReplacedDataName, false}, {outdatedName, true}} {
		test.Run(testCase.folderName, func(test *testing.T) {
			dataDirectory := newEmptyDirectory(test)
			if copyError := os.CopyFS(dataDirectory, os.DirFS(restoredDirectory)); copyError != nil {
				test.Fatal(copyError)
			}
			damagedFolder := filepath.Join(dataDirectory, testCase.folderName)
			createError := os.MkdirAll(damagedFolder, 0o700)
			keyError := os.Chmod(filepath.Join(dataDirectory, "master.key"), 0o600) // os.CopyFS lets others read its copies
			if prepareError := errors.Join(createError, keyError, os.WriteFile(filepath.Join(damagedFolder, "replaced.json"), []byte("damaged"), 0o600)); prepareError != nil {
				test.Fatal(prepareError)
			}
			damageText := fmt.Sprintf("the replaced data in the folder %s can be neither restored nor deleted by the hub; delete this folder in the data folder by hand: its file replaced.json is damaged", testCase.folderName)
			filesBefore := everythingIn(test, dataDirectory)

			exitCode, printed, _ := runRestoreCommand(test, dataDirectory, backupDirectory, "")
			if isListed := strings.Contains(printed, "The data that the last restore replaced:"); isListed != testCase.wantListed || (exitCode == 0) != testCase.wantListed ||
				strings.Contains(singleSpaced(printed), "The hub can't use the data that the last restore replaced: "+damageText) == testCase.wantListed {
				test.Errorf("exit code %d, and the list is\n%s\nwant the replaced data in it: %t", exitCode, printed, testCase.wantListed)
			}
			exitCode, _, message := runRestoreCommand(test, dataDirectory, backupDirectory, "", hugeName)
			if exitCode != 1 || !strings.Contains(singleSpaced(message), "This command can't delete it: "+damageText) || strings.Contains(message, "--delete-replaced") ||
				!strings.Contains(singleSpaced(message), singleSpaced(lastWorkingWarning)) {
				test.Errorf("without the space: exit code %d, and the command says\n%s\nwant 1, the warning, and to delete %s by hand", exitCode, message, testCase.folderName)
			}
			exitCode, printed, message = runRestoreCommand(test, dataDirectory, backupDirectory, "", "--delete-replaced")
			if exitCode != 1 || printed != "" || !strings.Contains(message, damageText) {
				test.Errorf("deleting: exit code %d, and the command says\n%s\nwant 1 and that it can't delete the data", exitCode, printed+message)
			}
			if files := everythingIn(test, dataDirectory); !maps.Equal(files, filesBefore) {
				test.Errorf("something has changed: the data folder has %v, want %v", files, filesBefore)
			}
			if deletions := auditRecordsOf(test, dataDirectory, "replaced_data.deleted"); len(deletions) != 0 {
				test.Errorf("the audit log has %+v, want no deletion", deletions)
			}
		})
	}
}

// AC-11: if the hub had no usable key when its data was replaced, nobody can tell which one that data
// needs. The command says so when it asks for it.
func TestRestoreReplacedDataWithAnUnknownKey(test *testing.T) {
	test.Parallel()
	dataDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	markWith(test, dataDirectory, "replaced")
	backupName, keyLine := backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime, false), masterKeyLine(test, dataDirectory)
	for _, step := range []struct{ name, wantText string }{
		{backupName, "This data needs the master key with the ID " + hubKey(test, dataDirectory).MasterKeyID()},
		{restore.ReplacedDataName, "The hub had no usable master key when this data was replaced, so it isn't known which one the data needs. The hub's next start checks the one that you give. The key is read from standard input."},
	} {
		if removeError := os.Remove(filepath.Join(dataDirectory, "master.key")); removeError != nil {
			test.Fatal(removeError)
		}
		exitCode, _, message := runRestoreCommand(test, dataDirectory, backupDirectory, keyLine, step.name)
		if exitCode != 0 || !strings.HasPrefix(singleSpaced(message), step.wantText) {
			test.Errorf("restoring %s: exit code %d, and the command says\n%s\nwant 0 and\n%s", step.name, exitCode, message, step.wantText)
		}
	}
	checkMark(test, dataDirectory, "replaced")
	checkHubStarts(test, dataDirectory)
}

// Decision "With -T, Docker doesn't let the command hide what is typed": the help and the message about
// standard input say that a key typed there is shown, and how the command asks for it hidden.
func TestRestoreWarnsOfAKeyThatIsShown(test *testing.T) {
	for _, arguments := range [][]string{{"-help"}, {"restore", "-help"}} {
		var standardOutput, standardError bytes.Buffer
		run(context.Background(), arguments, func(string) string { return "" }, &standardOutput, &standardError)
		if help := singleSpaced(standardOutput.String() + standardError.String()); !strings.Contains(help, "asks for it and doesn't show it.") || !strings.Contains(help, "Don't type the key then: with -T, what you type is shown.") {
			test.Errorf("%q gives\n%s\nwant that a key typed with -T is shown", arguments, help)
		}
	}
	for _, testCase := range []struct {
		isInContainer          bool
		wantSource, wantAdvice string
	}{
		{true, "The key is read from standard input. With -T, a key that you type is shown. Without -T, this command asks for it and doesn't show it.",
			"no master key was given: run this in a terminal without -T, or give the key in a file or a pipe on standard input"},
		{false, "The key is read from standard input. If you type it, it can be shown.",
			"no master key was given: run this in a terminal, or give the key in a file or a pipe on standard input"},
	} {
		command, standardError := commandInContainer(testCase.isInContainer)
		command.standardInput = openNothing(test)
		_, askError := command.AskForMasterKey(context.Background(), "0123456789abcdef")
		if !strings.HasSuffix(singleSpaced(standardError.String()), testCase.wantSource) || askError == nil || askError.Error() != testCase.wantAdvice {
			test.Errorf("in the container: %t: the command says\n%s\nand the error is %v, want\n%s\nand %s", testCase.isInContainer, standardError, askError, testCase.wantSource, testCase.wantAdvice)
		}
	}
}

// openNothing returns an input that isn't a terminal and has nothing in it.
func openNothing(test *testing.T) *os.File {
	test.Helper()
	input, openError := os.Open(os.DevNull)
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := input.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	return input
}

// Decision "If the command's output can't be written": a deletion goes on to its end, and the command
// says on standard error that it's done. A list that can't be written, or made, is an error too.
func TestRestoreOutputThatCannotBeWritten(test *testing.T) {
	test.Parallel()
	dataDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	mustRestore(test, dataDirectory, backupDirectory, backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime, false))
	const failureText = "no space left on device" // failingWriter's
	for _, testCase := range []struct {
		arguments []string
		want      string
	}{
		{nil, "elohim-hub restore: printing the list: " + failureText},
		{[]string{"--delete-replaced"}, "elohim-hub restore: the replaced data is deleted, but printing that failed: " + failureText},
		{[]string{"--data-dir", filepath.Join(dataDirectory, "missing")}, "elohim-hub restore: ELOHIM_DATA_DIR (--data-dir) " + filepath.Join(dataDirectory, "missing") + " doesn't exist"},
	} {
		var standardError bytes.Buffer
		arguments := append([]string{"restore", "--data-dir", dataDirectory, "--backup-dir", backupDirectory}, testCase.arguments...)
		exitCode := run(context.Background(), arguments, func(string) string { return "" }, failingWriter{}, &standardError)
		if exitCode != 1 || !strings.HasPrefix(standardError.String(), testCase.want) {
			test.Errorf("%q: exit code %d, and the command says\n%s\nwant 1 and\n%s", testCase.arguments, exitCode, &standardError, testCase.want)
		}
	}
	if _, inspectError := os.Stat(filepath.Join(dataDirectory, restore.ReplacedDataName)); !errors.Is(inspectError, os.ErrNotExist) {
		test.Errorf("the replaced data: %v, want none", inspectError)
	}
}
