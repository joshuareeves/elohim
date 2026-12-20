# Fixture machines

Five made-up Linux hosts for the collector's tests (spec [m1/metrics-collection](../../../../docs/specs/m1/metrics-collection.md), ACs 4–7). None is a copy of a real machine: the files' form and the telling values come from the sources below, and the counters were chosen so that rates come out round. Addresses, container IDs and the like are invented.

| Machine | What it stands for | Series |
|---|---|---|
| `docker-host` | A small Intel PC with LVM, Docker, Wi-Fi and a USB disk. Left out: overlay, nsfs, squashfs, NFS and FUSE mounts, bridges, `veth*`, WireGuard, loop and device-mapper devices. One core's iowait decreases | 62 |
| `raspberry-pi` | A Raspberry Pi with eMMC (`cpu_thermal`). Left out: the eMMC's boot partitions and zram. It has no swap | 39 |
| `many-core-host` | A 32-thread EPYC server with btrfs subvolumes, a bond with a VLAN, two NVMe disks and one of their hidden multipath devices. Left out: bridge, tap, macvtap and dummy interfaces | 89 |
| `raid-host` | Two SATA disks in two md arrays, LVM on one of them, and an optical drive. Its sensor chip has unconnected inputs | 65 |
| `zfs-host` | Two ZFS pools with a quota, a bind mount, a mounted snapshot and ZFS volumes | 46 |

## Files

- `first.txt`: the machine's files at the first collection. `-- path --` begins a file, and `-- path -> target --` is a link. Files the collector doesn't read are mostly left out.
- `second.txt`: the files that have changed 15 seconds later.
- `statfs.txt`: what `statfs` answers: block size, blocks, free blocks, blocks available to users, path. A test fails if any other path is asked.
- `expected.txt`: every series of the second collection with its value. It was worked out from the spec's rules and the numbers the machines were designed with, not copied from the collector's output. The first collection must have the same series except the CPU's and the rates and their totals. A total is the sum of its rates, with each device counted once: in `many-core-host`, the network totals leave out the bond and its VLAN, whose 300000 bytes per second received are those of the two interfaces under it.

## Sources

Kernel files are those of Linux 6.12 unless a version is given.

| What | Source |
|---|---|
| `/proc/stat`, and that iowait decreases | `Documentation/filesystems/proc.rst`, section 1.8; numbers from node_exporter's [`fixtures/proc/stat`](https://github.com/prometheus/node_exporter/blob/master/collector/fixtures/proc/stat) |
| `/proc/meminfo`, `/proc/loadavg`, `/proc/uptime` | `proc.rst`, `fs/proc/meminfo.c`, `loadavg.c` and `uptime.c`; node_exporter's `fixtures/proc/meminfo` |
| `/proc/1/mountinfo`: form, escapes, stacked mounts | [proc_pid_mountinfo(5)](https://man7.org/linux/man-pages/man5/proc_pid_mountinfo.5.html), `show_mountinfo` in `fs/proc_namespace.c`; lines from node_exporter's `fixtures/proc/1/mountinfo` and util-linux' [`tests/ts/libmount/files/mountinfo`](https://github.com/util-linux/util-linux/blob/master/tests/ts/libmount/files/mountinfo) |
| btrfs subvolumes have one device number in mountinfo | `show_mountinfo` prints the superblock's; a [published line](https://gist.github.com/kristianheljas/b20df29c43ab96fddbd7acd36d45a965) |
| ZFS: what `statfs` answers for a dataset (its own data plus what is available, lowered by a quota) | `zfs_statvfs` in `zfs_vfsops.c` and `dsl_dataset_space` in `dsl_dataset.c`, [OpenZFS 2.2.6](https://github.com/openzfs/zfs/tree/zfs-2.2.6) |
| ZFS: snapshots show up as mounts, by the thousands | [A report of 48,199 mounts](https://discourse.nixos.org/t/proc-mounts-polluted-by-nearly-50k-zfs-snapshot-mounts/75224), whose form of line is used here |
| `arcstats` | `kstat_seq_show_headers` and `kstat_seq_show_named` in OpenZFS' `spl-kstat.c`; node_exporter's `fixtures/proc/spl/kstat/zfs/arcstats` |
| `/sys/block/*/stat`, in sectors of 512 bytes | `Documentation/block/stat.rst` |
| NVMe multipath: `nvme0n1` under `nvme-subsys0`, and the hidden `nvme0c0n1` | `Documentation/ABI/stable/sysfs-block` (`hidden`); [a published listing](https://lists.infradead.org/pipermail/linux-nvme/2022-December/037080.html) |
| eMMC boot partitions are disks of their own | [`Documentation/driver-api/mmc/mmc-dev-parts.rst`](https://docs.kernel.org/driver-api/mmc/mmc-dev-parts.html), `drivers/mmc/core/block.c` |
| Optical drives are SCSI type 5 or 4 | `sr_probe` in `drivers/scsi/sr.c` |
| Interfaces: `DEVTYPE` of bonds, VLANs and bridges; the file `bonding_masters` | `bond_main.c`, `bond_sysfs.c`, `net/8021q/vlan_dev.c`, `net/bridge/br_device.c`; node_exporter's `fixtures/sys.ttar` |
| hwmon: files, units | `Documentation/hwmon/sysfs-interface.rst`, `coretemp.rst`, `drivetemp.rst` |
| NVMe, coretemp and i350 sensors, including the threshold of 65261.85 °C | node_exporter's `fixtures/sys.ttar`; `drivers/nvme/host/hwmon.c` |
| Thermal zones mirrored in hwmon: one chip per type, hyphens as underscores, an input per zone | `drivers/thermal/thermal_hwmon.c` |
| `x86_pkg_temp` isn't a chip in hwmon, but reads the same as coretemp's package sensor | `no_hwmon` in `drivers/thermal/intel/x86_pkg_temp_thermal.c`; both read `MSR_IA32_PACKAGE_THERM_STATUS` (`drivers/thermal/intel/intel_tcc.c`, `drivers/hwmon/coretemp.c`) |
| The Raspberry Pi's zone and its critical trip point, which hwmon lacks | `bcm283x.dtsi` (`cpu-thermal`), `drivers/thermal/broadcom/bcm2711_thermal.c`; since 6.6 `thermal_of.c` has no `get_crit_temp`, without which `thermal_hwmon.c` adds no `temp1_crit` |
| An ACPI zone at −263.2 °C | Kernel bug [198287](https://bugzilla.kernel.org/show_bug.cgi?id=198287) (read as quoted by a search engine) |
| Unconnected inputs at −128 and +127 °C | An nct6791's [published readings](https://openbenchmarking.org/system/1509196-KH-PTS20150921/standard/sensors) (read as quoted by a search engine) |
