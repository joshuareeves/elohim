# Spec m1/metrics-collection

**Status:** Done · **Milestone:** M1 · **Depends on:** [m1/agent-enrollment](agent-enrollment.md) · [M1 index](README.md)

Core host metrics on the agent side: the core collector on Linux and Windows (including temperatures and their thresholds, on Linux), streaming over the agent connection, and a bounded agent buffer with backfill. The hub side (ingest limits, store, rollups, queries) is [m1/metrics-store](metrics-store.md); the two meet at the proto message for a batch of samples.

## Decisions

- **Split from the store:** the agent side and the hub side are each testable alone (against a fake hub, and with synthetic samples), and together they'd be about 20 ACs.
- **Prometheus-style model** ([ARCHITECTURE §10.2](../../ARCHITECTURE.md#102-metrics)): a series is a namespace, a name and labels, written `namespace.name{labels}`; a sample is (series, timestamp, value). The namespace is `core` for the core collector and the module ID for a module, stamped by the agent from whichever produced the sample. A new metric is a new series, with no schema change.
- **Sizing:** ~10–20 hosts × ~50 series every 15 s, about 40–70 samples/s; about 700 MB on the hub's disk for 20 hosts ([benchmark](../../research/metrics-store-benchmark/README.md)).
- **All agent data is untrusted** (§5): strict parsing and size limits on everything an agent sends.
- **Temperatures** ([ARCHITECTURE §7](../../ARCHITECTURE.md#core-every-machine)): every sensor the OS exposes is its own series, discovered dynamically, with the kernel's high/critical thresholds where it has them. Linux only, via hwmon and thermal zones (Windows: see the amendment of 2026-12-18).
- **The core collector covers CPU, memory, disk, network, temperatures and uptime.** OS details stay in the agent's connection report ([m1/agent-enrollment](agent-enrollment.md) AC 15). Pending updates and service status belong to the Updates and Services modules (M7), not the core.
- **Core series,** all in the `core` namespace (e.g. `core.cpu_usage_ratio`):

  | Series | Labels | Notes |
  |---|---|---|
  | `cpu_usage_ratio` | — | Total, 0–1 |
  | `cpu_time_ratio` | `state` | Linux: user, system, iowait, steal, irq, softirq, nice, idle. Windows: user, privileged, interrupt, dpc, idle |
  | `cpu_core_usage_ratio` | `core` | Total per core (not per core and state) |
  | `load_average` | `window` (1m, 5m, 15m) | Linux only |
  | `memory_used_bytes`, `memory_cached_bytes`, `memory_free_bytes`, `memory_total_bytes` | — | The style guide's used / cache / free bar; no cached on Windows |
  | `swap_used_bytes`, `swap_total_bytes` | — | Page file on Windows |
  | `disk_used_bytes`, `disk_total_bytes` | `mount` | Real filesystems only (no tmpfs, overlay, squashfs, proc…) |
  | `disk_read_bytes_per_second`, `disk_write_bytes_per_second` | `device` | Whole physical disks (no partitions, loop or device-mapper devices) |
  | `disk_read_total_bytes_per_second`, `disk_write_total_bytes_per_second` | — | Sum of the rates of the disks above |
  | `network_receive_bytes_per_second`, `network_transmit_bytes_per_second` | `interface` | Physical interfaces, bonds and VLANs (no loopback, `veth*` or bridges) |
  | `network_receive_total_bytes_per_second`, `network_transmit_total_bytes_per_second` | — | Sum of the rates of the physical interfaces (not bonds or VLANs, which would count twice) |
  | `temperature_celsius`, `temperature_high_celsius`, `temperature_critical_celsius` | `sensor` | Linux only; thresholds only where the OS provides them |
  | `uptime_seconds` | — | |

  About 50 series on a small host, about 80 on a 32-thread one.
  - **Why the exclusions:** on a Docker host every container adds a virtual interface and an overlay mount, which would turn tens of series into hundreds. Per-container network, CPU and memory are the Docker module's (M4), as series labeled by container, the way Beszel charts container network I/O apart from host bandwidth.
  - **CPU detail** follows Beszel's flyout: time by state, and per-core totals.
- **The agent sends rates, not raw counters:** it computes bytes per second (and CPU ratios) over each interval itself. The hub never differences counters or detects counter resets in untrusted data, and min/avg/max rollups of a rate mean something directly.
- **The container agent reads the host's view** through its read-only host root mount and the host network and PID namespaces, never its own container's.
- **The contract is the batch message and its limits**, defined here as constants shared by agent and hub: the agent never sends what the hub would reject, and `m1/metrics-store` enforces them on ingest. Each sample carries its namespace, set by the agent, never by a module. Delivery is at least once (batches are acknowledged and resent after a reconnect), so the store treats a repeated (series, timestamp) as a duplicate.
- **Samples carry the agent's timestamp** (UTC, milliseconds), taken at collection; backfill needs it, since the hub didn't see buffered samples being taken.
  - **The hub accepts samples only within a window of its own clock:** up to 24 hours old, at most 60 seconds ahead (enforced in `m1/metrics-store`).
  - **The hub measures each agent's clock offset** from the agent's time in every heartbeat reply, shows it in the machine list, and flags a machine more than 30 seconds off. Timestamps aren't corrected by the offset: buffered samples from before a clock jump would get the wrong correction, and the lab runs NTP.
  - A lying agent distorts only its own series.
- **While the hub is down, nothing is collected centrally** (§4): agents buffer recent metrics locally, bounded, and the hub backfills on reconnect.
- **The buffer is in memory and holds up to 24 hours** (matching the raw tier), with a hard byte cap; when full, the oldest samples go first and the hub sees a gap. About 7–10 MB at ~80 series.
  - **Why memory:** the buffer covers hub downtime, which doesn't restart agents. It's lost only if the agent restarts while the hub is down (a host reboot during an outage). Agent updates happen while the hub is up, with the buffer empty. Disk would add a file format, corruption handling and permissions, and SD-card writes on Pis.
  - **Backfill:** on reconnect the agent sends live samples at once and the buffered ones alongside, oldest first.
- **Amended after agreement (2026-12-18), with the owner: no temperatures on Windows** (AC 8). Without a driver, Windows offers only the motherboard's ACPI thermal zones, never the CPU's cores, and neither of the two Windows machines we asked reported any. That would be code nobody has seen work. LibreHardwareMonitor is the way to real readings ([ARCHITECTURE §7](../../ARCHITECTURE.md#core-every-machine), later).
- **Amended after agreement (2026-12-16):** series gained a namespace (`m1/module-sdk`): ACs 1, 2 and 9 changed, and the core series are in `core`.
- **Tasks** *(2026-12-18)*: a = the contract and clock offset (ACs 1–3), b = buffer and streaming (ACs 10–12), c = the Linux collector (ACs 4–7, 9), d = the Windows collector (AC 8). a first, then b and c in parallel, then d.
- **Settled before building task a (AC 1–3)** *(pre-build question pass, 2026-12-18)*:
  - **Message cap:** 1 MiB for a batch, its own shared constant; every other message keeps 64 KiB. The agent's send cap rises to it (gRPC has no per-method cap on a server), its receive cap doesn't, and on the hub only `StreamMetrics` gets the larger receive limit. A message over the cap ends the stream on either side (gRPC ends a server's stream on a failed send too), and the batch would be resent forever, so the agent checks a batch's encoded size before sending it (task b).
  - **Samples are flat:** each carries its namespace, name, labels (a protobuf map, so there are no duplicate names and no order), timestamp and value.
  - **Batch numbers count from 1 on each stream.** They never identify a batch across streams; only (series, timestamp) does. A resent batch gets a new number.
  - **One acknowledgement per batch,** with its number and a result: accepted or rejected. Accepted also covers a batch some of whose samples the hub dropped. It carries no reason: the hub logs and counts, and the agent can't act on one.
  - **Rejection depends only on the batch's content,** so a resend gets the same answer: the patterns, lengths, label count and values, non-finite values, and the sample count (1 to 2,000; an empty batch is rejected). The 500-series limit, the clock window and duplicates drop single samples instead ([m1/metrics-store](metrics-store.md) ACs 4 and 5).
  - **A hub that can't store a batch doesn't acknowledge it and ends the stream;** the agent sends it again on the next one. There is no "retry" result.
  - **The newest stream wins:** when the hub opens a second one, the agent ends the first and treats its unacknowledged batches as unsent. After a dead connection the agent may not have noticed the first one end.
  - **The 500-series limit counts series per collection on the agent, and series with stored samples on the hub.** Where series come and go, the hub can reach it first; that matters once containers are series (M4).
  - **Label values** are 1 to 256 bytes and use the shared text predicate (`IsForbiddenTextCharacter`), as everything shown to a user does.
  - **The sample check is one shared function** beside the limits, returning a fixed reason, never the value. Both sides call it, so they can't drift apart; a difference would cost whole batches.
  - **Limits may only be loosened within `elohim.agent.v1`:** older agents keep to the older ones.
  - **`StreamMetrics` joins the allowlists now,** on current-certificate connections only (never renewal-only), and the agent answers Unimplemented until task b. Task a's tests for AC 1 are the allowlists, and the cap (a typical 2,000-sample batch passes, one over the cap fails).
  - **Clock offset:** the agent's time is Unix milliseconds, like sample timestamps. The offset is the agent's time minus the midpoint between the hub sending the heartbeat and receiving its answer, positive when the agent is ahead, from the latest answered heartbeat, not smoothed.
    - **An agent time of 0, below 0 or past the year 9999 means not reported:** the offset is cleared and the heartbeat still counts as answered. Any other time is accepted, however wrong: a Pi without a battery clock starting in 1970 is what the flag is for.
    - **It's stored with last seen,** in the same update, so a down machine keeps its last measured offset and flag, dated by its last seen.
    - **API:** `clockOffsetMilliseconds`, absent until measured, and `clockSkewed`, computed by the hub: more than 30,000 ms either way, so exactly 30 s isn't flagged. `clockSkewed` is always present, false until an offset is measured. Both fields, because a machine more than 60 s ahead has every sample dropped, which the flag alone can't show. Changes aren't logged or audited.
  - **One agent clock,** injected: the one that answers heartbeats also stamps samples, and the certificate code uses it too.
- **Settled before building task b (AC 10–12)** *(pre-build question pass, 2026-12-18)*:
  - **One collection is one batch,** split only if it would pass the message cap. The same samples stay together for dropping, resending and acknowledging, so a rejection costs one collection, not many.
  - **One buffer:** every batch enters it, is sent if a stream is open, and leaves when acknowledged (accepted or rejected) or when a limit drops it. The 24-hour and 16 MiB limits always apply, also while a stream is open and to batches already sent. Collecting never waits for the stream.
  - **Series are stored once and samples refer to them,** which is what makes 24 hours fit in 16 MiB at ~80 series. The 16 MiB counts an estimate: a fixed cost per sample, per batch and per series, plus the series' text, whose length varies thirtyfold. A machine near the 500-series limit keeps about 8 hours.
  - **Live before backfill:** one sender; a live batch goes out at once, and at most one backfill batch is unacknowledged at a time, so live batches never queue behind the backlog.
  - **An acknowledgement for a number that isn't outstanding is ignored.** A result this agent doesn't know keeps the batch for the next stream and is logged once.
  - **No acknowledgements on an open stream:** the agent does nothing. The hub owns the stream, and the limits bound the cost.
  - **Age** is the agent's wall clock now against the sample's timestamp, judged when a batch is added and before each send, from the oldest batch on. Oldest first is the order batches were added, also after a clock step.
  - **Logging:** one warning when dropping starts, with the reason; then a count at most once a minute; one line when it stops. Rejections the same way. Opening and closing a stream is logged at info, with the backlog at opening.
  - **At most 16 calls at once per connection,** because what was sent on an ended stream stays in memory until the hub reads it; without a cap, a faulty hub that keeps opening streams on its connection without reading them would grow the agent without bound. Connections aren't capped: only the holder of the pinned hub key can open one, the rate limiter slows it, and the hub isn't an adversary in the threat model (ARCHITECTURE §5). For the same reason, stream open and close lines aren't rate-limited.
  - **Stopping the agent ends an open stream at once,** so a stop doesn't wait out the shutdown grace (it still can if the hub has stopped reading). What the hub hasn't acknowledged by then is lost, also while a backlog is draining: accepted, as the buffer is in memory.
  - **The seam with the collectors:** they hand the buffer one collection's samples as the generated message type, already checked, with their namespace and one timestamp. The buffer exists and fills before enrollment too.
  - **AC 12's hub is a test client** with the real shared TLS configuration and dial options, against the real agent server. The hub that opens streams for real comes with [m1/metrics-store](metrics-store.md), which gets its own test of both (its AC 14). The cut leaves a received, unacknowledged batch, the case at-least-once delivery is for.
- **Settled before building task c (AC 4–7, 9)** *(pre-build question pass, 2026-12-18)*:
  - **On Linux the collector reads `/proc` and `/sys` directly, not through `gopsutil`** (ruled by the owner). `gopsutil` reads thermal zones only on machines without any hwmon sensor, never reads trip points, gives two NVMe drives the same sensor name, filters no interfaces or disks, and takes swap totals from a system call that fixtures can't replace. Everything goes through one file system root, as the machine details do, so fixtures, the host and the container's host root mount share one code path.
  - **Host root:** `ELOHIM_AGENT_HOST_ROOT` / `--host-root`, default `/`; the compose bundle sets it ([m1/install-bundles](install-bundles.md)). Since that spec, the connection report reads through it too.
  - **Wiring:** this task owns the 15 s ticker. It collects at start and every 15 s from then, also before enrollment, and hands each collection to task b's buffer with one timestamp. A tick that comes while a collection is still running is skipped.
  - **Rates** divide by the measured time between two collections, never a nominal 15 s, and need the device present in the collection just before. A disk or network counter that went backwards drops only its own rate.
  - **CPU:** a state that went backwards counts as 0 for that interval, because the kernel lets iowait decrease; only a total that didn't grow drops the CPU ratios. Busy is everything but idle and iowait, and guest time is already in user and nice.
  - **A source that can't be read** costs only its own series, and is logged once until it recovers. One that hangs in the kernel, like a dying disk, stalls collection (known limit: such a read can't be cancelled). "Logged once" in AC 9 is once per series per run, with a bounded memory of what was logged.
  - **The series cap's order within `core`:** series without labels, then the others in table order, with per-core CPU last, so a machine with hundreds of cores loses core detail and not its disks. The stage that applies it knows only namespaces, so modules can join it later.
  - **Disk usage:**
    - **Mounts** come from the host's `/proc/1/mountinfo`, the label is the host's own path, and only a list of real disk filesystems counts (ext, xfs, btrfs, zfs, f2fs, bcachefs, jfs, vfat, exfat, ntfs). Always-full read-only images (iso9660, squashfs, erofs) don't. One in an ordinary format does, as 100% full (known limit; seen only under WSL, which mounts its kernel headers as ext4). `/boot/firmware` and `/boot/efi` do.
    - **One series pair for each thing that can fill up** (ruled by the owner): an ordinary disk's or RAID array's filesystem, a logical volume, a ZFS pool. A filesystem mounted at several paths is one, under its shortest path; that covers bind mounts and btrfs subvolumes.
    - **A ZFS pool is the sum of its mounted datasets:** used is what each of them uses, available is the largest any reports (quotas lower the others), and the label is the pool's shortest mount path. Mounted snapshots are left out, since their data would count twice. Every dataset reports its own data plus the pool's free space as its size, so no single one shows how full the pool is, and the top one looks empty. Known limits: space held by snapshots and unmounted datasets is missing, and clones count more than once. Exact figures are for the TrueNAS module (later).
    - **Network shares and FUSE mounts aren't collected:** asking a dead share for its free space can hang, and the machine that owns the storage reports it.
    - **Used and total follow `df`:** total is used plus what is available to users, so the percentage matches what `df` prints.
  - **Disks** are the entries in `/sys/block` backed by a device, without optical drives and eMMC boot partitions. Arrays (`md`) and ZFS volumes are left out, since their member disks are already counted. The label is the kernel's name, which can change between boots. Devices the kernel marks hidden (the paths behind a multipath NVMe disk) are left out too; on kernels before about 6.4 the visible disk then probably shows no traffic (known limit).
  - **Interfaces** are the kinds in the table and nothing else: no tunnels (WireGuard, tun), macvlan or dummy interfaces. The kind is read from `/sys`, never guessed from the name apart from the spec's `veth*`. A bond's or VLAN's traffic also shows on the interface under it, so `m1/host-screens` can't simply sum them.
  - **Memory:** cached is buffers, page cache and reclaimable kernel memory, less shared memory. On a ZFS host it includes the ARC, or the machine would always look nearly full. Used, cached and free add up to the total. A machine without swap sends 0 for both swap series.
  - **Temperatures:**
    - **hwmon comes first.** A thermal zone adds a series only if no hwmon sensor mirrors it; for a mirrored one its trip points fill in thresholds hwmon lacks. `x86_pkg_temp` counts as mirrored when there is a `coretemp` package sensor: it's the same reading. A zone counts as mirrored once an hwmon chip carries its type's name, whatever that sensor reads at the moment, so series don't come and go with a bad reading. The kernel gives each zone of a type its own input on that chip, so no zone is lost on a normal machine.
    - **Duplicate names** get a number from the second on, in the order of their device addresses (`nvme_composite`, `nvme_composite_2`). A sensor without its own name is `<chip>_temp<n>`, or just `<chip>` when it's the chip's only one (`cpu_thermal` on a Pi). Labels use only `a-z`, `0-9` and `_`.
    - **Implausible values aren't sent:** readings outside −40 to 125 °C (unconnected inputs report −128, 127 or 127.5), and thresholds that aren't above 0 and at most 120 °C (chips report 0, 127 or 255 for "not set").
  - **Tried once on a real kernel (2026-12-18),** Debian under WSL, not as root: 57 series, nothing logged. Memory, swap, disk space, load and uptime matched the kernel's own figures, and CPU, disk and network rates were within 0.4%. WSL has no sensors, containers, RAID or ZFS, so those have been tested only on fixtures.
- **Settled before building task d (AC 8)** *(pre-build question pass, 2026-12-18)*:
  - **System calls directly, through `golang.org/x/sys/windows`, not `gopsutil`:** it drops DPC time, counts disk traffic per drive letter, estimates the page file and filters no adapters, and what is left isn't worth its dependencies.
  - **Tried twice on a real Windows 11 desktop (2026-12-18),** since CI can't make the calls: 56 series without administrator rights, nothing logged. Memory, drives, page file, uptime, and the choice of disks and adapters matched Windows' own figures. Disk and network rates over the same 15 s were within 0.4% of its counters. The WSL and Hyper-V adapters were left out, as they should be. *(Amended by [m2/ci](../m2/ci.md), 2026-12-24: GitHub's Windows machine now makes the calls with every push to `main` and every pull request. A test there compares the memory, the system drive and the uptime with what Windows' own commands say, and checks the processor's load and the counters of disks and network.)*
  - **Structure as for the connection report:** an untagged function turns what the calls returned into samples, tested on Linux, and a thin tagged reader makes the calls. The schedule, the limits and the rules on rates, sources that can't be read and devices that come and go are task c's. The host root doesn't apply.
  - **CPU:** the states don't overlap and add up to 1. Windows counts idle, interrupt and DPC time inside kernel time, so privileged is what is left of it. Every processor group counts, and `core` numbers on across groups.
  - **Memory:** free is what Windows calls available, used is the rest, and `memory_cached_bytes` isn't sent: available already includes the cache, and a 0 would be wrong. Swap is the sum of the page files, 0 without one (not tried: Microsoft doesn't say what its call answers then; if it fails, the swap series are missing).
  - **Disk usage:** fixed volumes with a drive letter, labeled `C:`. Volumes mounted only in a folder are missing (known limit).
  - **Disk traffic:** per physical drive, labeled `PhysicalDrive0`, so `device` means the same as on Linux. Disk images mounted as drives (VHD files) are left out, since the drive they are stored on already counts their traffic. A Storage Spaces disk counts, because Windows hides the drives it is made of (from reports, not tried; if some setup shows both, its traffic counts twice). Reading the counters turns them on for the whole machine where they were off, and the agent leaves them on.
  - **Network:** adapters Windows marks as hardware, without filter interfaces, labeled with their alias (`Ethernet`). Renaming one starts a new series. Teams are left out, since their members are counted.

- **Amended after it was done (2026-12-20), for [m1/host-screens](host-screens.md) (its task c): four totals without labels.** A bond's or VLAN's traffic also shows on the interface under it, so a chart can't add the interfaces up, and adding the peaks of merged points would draw a band that never happened.
  - **Names:** `network_receive_total_bytes_per_second`, `network_transmit_total_bytes_per_second`, `disk_read_total_bytes_per_second` and `disk_write_total_bytes_per_second`. In the series table each pair has a row right after its per-interface or per-device row, with `—` as its label, which also sets their place in the cap's order.
  - **A total is the sum of the rates of the counted devices in this collection,** never a difference of added-up counters, which would hide one that went backwards. A device without a rate in an interval (new, gone, its counter went backwards, unreadable) adds nothing, so the total can dip for one interval (known limit).
  - **Without any such rate there is no total,** rather than a 0 that nobody measured: the first collection, a container guest that has only a virtual interface, a machine whose disks can't be read. Its chart says that there's no data.
  - **Interfaces that count** are the physical ones: on Linux those with a `device` entry, so bonds and VLANs stay in the detail only; on Windows every adapter that has a series.
  - **Disks that count** are those with a series. It's what the disks themselves read and write, so a mirror's write counts once per disk.
  - **Computed before the limits stage:** a device whose own series is dropped for its label still counts.
  - **Known limits:** a physical interface under a bridge includes its guests' traffic, and a Hyper-V guest with accelerated networking may show two devices for one adapter, which would count twice (not tried). *(Amended by [m2/ci](../m2/ci.md), 2026-12-24: this has now been seen. GitHub's Windows machine showed its one network adapter twice, so the agent counted its traffic twice there. It stays as it is for now.)*
  - **No fallback for agents from before:** their charts of totals stay empty until they're updated. None has been released.

## Acceptance criteria

### Contract

1. `elohim.agent.v1` gets a bidirectional `StreamMetrics` RPC that the hub opens. The agent sends numbered batches of samples, each with namespace, series name, labels, timestamp (UTC milliseconds) and value. The agent sets the namespace from whichever produced the sample: `core` for the core collector, the module ID for a module. The hub acknowledges batch numbers.
2. Shared limits, as constants used by both sides:
   - namespaces match `[a-z][a-z0-9_]*`, at most 32 bytes; metric and label names match `[a-z_][a-z0-9_]*`, at most 128 and 64 bytes;
   - at most 8 labels per series, label values at most 256 bytes of valid UTF-8 with no control characters;
   - values finite (no NaN or ±Inf);
   - at most 500 distinct series per agent and 2,000 samples per batch, within the RPC's message size cap.
3. The heartbeat reply carries the agent's current time. The hub records each machine's clock offset, `GET /api/v1/machines` shows it, and a machine more than 30 seconds off is flagged. Tested with an injected agent clock.

### Collector

4. Every 15 s the agent collects the core series in the decisions table, with those names, labels, units and exclusions. Rates and ratios are computed over the interval on the agent. The first interval after start sends no rates, and a disk or network counter that went backwards drops that interval's rate instead of sending a negative one (CPU states: see Decisions).
5. On Linux, tests run the collector against fixture `/proc` and `/sys` trees and check the exact series produced: a Docker host (with `veth*` interfaces, bridges and overlay mounts, all left out), a Raspberry Pi (`cpu_thermal`), and a many-core x86 host.
6. The container agent reads the host's `/proc` and `/sys` through its read-only host root mount, tested with the same fixtures under a prefix.
7. Temperatures: every hwmon sensor and thermal zone becomes a series with a stable `sensor` label built from chip and sensor name (e.g. `coretemp_core_5`), plus its high and critical thresholds where the kernel exposes them (hwmon `max`/`crit`, thermal trip points of type `hot`/`critical`). Sensors that appear or disappear are picked up without a restart.
8. On Windows the agent collects CPU, memory, page file, fixed disks, physical network adapters and uptime, but no temperatures. It cross-compiles, and its tests run with the Windows calls faked (CI is Linux). *(Amended by [m2/ci](../m2/ci.md), 2026-12-24: tests with the real calls now run on GitHub's Windows machine too.)*
9. A series that doesn't fit the shared limits (e.g. an over-long mount path) is dropped, never truncated, and logged once. Past 500 series, the extra series are dropped in a stable order and logged once: core series count first, and modules share the rest in module ID order.

### Buffer and streaming

10. While no stream is open, batches go to an in-memory buffer that holds up to 24 hours and at most 16 MiB. When either limit is reached, the oldest samples are dropped first and the drop is logged.
11. When the hub opens a stream, live batches are sent at once and buffered ones alongside, oldest first. A batch leaves the buffer only once acknowledged; unacknowledged batches are sent again on the next stream.
12. An integration test runs hub and agent in-process over real mTLS with an injected clock: samples stream, the connection is cut for a simulated hour, and after reconnecting every sample from that hour arrives, oldest first, with live samples arriving meanwhile.

## Out of scope

- The hub's store, rollups, retention, queries and ingest rate limits ([m1/metrics-store](metrics-store.md)).
- Container metrics (the Docker module, M4), pending updates and service status (the Updates and Services modules, M7).
- Per-core time by state, SMART disk temperatures, GPUs and LibreHardwareMonitor (later).
- Configurable collection intervals, and paused hosts (M3).
