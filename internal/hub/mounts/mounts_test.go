package mounts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests for spec m2/hub-image; AC numbers refer to it.

// dockerMountTable is what Docker 26 gave a container with a read-only file system,
// without the parts of /proc and /sys that nothing here looks at. It has two volumes
// with a name, two without one, a volume in memory, a folder and a file of the machine,
// and the memory that Docker adds. The mounts from /dev/sdf and /dev/sdg are as on a
// machine that has a disk, or a part of one, at /var/lib/docker/volumes itself.
const dockerMountTable = `301 200 0:84 / / ro,relatime - overlay overlay rw,lowerdir=/var/lib/docker/overlay2/l/XX:/var/lib/docker/overlay2/l/YY,upperdir=/var/lib/docker/overlay2/47/diff,workdir=/var/lib/docker/overlay2/47/work
302 301 0:88 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw
303 301 0:89 / /dev rw,nosuid - tmpfs tmpfs rw,size=65536k,mode=755
308 303 0:92 / /dev/shm rw,nosuid,nodev,noexec,relatime - tmpfs shm rw,size=65536k
324 301 0:93 / /memory rw,nosuid,nodev,noexec,relatime - tmpfs tmpfs rw
325 301 0:86 / /memory-volume rw,relatime master:134 - tmpfs tmpfs rw
326 301 8:48 /var/lib/docker/volumes/6f285dfbec620f0fe8c596dece4e4db7413b01fdfd1b518205aa1f334fae44c4/_data /unnamed rw,relatime master:91 - ext4 /dev/sdd rw,discard,errors=remount-ro,data=ordered
327 301 8:48 /var/lib/docker/volumes/6f285dfbec620f0fe8c596dece4e4db7413b01fdfd1b518205aa1f334fae44c4/_data/part /unnamed-part rw,relatime master:91 - ext4 /dev/sdd rw
328 301 8:48 /var/lib/docker/volumes/elohim-hub-data/_data /var/lib/elohim-hub rw,relatime master:91 - ext4 /dev/sdd rw,discard,errors=remount-ro,data=ordered
329 301 8:64 /elohim/the\040hub\134data /the\040folder rw,relatime - ext4 /dev/sde rw
333 301 8:48 /home/admin/master.key /run/secrets/master-key ro,relatime master:91 shared:7 - ext4 /dev/sdd rw
334 301 8:48 /srv/hidden /twice rw,relatime - ext4 /dev/sdd rw
335 301 0:94 / /twice rw,relatime - tmpfs tmpfs rw
336 301 8:80 /6f285dfbec620f0fe8c596dece4e4db7413b01fdfd1b518205aa1f334fae44c4/_data /disk-unnamed rw,relatime - ext4 /dev/sdf rw
337 301 8:80 /elohim-hub-data/_data /disk-named rw,relatime - ext4 /dev/sdf rw
338 301 8:80 /elohim /disk-folder rw,relatime - ext4 /dev/sdf rw
339 301 0:95 /@docker/6f285dfbec620f0fe8c596dece4e4db7413b01fdfd1b518205aa1f334fae44c4/_data /subvolume-unnamed rw,relatime - btrfs /dev/sdg rw
`

