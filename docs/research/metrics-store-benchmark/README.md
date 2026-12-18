# Metrics store benchmark: report

How big `metrics.db` gets, how long storing a day takes and how long each view of it takes, for [m1/metrics-store](../../specs/m1/metrics-store.md) AC 13. Run it again with `task benchmark-metrics-store`: 70 minutes here, and 2 GB of disk.

## Summary

- **Size: 1,143 MB** for 20 machines × 80 series with all three tiers full. Scaled to 20 machines × 50 series: **about 715 MB**. Not tens of MB.
- **Ingest: 28 minutes** of writing for a day of 20 machines, so 2% of the day.
- **All 20 machines sending a day's backlog at once: 37 minutes** for the whole fleet. One machine alone takes at least 3 min 50 s, which its limit of 2,000 samples a second sets: the store needs 1 min 34 s.
- **Each query for one metric is well under 500 ms here** (at most 313 ms from the disk, 59 ms cached, with 16 series).
- **Over 500 ms from the disk: all 80 series of a machine, one query after the other**, at 24 hours (558 ms), 7 days (1,239 ms) and 30 days (537 ms). Cached, they take at most 298 ms.
- **One metric with many series can also pass 500 ms:** by the time per series, from about 26 series at 7 days from the disk, such as the cores of a host with 32 threads. At the limit of 500 series it takes 3.9 s from the disk and 1.9 s cached.

## The machine

AMD Ryzen 9 5900X (12 cores, 24 threads), 31 GB of memory, Linux in WSL 2. The database is on ext4 on a virtual disk, which lies on an SSD (which of the machine's SATA and NVMe SSDs wasn't determined). A virtual disk probably makes flushes and small reads slower than a disk used directly; that wasn't measured. Nothing else was measured at the same time, but it's a desktop in use, not an isolated machine.

## What was measured

20 machines with 80 series each, named and labeled like the core collector's on a host with 16 threads, with a collection every 15 seconds. The values are waves with noise; 20 of the 80 series never change, such as a disk's size.

1. **The rollups of the days before** (6 days of 1-minute and 29 days of 10-minute buckets) are inserted directly, in 3 min 25 s. Sending those days through the store would take some 13 hours.
2. **A simulated day goes through `MetricsStore.Write`**, the code the hub runs: 115,200 batches of 80 samples, one transaction each. 19 machines send live. The 20th was unreachable and sends its whole day, oldest first, in the last four minutes, between the others' live batches. Afterwards each tier holds exactly its retention.
3. **The sizes**, per table through SQLite's `dbstat`.
4. **The views**, through `MetricsStore.ReadHistory`.
5. **An outage of the hub:** the clock moves a day, retention deletes what expired, and all 20 machines send the missing day at once.

**What the shortcut in step 1 leaves out:** the buckets are computed from the same simulated samples and inserted in the order they'd have been created, since that order decides how full the pages get. A test checks that they equal the ones `Write` makes. Not reproduced are the updates of a bucket while it fills and the raw samples of those days, which have expired.

**Not included:** the network, the agent, the per-machine limit of 2,000 samples a second, and turning answers into JSON. The batches come straight from memory.

## Size

| Table | Rows | MB | Bytes a row |
|---|---|---|---|
| `samples` (24 hours) | 9,216,000 | 214 | 23.2 |
| `one_minute_buckets` (7 days) | 16,128,000 | 649 | 40.3 |
| `ten_minute_buckets` (30 days) | 6,912,000 | 280 | 40.5 |
| **`metrics.db`** | | **1,143** | |

The file is the same size after the outage: new rows take the pages of the deleted ones. Beside it lies the write-ahead log; it was 47 MB when looked at during the run.

Size grows with the number of series, so 20 machines × 50 series take 1,143 × 50 / 80 ≈ **715 MB**: 134 raw, 406 in the 1-minute tier and 175 in the 10-minute tier. That is calculated, not measured.

## Ingest

| What | Batches | Time | Per batch |
|---|---|---|---|
| The day of 19 machines, live | 109,440 | 26 min 11 s | 14.4 ms |
| The day of 1 machine, as backfill | 5,760 | 1 min 34 s | 16.3 ms |
| Retention after a day without the hub | | 45 s | |
| The day of all 20 machines at once | 115,200 | 37 min 24 s | 19.5 ms |

- **Live**, 20 machines need about 0.3 s of writing in every 15 s.
- **After an outage of the whole fleet**, the store takes 4,107 samples a second, all machines together. That is the limit then, not the 2,000 a second each machine may send. The store has one writer, so live samples wait their turn among the backlog's batches.

A profile of an earlier trial run, on a database of about the same size, had the time in flushing to the disk and in copying pages from the write-ahead log into the database: each batch touches 80 series in three tables, so up to 240 places in the file. Settings tried in that trial, none of them adopted:

