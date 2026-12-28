//go:build !linux

package main

import (
	"os"
	"os/exec"
	"testing"
)

// The hub and its tests run on Linux only. These let the tests build elsewhere.

func openTerminal(test *testing.T) (userSide, programSide *os.File) {
	test.Helper()
	test.Fatal("only on Linux")
	return nil, nil
}

func giveTerminal(_ *exec.Cmd) {}
