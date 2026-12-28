package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// inputCheckInterval is how often waitForInput looks whether it is to stop.
const inputCheckInterval = 100 * time.Millisecond

// hideInput keeps a terminal from showing what is typed, until show is called. isTerminal is false
// for anything else, such as a pipe, of which nothing shows anyway.
func hideInput(input *os.File) (show func() error, isTerminal bool, hideError error) {
	descriptor := int(input.Fd()) //nolint:gosec // G115: a file descriptor fits
	settings, readError := unix.IoctlGetTermios(descriptor, unix.TCGETS)
	if errors.Is(readError, unix.ENOTTY) {
		return nil, false, nil
	}
	if readError != nil {
		return nil, false, fmt.Errorf("reading the terminal's settings: %w", readError)
	}
	hiddenSettings := *settings
	hiddenSettings.Lflag &^= unix.ECHO | unix.ECHONL
	if changeError := unix.IoctlSetTermios(descriptor, unix.TCSETS, &hiddenSettings); changeError != nil {
		return nil, false, fmt.Errorf("keeping the terminal from showing what is typed: %w", changeError)
	}
	return func() error {
		// It also drops what was typed and not read: with a key that was pasted in several lines,
		// the rest would go to the shell, and be shown.
		if changeError := unix.IoctlSetTermios(descriptor, unix.TCSETSF, settings); changeError != nil {
			return fmt.Errorf("having the terminal show again what is typed: %w", changeError)
		}
		return nil
	}, true, nil
}

// waitForInput waits until a read of input doesn't have to wait, or returns ctx's error.
func waitForInput(ctx context.Context, input *os.File) error {
	watched := []unix.PollFd{{Fd: int32(input.Fd()), Events: unix.POLLIN}} //nolint:gosec // G115: a file descriptor fits
	for {
		if contextError := ctx.Err(); contextError != nil {
			return fmt.Errorf("waiting for input: %w", contextError)
		}
		readyCount, waitError := unix.Poll(watched, int(inputCheckInterval.Milliseconds()))
		// A signal can come in between, which is when ctx may have ended.
		if waitError != nil && !errors.Is(waitError, unix.EINTR) {
			return fmt.Errorf("waiting for input: %w", waitError)
		}
		if readyCount > 0 {
			return nil
		}
	}
}
