// Package mounts reads from Linux's mount table on what a path lies: which file system,
// and which device.
package mounts

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Mount is one line of Linux's mount table (proc_pid_mountinfo(5)).
type Mount struct {
	// Device is the number of the file system's device, as in 8:17, and Root the folder or
	// the file of that file system that is mounted.
	Device, Root string
	// Point is where it is mounted.
	Point string
	// FileSystem is the kind of the file system.
	FileSystem string
}

// unnamedVolumePattern matches the root of a mount that is a Docker volume without a
// name, for which Docker makes up 64 hexadecimal characters. What is in front depends on
// the machine: the root is relative to its file system, so it's the whole path of
// Docker's volumes, a part of it, or nothing if a disk is mounted right there.
var unnamedVolumePattern = regexp.MustCompile(`/[0-9a-f]{64}/_data(/|$)`)

// mountTableEscapes are the characters that Linux writes as octal numbers in its
// mount table.
var mountTableEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

// Parse reads the text of Linux's mount table, for Holding. The mounts are in the order of
// the table, by which Holding tells which of two at the same point hides the other. A line in
// another form fails all of it. The error quotes that line, which has paths in it.
func Parse(mountTable string) ([]Mount, error) {
	lines := strings.Split(strings.TrimSpace(mountTable), "\n")
	mounts := make([]Mount, 0, len(lines))
	for _, line := range lines {
		// Between the two parts is a number of optional fields that nothing here needs.
		mountPart, fileSystemPart, hasBoth := strings.Cut(line, " - ")
		mountFields, fileSystemFields := strings.Fields(mountPart), strings.Fields(fileSystemPart)
		if !hasBoth || len(mountFields) < 6 || len(fileSystemFields) < 1 {
			return nil, fmt.Errorf("a line isn't in the form of Linux's mount table: %q", line)
		}
		mounts = append(mounts, Mount{
			Device: mountFields[2], Root: mountTableEscapes.Replace(mountFields[3]), Point: mountTableEscapes.Replace(mountFields[4]),
			FileSystem: fileSystemFields[0],
		})
	}
	return mounts, nil
}

// Holding returns the mount that path, an absolute one, lies on or, if there is nothing at
// path yet, would lie on, and whether path is itself what is mounted. It follows symbolic
// links, for which it looks at what is there: on a share that hangs, it does too. mounts are
// those of Parse, in its order. It returns an error if a symbolic link can't be followed or if
// no mount holds path, and both name a path.
func Holding(mounts []Mount, path string) (holder Mount, isMounted bool, holderError error) {
	resolvedPath, resolveError := withoutSymbolicLinks(path)
	if resolveError != nil {
		return Mount{}, false, resolveError
	}
	holder, holderError = mountOf(mounts, resolvedPath)
	return holder, holder.Point == resolvedPath, holderError
}

// mountOf returns the mount that holds path, an absolute path without symbolic links.
func mountOf(mounts []Mount, path string) (Mount, error) {
	var holder Mount
	for _, candidate := range mounts {
		// Of two at the same point, the later one hides the other.
		if IsWithin(path, candidate.Point) && len(candidate.Point) >= len(holder.Point) {
			holder = candidate
		}
	}
	if holder.Point == "" {
		return Mount{}, fmt.Errorf("no mount holds %s", path)
	}
	return holder, nil
}

// LossReason says why what is written to the mount is lost with the container, or is
// "" for a volume with a name or a folder of the machine.
func (mount Mount) LossReason() string {
	switch {
	case mount.IsInContainer():
		return "lies inside the container, which the next update replaces"
	case mount.IsInMemory():
		return "lies in memory, which a restart empties"
	case unnamedVolumePattern.MatchString(mount.Root):
		return "lies on a volume without a name, which docker compose down and up replace with an empty one"
	}
	return ""
}

// IsInContainer reports whether the mount, one of a container's, is the container's own
// file system, so that nothing of the machine is mounted there.
func (mount Mount) IsInContainer() bool {
	return mount.Point == "/"
}

// IsInMemory reports whether what is written to the mount is only in the memory of the
// machine.
func (mount Mount) IsInMemory() bool {
	return mount.FileSystem == "tmpfs" || mount.FileSystem == "ramfs"
}

// IsWithin reports whether path is folder or lies in it. Both are absolute.
func IsWithin(path, folder string) bool {
	return path == folder || folder == "/" || strings.HasPrefix(path, folder+"/")
}

// withoutSymbolicLinks returns the absolute path with every symbolic link in it
// followed. What doesn't exist of it, or can't be looked into, stays as it is: memory that
// Docker mounts over a folder of the hub's image belongs to root.
func withoutSymbolicLinks(path string) (string, error) {
	resolvedPath, resolveError := filepath.EvalSymlinks(path)
	if errors.Is(resolveError, os.ErrNotExist) || errors.Is(resolveError, os.ErrPermission) {
		resolvedFolder, folderError := withoutSymbolicLinks(filepath.Dir(path))
		return filepath.Join(resolvedFolder, filepath.Base(path)), folderError
	}
	if resolveError != nil {
		return "", fmt.Errorf("following the symbolic links in %s: %w", path, resolveError)
	}
	return resolvedPath, nil
}
