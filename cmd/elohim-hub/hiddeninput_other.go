//go:build !linux

package main

import (
	"context"
	"errors"
	"os"
)

// The hub runs on Linux only. These let it build elsewhere.

func hideInput(_ *os.File) (show func() error, isTerminal bool, hideError error) {
	return nil, false, errors.ErrUnsupported
}

func waitForInput(_ context.Context, _ *os.File) error { return errors.ErrUnsupported }
