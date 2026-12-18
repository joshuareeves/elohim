package collector

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

// mountsPath lists the mounts as the host's first process sees them, with the
// host's paths, also when read from a container in the host's PID namespace.
const mountsPath = "proc/1/mountinfo"

const zfsType = "zfs"

// diskFileSystemTypes are the types, as the kernel names them, of file
// systems on disks that can fill up. Network and FUSE file systems aren't
// among them, since asking one for its free space can hang, nor are read-only
// images (iso9660, squashfs, erofs), which are always full.
var diskFileSystemTypes = map[string]struct{}{
	"ext2": {}, "ext3": {}, "ext4": {}, "xfs": {}, "btrfs": {}, zfsType: {}, "f2fs": {}, "bcachefs": {}, "jfs": {},
	"vfat": {}, "exfat": {}, "ntfs": {}, "ntfs3": {},
}

// mount is a line of mountinfo about a disk's file system.
type mount struct {
	// fileSystem is the file system's device number, the same for each of
	// its mounts.
	fileSystem string
	// store is what fills up: the file system itself, or for a ZFS dataset
	// its pool.
	store string
}

// diskStore is something that can fill up: a file system, or a ZFS pool, whose
// datasets share its space and are each a file system.
type diskStore struct {
	// path is the shortest path it is mounted at.
	path string
	// fileSystems holds the shortest path of each of its file systems.
	fileSystems map[string]string
}

func (reader *coreReader) diskSpaceSamples(ctx context.Context) []*agentprotocol.MetricSample {
	stores, readError := reader.readStores()
	if readError != nil {
		reader.failures.report(mountsPath, readError)
		return nil
	}
	samples := make([]*agentprotocol.MetricSample, 0, 2*len(stores))
	for _, store := range stores {
		usedBytes, availableBytes, isKnown := reader.storeSpace(ctx, store)
		if !isKnown {
			continue
		}
		samples = append(samples,
			labeledCoreSample(metrics.DiskUsedBytes, "mount", store.path, usedBytes),
			labeledCoreSample(metrics.DiskTotalBytes, "mount", store.path, usedBytes+availableBytes))
	}
	return samples
}

// storeSpace returns what a store's file systems use together, and the most
// any of them has available: a quota lowers it for some of a pool's datasets.
// It isn't known if one of them can't be asked, since the rest would look
// like the whole, or if ctx is cancelled.
func (reader *coreReader) storeSpace(ctx context.Context, store diskStore) (usedBytes, availableBytes float64, isKnown bool) {
	for _, mountPath := range store.fileSystems {
		if ctx.Err() != nil {
			return 0, 0, false
		}
		var space unix.Statfs_t
		if measureError := reader.measureFileSystem(reader.hostPath(mountPath), &space); measureError != nil {
			reader.failures.report(mountPath, measureError)
			return 0, 0, false
		}
		// As df does: used is what isn't free, and available leaves out what
		// is reserved for root.
		blockBytes := float64(space.Frsize)
		usedBytes += (float64(space.Blocks) - float64(space.Bfree)) * blockBytes
		availableBytes = max(availableBytes, float64(space.Bavail)*blockBytes)
	}
	return usedBytes, availableBytes, true
}

// readStores returns the stores that are mounted, sorted by path.
func (reader *coreReader) readStores() ([]diskStore, error) {
	mounts := map[string]mount{}
	readError := reader.forEachLine(mountsPath, func(line string) bool {
		mountPath, mounted, isDisk := parseMount(line)
		if isDisk {
			mounts[mountPath] = mounted
		} else {
			// A mount over an earlier one at the same path hides it.
			delete(mounts, mountPath)
		}
		return true
	})
	if readError != nil {
		return nil, readError
	}

	stores := map[string]diskStore{}
	for mountPath, mounted := range mounts {
		current, isKnown := stores[mounted.store]
		if !isKnown {
			current = diskStore{path: mountPath, fileSystems: map[string]string{}}
		}
		current.path = shorterPath(current.path, mountPath)
		fileSystemPath, isKnownFileSystem := current.fileSystems[mounted.fileSystem]
		if !isKnownFileSystem {
			fileSystemPath = mountPath
		}
		current.fileSystems[mounted.fileSystem] = shorterPath(fileSystemPath, mountPath)
		stores[mounted.store] = current
	}
	return slices.SortedFunc(maps.Values(stores), func(first, second diskStore) int {
		return cmp.Compare(first.path, second.path)
	}), nil
}

// shorterPath returns the shorter of two paths, or the first in the alphabet
// if they're equally long, so that the choice doesn't change.
func shorterPath(first, second string) string {
	if cmp.Or(cmp.Compare(len(first), len(second)), cmp.Compare(first, second)) <= 0 {
		return first
	}
	return second
}

// parseMount reads a line of mountinfo (proc_pid_mountinfo(5)), such as
//
//	36 35 98:0 /mnt1 /mnt2 rw,noatime master:1 - ext3 /dev/root rw,errors=continue
//
// isDisk is false for a mount that isn't a disk's file system, whose path is
// still returned, and for a line of another form.
func parseMount(line string) (mountPath string, mounted mount, isDisk bool) {
	// The lone hyphen ends the optional fields. Spaces within a field are
	// escaped, so it can't be part of one.
	mountText, fileSystemText, _ := strings.Cut(line, " - ")
	mountFields := strings.Split(mountText, " ")
	if len(mountFields) < 5 {
		return "", mount{}, false
	}
	mountPath = unescapeMountText(mountFields[4])
	fileSystemType, sourceText, _ := strings.Cut(fileSystemText, " ")
	if _, isDisk = diskFileSystemTypes[fileSystemType]; !isDisk {
		return mountPath, mount{}, false
	}
	deviceNumber := mountFields[2]
	if fileSystemType != zfsType {
		return mountPath, mount{fileSystem: deviceNumber, store: deviceNumber}, true
	}
	source, _, _ := strings.Cut(sourceText, " ")
	if strings.Contains(source, "@") {
		// A snapshot, mounted under .zfs/snapshot when someone looked into
		// it. Most of its data is also its dataset's.
		return mountPath, mount{}, false
	}
	pool, _, _ := strings.Cut(source, "/")
	// The prefix keeps a pool apart from a device number.
	return mountPath, mount{fileSystem: deviceNumber, store: "pool " + pool}, true
}

// unescapeMountText returns a field of mountinfo with its octal escapes, such
// as \040 for a space, replaced by what they stand for.
func unescapeMountText(text string) string {
	if !strings.Contains(text, `\`) {
		return text
	}
	var unescaped strings.Builder
	for len(text) > 0 {
		if text[0] == '\\' && len(text) >= 4 {
			if character, parseError := strconv.ParseUint(text[1:4], 8, 8); parseError == nil {
				unescaped.WriteByte(byte(character))
				text = text[4:]
				continue
			}
		}
		unescaped.WriteByte(text[0])
		text = text[1:]
	}
	return unescaped.String()
}
