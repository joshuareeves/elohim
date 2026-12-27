//go:build !linux

package restore

import (
	"errors"
	"os"
)

// The hub runs on Linux only. These let its packages build elsewhere.

func tryLock(_ *os.File, _ bool) error { return errors.ErrUnsupported }

func isOpenInSQLite(_ string) (isOpen bool, checkError error) { return false, errors.ErrUnsupported }

func isMounted(_ string) (bool, error) { return false, errors.ErrUnsupported }
