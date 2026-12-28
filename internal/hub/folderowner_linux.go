package hub

import (
	"io/fs"
	"syscall"
)

// ownerOf returns the number of the user that a file or folder belongs to, by what os.Stat says.
func ownerOf(details fs.FileInfo) (userID int, isKnown bool) {
	linuxDetails, isLinux := details.Sys().(*syscall.Stat_t)
	if !isLinux {
		return 0, false
	}
	return int(linuxDetails.Uid), true
}
