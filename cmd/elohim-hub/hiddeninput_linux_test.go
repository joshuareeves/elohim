package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Tests for spec m2/backup, AC-9: the master key that is typed into a terminal.

// AC-9: in a terminal the command asks for the key without showing it. It takes one that is pasted
// with empty lines in front, and leaves nothing of what follows for the shell. Afterwards the
// terminal shows again what is typed.
func TestRestoreAsksForTheKeyInATerminal(test *testing.T) {
	test.Parallel()
	oldDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	markWith(test, oldDirectory, "of the old machine")
	backupName := backUpInto(test, oldDirectory, backupDirectory, "v0.1.0", backupTime, false)
	keyLine := masterKeyLine(test, oldDirectory)
	dataDirectory := newEmptyDirectory(test)

	run := startInTerminal(test, newRestoreCommand(test, dataDirectory, backupDirectory, backupName))
	run.waitFor(test, masterKeyPrompt)
	if showsInput(test, run.programSide) {
		test.Error("the terminal shows what is typed")
	}
	run.write(test, "\n  \n  "+keyLine+" \necho the-rest-of-the-paste\n")
	endError := run.waitForEnd(test)

	if endError != nil {
		test.Errorf("the command ends with %v and shows\n%s", endError, run.shown)
	}
	run.waitFor(test, "Start the hub now.")
	shown := run.shown.String()
	if _, key, _ := strings.Cut(keyLine, ":"); strings.Contains(shown, key[:10]) || strings.Contains(shown, "the-rest") {
		test.Error("the terminal has shown what was typed")
	}
	wantNeed := fmt.Sprintf("This data needs the master key with the ID %s, which the hub doesn't have. "+
		"Paste the whole line that you saved, which begins with elohim-master-key-v1:, and press Enter. It isn't shown. Master key: Master key: Master key: The hub's data is now that of", hubKey(test, oldDirectory).MasterKeyID())
	if !strings.HasPrefix(singleSpaced(shown), wantNeed) {
		test.Errorf("the terminal shows\n%s\nwant it to begin with\n%s", shown, wantNeed)
	}
	if size := unreadSize(test, run.programSide); size != 0 || !showsInput(test, run.programSide) {
		test.Errorf("%d characters are left for the shell, and the terminal shows what is typed: %t; want 0 and true", size, showsInput(test, run.programSide))
	}
	checkMark(test, dataDirectory, "of the old machine")
}

// AC-9: Ctrl-C at the prompt, or the end of the input, ends the command. The terminal shows again
// what is typed, and nothing was changed.
func TestLeavingTheKeyPromptChangesNothing(test *testing.T) {
	test.Parallel()
	oldDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	backupName := backUpInto(test, oldDirectory, backupDirectory, "v0.1.0", backupTime, false)
	for _, testCase := range []struct{ name, typed, wantText string }{
		{"Ctrl-C", "elohim-master\x03", "elohim-hub restore: it was interrupted"},
		{"Ctrl-D", "\x04", "elohim-hub restore: no master key was given"},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			dataDirectory := newEmptyDirectory(test)
			run := startInTerminal(test, newRestoreCommand(test, dataDirectory, backupDirectory, backupName))
			run.waitFor(test, masterKeyPrompt)

			run.write(test, testCase.typed)

			if endError := run.waitForEnd(test); endError == nil {
				test.Error("the command ends without an error")
			}
			run.waitFor(test, "Nothing was changed.")
			if shown := singleSpaced(run.shown.String()); !strings.Contains(shown, testCase.wantText) {
				test.Errorf("the terminal shows %q, want %q in it", shown, testCase.wantText)
			}
			if !showsInput(test, run.programSide) {
				test.Error("the terminal doesn't show any more what is typed")
			}
			if names := fileNames(test, dataDirectory); names != "hub.lock" {
				test.Errorf("the data folder has\n%s\nwant only the lock", names)
			}
		})
	}
}

// AC-9: a signal ends the command also while it waits for a key from a pipe that never brings one.
func TestASignalEndsTheWaitForAKeyFromAPipe(test *testing.T) {
	test.Parallel()
	oldDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	backupName := backUpInto(test, oldDirectory, backupDirectory, "v0.1.0", backupTime, false)
	reader, writer, pipeError := os.Pipe()
	if pipeError != nil {
		test.Fatal(pipeError)
	}
	test.Cleanup(func() {
		if closeError := errors.Join(reader.Close(), writer.Close()); closeError != nil {
			test.Error(closeError)
		}
	})
	command := newRestoreCommand(test, newEmptyDirectory(test), backupDirectory, backupName)
	var message processOutput
	command.Stdin, command.Stderr = reader, &message
	owned := startOwned(test, command)
	for deadline := time.Now().Add(time.Minute); !strings.Contains(message.String(), "read from standard input"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			test.Fatalf("the command doesn't ask for the key:\n%s", &message)
		}
	}
	if signalError := command.Process.Signal(syscall.SIGTERM); signalError != nil {
		test.Fatal(signalError)
	}
	select {
	case <-owned.ended:
	case <-time.After(time.Minute):
		test.Fatalf("the signal doesn't end the command, which says\n%s", &message)
	}
	if want := "it was interrupted: reading the master key: waiting for input: context canceled Nothing was changed."; command.ProcessState.ExitCode() != 1 || !strings.HasSuffix(singleSpaced(message.String()), want) {
		test.Errorf("exit code %d, and the command says\n%s\nwant 1 and %q", command.ProcessState.ExitCode(), &message, want)
	}
}

// AC-9: a key file that the hub's user can't read is a fault to correct, not a reason to ask for a
// key and replace the file.
func TestRestoreDoesNotReplaceAKeyFileThatItCannotRead(test *testing.T) {
	if os.Geteuid() == 0 {
		test.Skip("root can read every file")
	}
	dataDirectory, backupDirectory := startedDataDirectory(test), test.TempDir()
	backupName := backUpInto(test, dataDirectory, backupDirectory, "v0.1.0", backupTime, false)
	keyLine, keyFile := masterKeyLine(test, dataDirectory), filepath.Join(dataDirectory, "master.key")
	if modeError := os.Chmod(keyFile, 0); modeError != nil {
		test.Fatal(modeError)
	}
	exitCode, _, message := runRestoreCommand(test, dataDirectory, backupDirectory, keyLine, backupName)
	if exitCode != 1 || !strings.Contains(message, "permission denied") || strings.Contains(message, "This data needs") {
		test.Errorf("exit code %d, and the command says\n%s\nwant 1 and that it may not read the key", exitCode, message)
	}
}
