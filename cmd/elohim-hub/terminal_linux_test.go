package main

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// openTerminal opens a new terminal: the side of its user, and the side of a program.
func openTerminal(test *testing.T) (userSide, programSide *os.File) {
	test.Helper()
	userSide, openError := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if openError != nil {
		test.Fatal(openError)
	}
	descriptor := int(userSide.Fd()) //nolint:gosec // G115: a file descriptor fits
	if unlockError := unix.IoctlSetPointerInt(descriptor, unix.TIOCSPTLCK, 0); unlockError != nil {
		test.Fatal(unlockError)
	}
	terminalNumber, numberError := unix.IoctlGetInt(descriptor, unix.TIOCGPTN)
	if numberError != nil {
		test.Fatal(numberError)
	}
	programSide, openError = os.OpenFile(fmt.Sprintf("/dev/pts/%d", terminalNumber), os.O_RDWR|unix.O_NOCTTY, 0)
	if openError != nil {
		test.Fatal(openError)
	}
	return userSide, programSide
}

// giveTerminal has command start with its standard input as the terminal that its signals come
// from, such as that of Ctrl-C.
func giveTerminal(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
}

// showsInput reports whether a terminal shows what is typed.
func showsInput(test *testing.T, programSide *os.File) bool {
	test.Helper()
	settings, readError := unix.IoctlGetTermios(int(programSide.Fd()), unix.TCGETS) //nolint:gosec // G115: a file descriptor fits
	if readError != nil {
		test.Fatal(readError)
	}
	return settings.Lflag&unix.ECHO != 0
}

// unreadSize returns how many characters were typed that no program has read.
func unreadSize(test *testing.T, programSide *os.File) int {
	test.Helper()
	size, readError := unix.IoctlGetInt(int(programSide.Fd()), unix.TIOCINQ) //nolint:gosec // G115: a file descriptor fits
	if readError != nil {
		test.Fatal(readError)
	}
	return size
}