| Setting | Per batch |
|---|---|
| As it is | 12.5 to 14.5 ms |
| 64 MB page cache | 13.0 ms |
| `synchronous` NORMAL (a power cut may lose the last batches, which were already acknowledged) | 9.9 ms |
| Checkpoint every 16,000 pages instead of 1,000 | 9.0 ms |
| Checkpoint every 16,000 pages and 64 MB page cache | 8.5 ms |

## Views

Milliseconds. "From the disk" is one run after SQLite's and the system's caches were emptied. "Cached" is the median of the nine runs after it. The three sets are one series (`cpu_usage_ratio`), one metric with 16 series (`cpu_core_usage_ratio`), and all 80 series of a machine: 20 metrics, so 20 queries one after the other.

| View | Points | 1 series: disk | cached | 16 series: disk | cached | 80 series: disk | cached |
|---|---|---|---|---|---|---|---|
| 1 h | 300 | 5.1 | 0.2 | 8.3 | 1.6 | 44.6 | 9.8 |
| 1 h | 1,000 | 1.5 | 0.1 | 10.4 | 1.5 | 44.3 | 9.5 |
| 6 h | 300 | 3.3 | 0.5 | 33.6 | 8.1 | 152.8 | 42.9 |
| 6 h | 1,000 | 3.1 | 0.5 | 31.9 | 8.8 | 157.1 | 45.6 |
| 24 h | 300 | 9.3 | 1.9 | 120.6 | 31.5 | **530.1** | 162.7 |
| 24 h | 1,000 | 8.7 | 2.0 | 121.7 | 33.1 | **557.6** | 167.1 |
| 7 d | 300 | 19.5 | 3.6 | 313.4 | 58.9 | **1,238.6** | 295.8 |
| 7 d | 1,000 | 19.8 | 3.4 | 280.4 | 58.6 | **1,194.0** | 297.6 |
| 30 d | 300 | 9.7 | 1.5 | 129.9 | 25.3 | **536.9** | 127.6 |
| 30 d | 1,000 | 8.1 | 1.5 | 115.1 | 25.5 | **520.8** | 131.4 |

The latest query, over all 20 machines: 7.4 ms from the disk and 0.1 ms cached for one series each, 62.9 ms and 0.8 ms for 16 each.

7 days is the slowest view: it reads 10,080 buckets a series, against 5,760 samples at 24 hours and 4,320 buckets at 30 days. The number of points makes no difference, since every row is read either way.

### Where the time goes over 500 ms

Measured separately with throwaway code that isn't kept, on the database as the run left it (the 500 series below were added to a copy). The figures differ a little from the table's:

- **From the disk, it's the reads.** The 7-day view of 80 series read 37 MB, one 4 KB page at a time, and used 0.5 s of processor time in 1.4 s. Buckets are written in the order of time, so a series' pages lie scattered over the file. With the file rewritten by `VACUUM`, which puts them side by side, the same view took 0.32 s instead of 1.35 s.
- **Cached, it's the number of rows:** 0.35 to 0.4 µs each.

| What was tried, 80 series from the disk | 24 h | 7 d | 30 d |
|---|---|---|---|
| As it is, one query after the other | 0.50 s | 1.35 s | 0.59 s |
| Two queries at a time | 0.27 s | 0.73 s | 0.33 s |
| Six queries at a time | 0.14 s | 0.38 s | 0.17 s |
| After `VACUUM` (7 s, rewrites the whole file) | 0.17 s | 0.32 s | 0.14 s |

A 64 MB page cache didn't help (1.23 s against 1.22 s at 7 days). Reading through a memory map took 0.61 to 0.72 s instead of 1.22 s, but made the system read 938 MB from the disk instead of 33, so it isn't a gain on a hub with little memory.

**The UI sends a panel's queries at once, not one after the other.** The row with six at a time comes closest to that: the whole machine at 7 days in 0.38 s. It was measured in the store, without a browser. The hub runs at most eight reads at once, whoever asks.

**One metric with the most series a machine may have**, 500, in one query:

| View | From the disk | Cached |
|---|---|---|
| 7 d | 3.9 s | 1.9 s |
| 30 d | 1.7 s | 0.8 s |

Since the measurements, a read is limited to 10 seconds, waiting for its turn included, and at most eight run at once. Neither changes the figures: the slowest read took 3.9 s, and at most six ran at once. With several such queries at the same time, some could now reach the limit; that wasn't measured.

### Merging in Go or in SQL

The store reads the rows and merges them in Go. Measured with 16 series, cached, before the query was written:

| View | In Go | `GROUP BY` | A query per point |
|---|---|---|---|
| 7 d | 50 ms | 63 to 70 ms | 57 to 116 ms |
| 30 d | 24 ms | 32 to 38 ms | 43 to 105 ms |

## What it means

- **The tiers hold.** A panel with one metric of up to about 25 series stays under 500 ms even from the disk, at every range.
- **If more is needed**, the cheapest step for reading is several series at a time within one query, which the figures for parallel queries suggest. For ingest it's checkpointing less often. Neither is built: no view of an ordinary host needs it.
- **The size estimates in the documents are too low** and need correcting.
