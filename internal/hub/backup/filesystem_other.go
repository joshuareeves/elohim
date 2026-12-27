//go:build !linux

package backup

import "errors"

// The hub runs on Linux only. These let its packages build elsewhere.

func checkFreeSpace(_ string, _, _ int64) error { return errors.ErrUnsupported }

func measureFreeSpace(_ string) (freeSize int64, isKnown bool, measureError error) {
	return 0, false, errors.ErrUnsupported
}

func checkWritable(_ string) error { return errors.ErrUnsupported }

func (use *folderUse) openOrdinaryFile(_ string) (*pathlessFile, error) {
	return nil, errors.ErrUnsupported
}
