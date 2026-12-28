package main

import (
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// masterKeyPrompt is what "restore" shows when it waits for the key.
const masterKeyPrompt = "Master key: "

// terminalRun is a program that runs in a terminal of the test's own.
type terminalRun struct {
	// userSide is what the user of the terminal types into, and programSide is the terminal as
	// the program has it.
	userSide, programSide *os.File
	// shown is everything that the terminal has shown.
	shown   *processOutput
	command *ownedCommand
}

// ownedCommand is a program that has ended by the end of its test, whatever happens there.
type ownedCommand struct {
	// ended is closed once the program has ended, and endError says how. It's only to be read then.
	ended    chan struct{}
	endError error
}

// startOwned starts command. The test's cleanup kills it, unless it has ended, and waits for that.
func startOwned(test *testing.T, command *exec.Cmd) *ownedCommand {
	test.Helper()
	if startError := command.Start(); startError != nil {
		test.Fatal(startError)
	}
	owned := &ownedCommand{ended: make(chan struct{})}
	go func() {
		defer close(owned.ended)
		owned.endError = command.Wait()
	}()
	test.Cleanup(func() {
		_ = command.Process.Kill() // it has ended, unless the test has failed
		<-owned.ended
	})
	return owned
}

// startInTerminal starts command with a terminal as its input and both outputs.
func startInTerminal(test *testing.T, command *exec.Cmd) *terminalRun {
	test.Helper()
	run := &terminalRun{shown: &processOutput{}}
	run.userSide, run.programSide = openTerminal(test)
	readingEnded := make(chan struct{})
	go func() {
		defer close(readingEnded)
		_, _ = io.Copy(run.shown, run.userSide) // it ends with an error once both sides are closed
	}()
	test.Cleanup(func() {
		// The program has ended by now. Whoever reads the other side ends only then.
		if closeError := run.programSide.Close(); closeError != nil {
			test.Error(closeError)
		}
		<-readingEnded
		if closeError := run.userSide.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	command.Stdin, command.Stdout, command.Stderr = run.programSide, run.programSide, run.programSide
	giveTerminal(command)
	run.command = startOwned(test, command)
	return run
}

// waitFor waits until the terminal shows text.
func (run *terminalRun) waitFor(test *testing.T, text string) {
	test.Helper()
	for deadline := time.Now().Add(time.Minute); !strings.Contains(run.shown.String(), text); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			test.Fatalf("the terminal shows\n%s\nwant %q in it", run.shown, text)
		}
	}
}

// write types text.
func (run *terminalRun) write(test *testing.T, text string) {
	test.Helper()
	if _, writeError := run.userSide.WriteString(text); writeError != nil {
		test.Fatal(writeError)
	}
}

// waitForEnd waits until the program has ended, and returns how.
func (run *terminalRun) waitForEnd(test *testing.T) error {
	test.Helper()
	select {
	case <-run.command.ended:
		return run.command.endError
	case <-time.After(time.Minute):
		test.Fatalf("the program doesn't end; the terminal shows\n%s", run.shown)
		return nil
	}
}
