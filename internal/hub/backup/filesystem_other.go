//go:build !linux

package backup

import "errors"

// The hub runs on Linux only. These let its packages build elsewhere.

func checkFreeSpace(_ string, _, _ int64) error { return errors.ErrUnsupported }

func openOrdinaryFile(_ string) (*pathlessFile, error) { return nil, errors.ErrUnsupported }
