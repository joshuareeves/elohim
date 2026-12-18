# Spec m1/metrics-collection

**Status:** In build · **Milestone:** M1 · **Depends on:** [m1/agent-enrollment](agent-enrollment.md) · [M1 index](README.md)

Core host metrics on the agent side: the core collector on Linux and Windows (including temperatures and their thresholds), streaming over the agent connection, and a bounded agent buffer with backfill. The hub side (ingest limits, store, rollups, queries) is [m1/metrics-store](metrics-store.md); the two meet at the proto message for a batch of samples.

## Decisions

- **Split from the store:** the agent side and the hub side are each testable alone (against a fake hub, and with synthetic samples), and together they'd be about 20 ACs.
- **Prometheus-style model** ([ARCHITECTURE §10.2](../../ARCHITECTURE.md#102-metrics)): a series is a namespace, a name and labels, written `namespace.name{labels}`; a sample is (series, timestamp, value). The namespace is `core` for the core collector and the module ID for a module, stamped by the agent from whichever produced the sample. A new metric is a new series, with no schema change.
- **Sizing:** ~10–20 hosts × ~50 series every 15 s, about 40–70 samples/s; tens of MB on disk.
- **All agent data is untrusted** (§5): strict parsing and size limits on everything an agent sends.
- **Temperatures** ([ARCHITECTURE §7](../../ARCHITECTURE.md#core-every-machine)): every sensor the OS exposes is its own series, discovered dynamically, with the kernel's high/critical thresholds where it has them. Linux via hwmon and thermal zones (`gopsutil`); Windows best-effort via ACPI thermal zones in WMI, with no kernel driver.
- **The core collector covers CPU, memory, disk, network, temperatures and uptime.** OS details stay in the agent's connection report ([m1/agent-enrollment](agent-enrollment.md) AC 15). Pending updates and service status belong to the Updates and Services modules (M7), not the core.
- **Core series,** all in the `core` namespace (e.g. `core.cpu_usage_ratio`):

  | Series | Labels | Notes |
  |---|---|---|
  | `cpu_usage_ratio` | — | Total, 0–1 |
  | `cpu_time_ratio` | `state` | Linux: user, system, iowait, steal, irq, softirq, nice, idle. Windows: the states it reports (user, privileged, interrupt, idle; dpc where available) |
  | `cpu_core_usage_ratio` | `core` | Total per core (not per core and state) |
  | `load_average` | `window` (1m, 5m, 15m) | Linux only |
  | `memory_used_bytes`, `memory_cached_bytes`, `memory_free_bytes`, `memory_total_bytes` | — | The style guide's used / cache / free bar; cached is best-effort on Windows |
  | `swap_used_bytes`, `swap_total_bytes` | — | Page file on Windows |
  | `disk_used_bytes`, `disk_total_bytes` | `mount` | Real filesystems only (no tmpfs, overlay, squashfs, proc…) |
  | `disk_read_bytes_per_second`, `disk_write_bytes_per_second` | `device` | Whole physical disks (no partitions, loop or device-mapper devices) |
  | `network_receive_bytes_per_second`, `network_transmit_bytes_per_second` | `interface` | Physical interfaces, bonds and VLANs (no loopback, `veth*` or bridges) |
  | `temperature_celsius`, `temperature_high_celsius`, `temperature_critical_celsius` | `sensor` | Thresholds only where the OS provides them |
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
- **Amended after agreement (2026-12-16):** series gained a namespace (`m1/module-sdk`): ACs 1, 2 and 9 changed, and the core series are in `core`.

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

4. Every 15 s the agent collects the core series in the decisions table, with those names, labels, units and exclusions. Rates and ratios are computed over the interval on the agent. The first interval after start sends no rates, and a counter that went backwards drops that interval's rate instead of sending a negative one.
5. On Linux, tests run the collector against fixture `/proc` and `/sys` trees and check the exact series produced: a Docker host (with `veth*` interfaces, bridges and overlay mounts, all left out), a Raspberry Pi (`cpu_thermal`), and a many-core x86 host.
6. The container agent reads the host's `/proc` and `/sys` through its read-only host root mount, tested with the same fixtures under a prefix.
7. Temperatures: every hwmon sensor and thermal zone becomes a series with a stable `sensor` label built from chip and sensor name (e.g. `coretemp_core_5`), plus its high and critical thresholds where the kernel exposes them (hwmon `max`/`crit`, thermal trip points of type `hot`/`critical`). Sensors that appear or disappear are picked up without a restart.
8. On Windows the agent collects CPU, memory, page file, fixed disks, physical network adapters and uptime, and temperatures from ACPI thermal zones in WMI where present. A machine without them sends no temperature series and logs that once. It cross-compiles, and its tests run with the Windows calls faked (CI is Linux).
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
