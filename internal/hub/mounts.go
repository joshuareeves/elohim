package hub

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// mount is one line of Linux's mount table (proc_pid_mountinfo(5)).
type mount struct {
	// device is the number of the file system's device, and root the folder or the file
	// of that file system that is mounted.
	device, root string
	// point is where it is mounted.
	point string
	// fileSystem is the kind of the file system.
	fileSystem string
}

// unnamedVolumePattern matches the root of a mount that is a Docker volume without a
// name, for which Docker makes up 64 hexadecimal characters. What is in front depends on
// the machine: the root is relative to its file system, so it's the whole path of
// Docker's volumes, a part of it, or nothing if a disk is mounted right there.
var unnamedVolumePattern = regexp.MustCompile(`/[0-9a-f]{64}/_data(/|$)`)

// mountTableEscapes are the characters that Linux writes as octal numbers in its
// mount table.
var mountTableEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

// parseMounts reads Linux's mount table.
func parseMounts(mountTable string) ([]mount, error) {
	lines := strings.Split(strings.TrimSpace(mountTable), "\n")
	mounts := make([]mount, 0, len(lines))
	for _, line := range lines {
		// Between the two parts is a number of optional fields that nothing here needs.
		mountPart, fileSystemPart, hasBoth := strings.Cut(line, " - ")
		mountFields, fileSystemFields := strings.Fields(mountPart), strings.Fields(fileSystemPart)
		if !hasBoth || len(mountFields) < 6 || len(fileSystemFields) < 1 {
			return nil, fmt.Errorf("a line isn't in the form of Linux's mount table: %q", line)
		}
		mounts = append(mounts, mount{
			device: mountFields[2], root: mountTableEscapes.Replace(mountFields[3]), point: mountTableEscapes.Replace(mountFields[4]),
			fileSystem: fileSystemFields[0],
		})
	}
	return mounts, nil
}

// mountOf returns the mount that holds path, an absolute path without symbolic links.
func mountOf(mounts []mount, path string) (mount, error) {
	var holder mount
	for _, candidate := range mounts {
		// Of two at the same point, the later one hides the other.
		if isWithin(path, candidate.point) && len(candidate.point) >= len(holder.point) {
			holder = candidate
		}
	}
	if holder.point == "" {
		return mount{}, fmt.Errorf("no mount holds %s", path)
	}
	return holder, nil
}

// lossReason says why what is written to the mount is lost with the container, or is
// "" for a volume with a name or a folder of the machine.
func (mount mount) lossReason() string {
	switch {
	case mount.point == "/":
		return "lies inside the container, which the next update replaces"
	case mount.isInMemory():
		return "lies in memory, which a restart empties"
	case unnamedVolumePattern.MatchString(mount.root):
		return "lies on a volume without a name, which docker compose down and up replace with an empty one"
	}
	return ""
}

func (mount mount) isInMemory() bool {
	return mount.fileSystem == "tmpfs" || mount.fileSystem == "ramfs"
}

// isWithin reports whether path is folder or lies in it. Both are absolute.
func isWithin(path, folder string) bool {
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
