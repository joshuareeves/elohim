package collector

import (
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// AC-4 (settled: disk usage): a mount over another hides it, whichever of the
// two the collector knows, and snapshots, bind mounts and escaped paths are
// told apart as mountinfo shows them.
func TestParseMount(test *testing.T) {
	cases := map[string]struct {
		line     string
		wantPath string
		want     mount
		isDisk   bool
	}{
		"the manual page's example": {
			"36 35 98:0 /mnt1 /mnt2 rw,noatime master:1 - ext3 /dev/root rw,errors=continue", "/mnt2", mount{"98:0", "98:0"}, true,
		},
		"no optional fields":        {"1128 67 253:0 /a /b rw,relatime - xfs /dev/mapper/rhel-root rw,seclabel", "/b", mount{"253:0", "253:0"}, true},
		"several optional fields":   {"36 35 8:1 / /c rw shared:3 master:1 propagate_from:2 - ntfs3 /dev/sda1 rw", "/c", mount{"8:1", "8:1"}, true},
		"escaped characters":        {`36 35 8:1 / /a\040b\011c\012d\134e rw - ext4 /dev/sda1 rw`, "/a b\tc\nd\\e", mount{"8:1", "8:1"}, true},
		"a ZFS dataset":             {"70 27 0:51 / /tank/media rw - zfs tank/media rw,xattr", "/tank/media", mount{"0:51", "pool tank"}, true},
		"a ZFS pool's own dataset":  {"70 27 0:50 / /tank rw - zfs tank rw,xattr", "/tank", mount{"0:50", "pool tank"}, true},
		"a ZFS snapshot":            {"70 27 0:60 / /tank/.zfs/snapshot/a ro - zfs tank@a ro", "/tank/.zfs/snapshot/a", mount{}, false},
		"FUSE, also of a disk type": {"70 27 0:61 / /ntfs rw - fuseblk /dev/sdb1 rw", "/ntfs", mount{}, false},
		"a network share":           {"70 27 0:62 / /share rw - nfs4 192.0.2.1:/share rw", "/share", mount{}, false},
		"empty":                     {"", "", mount{}, false},
		"cut short":                 {"36 35 98:0 /mnt1", "", mount{}, false},
		"no file system":            {"36 35 98:0 /mnt1 /mnt2 rw,noatime", "/mnt2", mount{}, false},
		"a broken escape":           {`36 35 8:1 / /a\9\04 rw - ext4 /dev/sda1 rw`, `/a\9\04`, mount{"8:1", "8:1"}, true},
	}
	for name, mountCase := range cases {
		path, mounted, isDisk := parseMount(mountCase.line)
		if path != mountCase.wantPath || mounted != mountCase.want || isDisk != mountCase.isDisk {
			test.Errorf("%s: got %q, %+v, %v; want %q, %+v, %v", name, path, mounted, isDisk, mountCase.wantPath, mountCase.want, mountCase.isDisk)
		}
	}
}

// AC-4 (settled: disk usage): only the topmost of the mounts at one path can
// be asked about, so a hidden one isn't counted.
func TestHiddenMountsAreNotCounted(test *testing.T) {
	machine := emptyMachine(test, test.TempDir())
	machine.fileSystems["/data"] = unix.Statfs_t{Frsize: 1, Blocks: 100, Bfree: 50, Bavail: 50}
	machine.write("proc/1/mountinfo", strings.Join([]string{
		"40 1 8:1 / /data rw - ext4 /dev/sda1 rw",
		"41 40 8:2 / /data rw - ext4 /dev/sdb1 rw",
		"42 1 8:3 / /hidden rw - ext4 /dev/sdc1 rw",
		"43 42 0:70 / /hidden rw - tmpfs tmpfs rw",
	}, "\n"))
	wantValues(test, machine.collect(), map[string]float64{`core.disk_used_bytes{mount="/data"}`: 50, `core.disk_total_bytes{mount="/data"}`: 100})
}

// AC-4 (settled: disk usage): a file system that can't be asked costs its own
// series. For a ZFS pool that is the whole pool's, since the sum of the other
// datasets would look like an emptier pool.
func TestFileSystemThatCannotBeAsked(test *testing.T) {
	machine := fixtureMachine(test, "zfs-host")
	isAnswering := false
	machine.reader.measureFileSystem = func(path string, result *unix.Statfs_t) error {
		if strings.HasSuffix(path, "/tank/backup") && !isAnswering {
			return errNoAnswer
		}
		return machine.measureFileSystem(path, result)
	}
	spaceOnly := func(values map[string]float64) map[string]float64 {
		return without(only(values, "core.disk_"), "core.disk_read_", "core.disk_write_")
	}
	expected := spaceOnly(expectedSeries(test, "zfs-host"))
	withoutPool := without(expected, `core.disk_used_bytes{mount="/tank"}`, `core.disk_total_bytes{mount="/tank"}`)
	for range 2 {
		wantValues(test, spaceOnly(machine.collectAfter(15*time.Second)), withoutPool)
	}
	if count := strings.Count(machine.logs.String(), `"source":"/tank/backup"`); count != 1 {
		test.Errorf("the failure was logged %d times, want once:\n%s", count, machine.logs)
	}
	isAnswering = true
	wantValues(test, spaceOnly(machine.collectAfter(15*time.Second)), expected)
}
