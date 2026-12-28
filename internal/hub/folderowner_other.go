//go:build !linux

package hub

import "io/fs"

// ownerOf lets the package build elsewhere. The hub runs on Linux only.
func ownerOf(_ fs.FileInfo) (userID int, isKnown bool) { return 0, false }