// AC-7: what a path in the container lies on, and whether that outlives the container,
// as Docker's mounts look in Linux's mount table.
func TestMountsOfAContainer(test *testing.T) {
	const inContainer, inMemory, withoutName = "inside the container", "in memory", "without a name"
	mounts, parseError := Parse(dockerMountTable)
	if parseError != nil {
		test.Fatal(parseError)
	}
	for _, testCase := range []struct{ path, wantPoint, wantLoss string }{
		{"/var/lib/elohim-hub", "/var/lib/elohim-hub", ""},
		{"/var/lib/elohim-hub/below/it", "/var/lib/elohim-hub", ""},
		{"/var/lib/elohim-hub-key", "/", inContainer},
		{"/var/lib", "/", inContainer},
		{"/", "/", inContainer},
		{"/the folder/data", "/the folder", ""},
		{"/run/secrets/master-key", "/run/secrets/master-key", ""},
		{"/run/secrets", "/", inContainer},
		{"/memory/data", "/memory", inMemory},
		{"/memory-volume", "/memory-volume", inMemory},
		{"/dev/shm/data", "/dev/shm", inMemory},
		{"/unnamed", "/unnamed", withoutName},
		{"/unnamed-part", "/unnamed-part", withoutName},
		{"/twice", "/twice", inMemory},
		{"/disk-unnamed", "/disk-unnamed", withoutName},
		{"/disk-named", "/disk-named", ""},
		{"/disk-folder", "/disk-folder", ""},
		{"/subvolume-unnamed", "/subvolume-unnamed", withoutName},
	} {
		holder, holderError := mountOf(mounts, testCase.path)
		if holderError != nil {
			test.Fatal(holderError)
		}
		reason := holder.LossReason()
		if holder.Point != testCase.wantPoint || (reason == "") != (testCase.wantLoss == "") || !strings.Contains(reason, testCase.wantLoss) {
			test.Errorf("%s is on %+v and %q, want the mount at %s and %q", testCase.path, holder, reason, testCase.wantPoint, testCase.wantLoss)
		}
	}
	if folder, _ := mountOf(mounts, "/the folder"); folder.Root != `/elohim/the hub\data` {
		test.Errorf("the folder of the machine is %q, want its characters as they are", folder.Root)
	}
}

// AC-7: a mount table that the hub can't read is an error, and not a container without
// volumes.
func TestParseRefusesAnotherForm(test *testing.T) {
	for _, mountTable := range []string{"", "overlay / overlay rw 0 0", "301 200 0:84 / / ro,relatime -", "301 200 0:84 / / - overlay overlay rw"} {
		if mounts, parseError := Parse(mountTable); parseError == nil {
			test.Errorf("%q was read as %+v, want an error", mountTable, mounts)
		}
	}
	if holder, holderError := mountOf(nil, "/data"); holderError == nil {
		test.Errorf("without any mount, /data is on %+v, want an error", holder)
	}
}

// AC-7: symbolic links are followed before the hub looks for the mount, also in the part
// of a path that exists.
func TestWithoutSymbolicLinks(test *testing.T) {
	folder := test.TempDir()
	realFolder, linkedFolder := filepath.Join(folder, "real"), filepath.Join(folder, "linked")
	if createDirectoryError := os.Mkdir(realFolder, 0o700); createDirectoryError != nil {
		test.Fatal(createDirectoryError)
	}
	if linkError := os.Symlink(realFolder, linkedFolder); linkError != nil {
		test.Fatal(linkError)
	}
	for _, testCase := range []struct{ path, want string }{
		{realFolder, realFolder},
		{linkedFolder, realFolder},
		{filepath.Join(linkedFolder, "not", "there"), filepath.Join(realFolder, "not", "there")},
	} {
		if resolvedPath, resolveError := withoutSymbolicLinks(testCase.path); resolveError != nil || resolvedPath != testCase.want {
			test.Errorf("%s is %s (%v), want %s", testCase.path, resolvedPath, resolveError, testCase.want)
		}
	}
}

// AC-7: what the hub can't look into stays as it is, so that the hub still finds the mount,
// such as memory that belongs to root.
func TestWithoutSymbolicLinksInAClosedFolder(test *testing.T) {
	if os.Geteuid() == 0 {
		test.Skip("root can look into every folder")
	}
	closedFolder := filepath.Join(test.TempDir(), "closed")
	if createDirectoryError := os.Mkdir(closedFolder, 0); createDirectoryError != nil {
		test.Fatal(createDirectoryError)
	}
	path := filepath.Join(closedFolder, "file")
	if resolvedPath, resolveError := withoutSymbolicLinks(path); resolveError != nil || resolvedPath != path {
		test.Errorf("%s is %s (%v), want it as it is", path, resolvedPath, resolveError)
	}
}
