# Spec m1/metrics-store

**Status:** Done · **Milestone:** M1 · **Depends on:** [m1/agent-enrollment](agent-enrollment.md), [m1/metrics-collection](metrics-collection.md) (the sample batch message) · [M1 index](README.md)

Core host metrics on the hub side: strict ingest limits, `MetricsStore` on SQLite, min/avg/max rollups, retention, and downsampled queries. The agent side is [m1/metrics-collection](metrics-collection.md).

## Decisions

- **Prometheus-style model** ([ARCHITECTURE §10.2](../../ARCHITECTURE.md#102-metrics)): a series is a namespace, a name and labels, written `namespace.name{labels}`; a sample is (series, timestamp, value). The namespace is `core` for the core collector and the module ID for a module, stamped by the agent from whichever produced the sample. A new metric is a new series, with no schema change.
- **Sizing:** ~10–20 hosts × ~50 series every 15 s, about 40–70 samples/s; about 700 MB on disk for 20 hosts, 1.1 GB at 80 series each ([benchmark](../../research/metrics-store-benchmark/README.md)).
- **Retention defaults (configurable):** raw ~15 s for 24 h; 1-minute rollups for 7 days; 10-minute rollups for 30 days, then deleted. **Rollups keep min, avg and max** per bucket, so short peaks survive downsampling.
- **Queries are downsampled server-side to the chart's width by merging buckets,** not LTTB: the store picks the finest tier whose retention covers the range (raw up to 24 hours, 1-minute up to 7 days, 10-minute beyond) and merges into at most `points` buckets (min of mins, max of maxes, average weighted by count). Each point is `[time, avg, min, max]`; raw samples count as min = avg = max. The dashboard chooses how to draw the band.
  - **Why not LTTB:** it thins a single line, so it can't recover a spike averaging already flattened. Keeping min and max per bucket does: a 30-second spike to 95% in a 5% hour still shows max 95% at 10-minute resolution.
  - **Confirmed by the spike (2026-12-17):** the user chose bucket merging from the charts in [docs/research/downsampling](../../research/downsampling/README.md). LTTB alone hid most spikes on long views; LTTB with a band kept them but needs two point lists on different time grids, for a line that mainly looks closer to raw. See **Downsampling spike** below.
- **Two queries:** history per machine (`name`, optional exact label filters, `from`, `to`, `points`: default 300, at most 1,000) and the latest sample per machine for a metric (the Hosts tiles). Live updates over WebSocket are `m1/ui-shell`'s.
- **All agent data is untrusted** (§5): strict parsing and size limits on everything an agent sends.
- **Rollups are updated as each sample is stored**, in the same transaction as the raw insert: its 1-minute and 10-minute buckets get min, max, sum and count (average = sum ÷ count when read). A repeated (series, timestamp) is caught by the raw table's uniqueness and skipped entirely, so it never touches a rollup; a backfilled sample updates its old buckets like a live one updates current ones.
  - **Why:** samples arrive late (backfill up to 24 hours) and twice (at-least-once delivery). A periodic rollup job would have to track and recompute buckets already rolled up. The cost, three writes per sample, is trivial at ~100 samples/s in batched transactions. The current bucket is always partial.
  - **Retention is a periodic job** deleting each tier past its age.
- **Metrics live in their own file, `metrics.db`** ([ARCHITECTURE §10.1](../../ARCHITECTURE.md#101-database)), with its own migrations. The main database is snapshotted before every migration and backed up on a schedule; about 1 GB of fast-changing samples would make both slow. Losing `metrics.db` loses only history, so a missing file is recreated empty with a warning. Series reference machines by ID across files; deleting a machine (M2) deletes its series explicitly.
- **`MetricsStore` is an interface** (§8), SQLite in v1, so VictoriaMetrics can replace it later.

- **Amended after agreement (2026-12-16):** series are keyed by namespace, name and labels (`m1/module-sdk`); the queries in ACs 11 and 12 take `namespace.name`.
- **Amended after agreement (2026-12-18),** from `m1/metrics-collection`'s question pass:
  - **AC 3 contradicted AC 5** on the 500-series limit: AC 3 now covers only what a batch's content decides, and AC 5 the series limit.
  - **AC 14 is new:** without it, no AC ran the real hub against the real agent's stream.
  - **Ending the stream is how the hub says "not stored":** a batch it can't store is left unacknowledged, never rejected.
  - **Some drops are normal on a healthy machine:** repeats after each certificate renewal (batches in flight are sent again), and samples just over 24 hours old after a long outage. AC 7's reasons keep them apart, so `m1/host-screens` can leave them out of its "metrics dropped" warning.
  - **Text that isn't valid UTF-8 can't be rejected batch by batch:** protobuf refuses to decode it, which ends the stream. An honest agent never sends any.
  - **The hub waits before it reopens a stream on the same connection** (1 s to 60 s with jitter, as for dialing): a store that keeps failing would otherwise reopen it in a tight loop, and the agent logs every opening.
  - **A batch's sample count is known only after decoding:** 1 MiB of empty samples decodes to tens of megabytes (review of `m1/metrics-collection` task a). The question pass decides whether such a batch is only rejected or also ends the stream.
  - **AC 11's label filters** need a prefix, since a label may be called `from` or `name`.
- **Tasks** *(2026-12-18)*: a = the store, rollups, per-sample drops, retention and its settings (ACs 4, 5, 8–10); b = ingest, the counts and the end-to-end test (ACs 2, 3, 6, 7, 14); c = the queries, the UI's client for them and the benchmark (ACs 11–13). In that order, since they share files and b and c need a's store.
- **Settled before building task a (AC 4, 5, 8–10)** *(pre-build question pass, 2026-12-18)*:
  - **The store's write takes a machine ID and one batch's checked samples** and returns how many it dropped by reason, or an error. One batch is one transaction, stored whole apart from its drops or not at all. Every per-sample decision is made there, when the batch is stored (not when it arrived), with one reading of the injected hub clock per batch.
  - **Drops, in this order, one reason each:** too old, too far ahead, over the series limit, repeated, too frequent. Exactly 24 hours old and exactly 60 seconds ahead are stored. Timestamps are compared with the two bounds, never subtracted, since any `int64` can arrive. A repeat with another value is still a repeat: the first one stays. A series is created only with its first stored sample.
  - **At most one sample per series in each second** (ruled by the owner): a second one in the same whole second of Unix time is dropped as too frequent. Without it, a compromised agent inside AC 6's limit could hold about 4.9 GB by inventing timestamps milliseconds apart, on the disk that also holds the main database and the audit log; with it, about 1.5 GB at 500 series. Honest agents send every 15 s. The price is that no metric can be finer than a second. Which of two samples in one second stays depends on their order, so the property test uses at most one. Known limit: a second one can be stored in the moment after retention deleted the first, just 24 hours old; it skews only its sender's own chart.
  - **"No samples left" (AC 5) means no row in any tier.** Counting only raw samples would delete a month of history when a machine is off for a day. The 500 limit counts every stored series, so one that stopped reporting keeps its place until its last 10-minute bucket goes, and isn't new when it returns. Places go in order of arrival, within a batch in the batch's order. Containers come and go far more, so M4 has to revisit this.
  - **A series is** its machine, namespace, name and label set, byte for byte. The labels are stored as one canonical text (JSON, names sorted), which the unique constraint needs and [ARCHITECTURE §10.1](../../ARCHITECTURE.md#101-database) allows for data whose shape the core can't know. Series IDs are never reused. Any series that passes the shared check is stored, also under an unknown name or namespace.
  - **Buckets** start at multiples of their length since the Unix epoch. A sum that would overflow stays at the largest finite value: two huge but valid samples must not make an average that JSON can't carry. The property test compares min, max and count exactly and the sum within a small relative tolerance, because floating-point addition depends on the order.
  - **One connection writes,** in a pool of its own, and others read, so transactions never fail on each other's locks.
  - **Opening `metrics.db`:**
    - **Missing:** created empty, with a warning; only an info line if `elohim.db` is new too (a first start).
    - **Unreadable** means SQLite says the file isn't a database or is corrupt when the hub opens or migrates it. Only then is it renamed aside. A full disk, missing permissions, a lock or a failed migration stops the hub, as for the other two files: renaming would throw away good history.
    - **A schema newer than the hub knows** (after a rollback) is renamed aside too, with an error naming both versions. *(Changed 2026-12-28 by [m2/upgrade](../m2/upgrade.md): the hub uses it, with a warning naming both versions, since migrations of `metrics.db` only ever add now.)*
    - **Files set aside** get a timestamp in their name, take their `-wal` and `-shm` files along, and are never overwritten or deleted by the hub. If the rename fails the hub doesn't start.
    - **Corruption that only shows later** is logged with the advice to remove the file and restart (known limit): checking the whole file at each start would take many seconds.
    - No snapshot before migrations, and no vacuum: the file reaches a steady size.
  - **Retention job:** at start and every 10 minutes, with the settings as they are then, deleting in pieces so ingest isn't held up. A sample's age is its own timestamp's, a bucket's its start's. A failed run is logged and the next one tries again. Lowering an age therefore deletes at the next run, without a confirmation; the audit entry has the old and new values. Raising one brings nothing back.
  - **Retention settings** are whole hours, as JSON numbers: `metricsRawRetentionHours` (24), `metricsOneMinuteRetentionHours` (168), `metricsTenMinuteRetentionHours` (720). `null` sets the default again, and reading always returns a value. **Bounds** (agreed with the owner): raw 24 hours to 7 days, 1-minute 24 hours to 30 days, 10-minute 24 hours to 2 years (17,520 hours). Raw can't go below 24 hours because a repeat is recognized by its raw row: an agent may resend anything up to 24 hours old, and without the row it would count twice in the rollups. The maximums stop a typo from filling the disk; with all three at their maximum a compromised agent could hold about 11.5 GB, which is accepted. Equal ages are allowed. A change is checked against the three values as they would be after it, and an error points at the fields that were sent. API only in M1.
  - **The hub's clock is trusted** (known limit): if it jumps a year ahead, the next run deletes everything.
  - **Order in the hub:** the store opens before the dialer starts; at a stop the dialer goes first, then the retention job, then the file.
- **Settled before building task b (AC 2, 3, 6, 7, 14)** *(pre-build question pass, 2026-12-18)*:
  - **No version handshake yet:** `m1/agent-update` isn't built. The stream opens when the machine comes up, at the first answered heartbeat, and that spec puts its handshake before it. An agent that answers Unimplemented isn't asked again on that connection.
  - **Every batch the hub reads is acknowledged, or the stream ends.** An agent waits for its answer, so a batch dropped in silence would stop its backfill for good. The acknowledgement goes out after the commit, in the order batches arrived, with whatever number the batch carried; the hub keys nothing on it. Unknown fields are ignored, since newer agents may send them.
  - **A batch over 2,000 samples is rejected and the stream then ends.** 1 MiB of empty samples takes some 50 MB decoded, and an honest agent never sends one; ending the stream makes the reopening wait bound them. The rejection goes out first, so a faulty agent drops the batch.
  - **The wait before reopening** is the dial backoff's: 1 s doubling to 60 s, starting over after a stream that stayed open 15 s. It applies to every way a stream ends or fails to open, and is kept per connection. The hub ends a stream by closing its side and reading until the agent's status arrives, then cancels after a timeout; the next one opens only once the old one is over, because an agent allows 16 calls at once and a heartbeat could be the seventeenth.
  - **The queue belongs to its stream** and holds 4 batches. When it is full the hub stops reading, which holds the agent back; gRPC's flow-control window is fixed at 64 KiB on the hub's connections, since it would otherwise grow to 16 MiB of unread data for a fast sender. What it holds when the stream ends is discarded, not stored: the agent sends it again.
  - **The rate limit counts every sample read,** stored, dropped or rejected, and at least 80 per batch, or a flood of one-sample batches would be thousands of transactions a second. A batch also counts by its encoded size, 1 MiB being a full second's worth, since decoding is work too: one sample can carry a megabyte of labels. None counts for more than 2,000, also one with far more samples, since that one ends its stream. It saves up one second's worth at most, and is kept per machine, so a new stream or connection gives no fresh allowance. Constants, on an injected clock.
  - **AC 6 is tested with two fakes:** one that behaves like the real agent (one backfill batch at a time, 80 samples each) and drains a day's backlog within 5 minutes; one that floods without waiting, while another machine's live batch is stored within 5 seconds and the flooding machine stays up. The promise is per machine, at about 80 series; a full buffer at 500 series takes about 8 minutes. How long the whole fleet takes after a hub outage is measured in AC 13.
  - **Counts** are kept in memory since the hub started, and change only when a batch is acknowledged. `GET /api/v1/machines` returns `rejectedBatches` and `droppedSamples`, each a list of `{reason, count, lastAt}` with only the reasons that happened. The time is what lets `m1/host-screens` say "now" instead of "ever". Rejection reasons are the shared `SampleRejectionReason` codes plus `emptyBatch` and `tooManySamples`.
  - **Rejections are logged** as the agent logs repeated events: at the start, a count at most once a minute, and at the end, with reason codes only. The agent's helper for it moves to `internal/shared`. No audit entries, as for a refused connection report.
  - **A stream that keeps failing** (an undecodable batch, or a store that can't write) is only logged. It isn't in the counts; `m1/host-screens` should instead show a machine that is up but has no recent samples, whatever the cause.
  - **During a renewal the stream keeps running.** Repeats afterwards are normal. If the renewal stalls, that can be up to 20 s past the certificate's expiry, which is accepted: the sender still holds the machine's key and can only add to its own series.
  - **Fuzzing:** one target takes raw bytes, decodes them as a batch and checks it: never a panic, and accepted exactly when it has 1 to 2,000 samples that each pass the shared check. Its seeds run in `task check`.
  - **Attribution** is tested with two enrolled agents sending the same series, each with a label naming the other.
  - **AC 14** runs the real dialer, ingest and store against the real agent server and buffer, with samples from the test. It holds the store so that a batch is stored but not acknowledged at the cut, and again at the renewal.
- **Settled before building task c (AC 11–13)** *(pre-build question pass, 2026-12-18)*:
  - **Request:** `from` and `to` are Unix milliseconds, both required, for `[from, to)`. `to` may lie in the future, since a browser's clock may be fast. A label filter is `label[mount]=/var`. 400 for: `from` not before `to`, times below 0 or past the year 9999, `points` outside 1 to 1,000, a name or label outside the shared limits, a filter given twice or empty, and any unknown parameter (`mount=/var` would otherwise return every mount). An unknown machine is 404. A valid name or filter that matches nothing is 200 with an empty list.
  - **Answer:** an object with the list of series, ordered by their labels so that lines keep their colors. A series with no points in the range is left out. Beside the list, `pointIntervalMilliseconds` says how far apart points normally are: the bucket's width, or 15 s for unmerged raw samples. Buckets without samples are left out, so a longer distance means missing data, and the chart breaks its line there ([m1/host-screens](host-screens.md); agreed with the owner). All matching series are returned, up to the 500 a machine can have, and the UI's own limit rises to match.
  - **Tier:** the finest whose retention covers `from`, with a minute's tolerance: the browser computes `from` as its now minus 24 hours, which is always a moment past the raw tier's edge when the hub reads it. If none covers it, the 10-minute tier. Nothing older than the tier's retention is returned, so answers don't depend on when the job last ran. After raising an age, charts have a hole until the tier has filled (known limit).
  - **Buckets** are aligned to the epoch and a multiple of the tier's own length (15 s for raw), the smallest that gives at most `points`. Widths and edges depend only on the request, so panels that ask for several names get the same times. Buckets at either end count whole. A point's time is its bucket's start.
  - **Nothing is merged when the range is short enough** for `points` collections at 15 s: raw samples come back at their own times. A series with more samples than `points` is merged all the same.
  - **Averages** are kept within their bucket's min and max, so none is ever infinite.
  - **Tests** compare times, min and max exactly and averages within a tight tolerance, with the clock advanced through all three tiers: inside each, across each edge, ending in the current bucket, with a gap, and for a series that starts late.
  - **Latest (AC 12)** is the newest raw sample by timestamp, whatever its age, as a flat list by machine and labels. A machine that is down keeps its last values for a day, and so does an unplugged disk: `m1/host-screens` decides from the timestamp what still counts as current. No filters.
  - **The UI's `fetchMetrics`** gets its implementation here, one request per name. Nothing else in the UI changes.
  - **Benchmark:** against the store, with an injected clock, not in `task check`. One full day through the store, with one machine's day arriving as backfill, and the rollup tiers filled to 7 and 30 days, since a one-day database would flatter the long views. Views are the range picker's five at 300 and 1,000 points, and the latest query; anything over 500 ms is pointed out. Results go under `docs/research/`, and every document that states a size is corrected from them.
  - **Sizes estimated beforehand,** from about 26 bytes per raw sample and 49 per bucket: roughly 1.4 GB for 20 machines × 80 series. The benchmark measured 23, 40 and 1.1 GB.
- **Found while building task c** *(2026-12-18)*:
  - **Retention goes before whole buckets:** nothing older than the tier's retention is returned, so the first bucket can be partial.
  - **"Short enough" (nothing merged)** means that the range touches at most `points` of the 15-second buckets.
  - **A request the browser gave up on isn't an error:** charts cancel requests whenever the range changes, so the hub doesn't log those as failed operations.
  - **A query gets 10 seconds,** waiting included, and at most 8 run at once. An agent that sends a sample a second in 500 series of one metric could otherwise make each view of it read for many seconds or minutes. Past the deadline the hub answers 503 with a reason and logs a warning. 500 honest series at 7 days took 3.9 s from the disk.
  - **The latest query refuses** unknown and repeated parameters too, like the history query.
  - **The UI refuses a label name outside the shared pattern** before sending: openapi-fetch encodes a filter's value but not its name.
  - **What the benchmark showed** ([benchmark](../../research/metrics-store-benchmark/README.md)): every view of one metric with 16 series takes at most 313 ms, also from the disk. A single query passes 500 ms from about 26 series at 7 days, and so do all 80 series of a machine asked one after the other. Nothing was built against that: a chart asks for one or a few metrics, at once.
  - **After a hub outage of a day the whole fleet takes about 37 minutes to catch up**, since the store has one writer, at about 4,100 samples/s. AC 6's "few minutes" is for one machine. Checkpointing less often would save about a third; not built, since a live batch waits only for the other machines' turns, some 0.4 s (20 batches of 19.5 ms; calculated, not measured).
- **For later milestones** (spec review, 2026-12-18): M2 decides whether lowering a retention age, which deletes history, needs a confirmation or step-up, and gives both queries a permission check. M4 decides whether 500 series per machine is enough with containers.

## Downsampling spike

The first task of this spec, before any query code. Throwaway code, not merged; the report and its charts are committed under `docs/research/downsampling/`.

- **Data:** synthetic series covering smooth (diurnal temperature), noisy (CPU at idle), spiky (rare 30-second spikes on a low base), steps (memory after a process starts), and bursty (network transfers). Raw at 15 s, rolled up into the 1-minute and 10-minute tiers exactly as the store would.
- **Candidates:**
  1. bucket merging with min/avg/max (the provisional choice);
  2. LTTB on the raw or rolled-up average;
  3. LTTB for the line plus a min/max band from bucket merging.
- **Views:** 1 hour, 24 hours, 7 days and 30 days, each at 300 and 1,000 points, the widths the dashboard uses.
- **Output:** for each series and view, the raw data (ground truth) charted beside each candidate, plus two numbers per candidate: how many raw spikes above a threshold are still visible, and the average deviation from the raw line.
- **Decision:** the user picks from the charts. If the provisional choice holds, nothing changes; otherwise the decision and the query ACs are updated before the query is built.

## Acceptance criteria

### Spike

1. The downsampling spike above is done first: its report and charts are committed under `docs/research/downsampling/`, and the user's choice is recorded in this spec before the query (AC 11) is built.

### Ingest

2. For each machine that's up, the hub opens `StreamMetrics` (after the version handshake, once `m1/agent-update` AC 1 adds it). Samples are attributed to the machine from the connection's certificate, never from anything in a batch.
3. Each batch is checked against the shared limits (`m1/metrics-collection` AC 2). A batch that breaks one its content alone decides (all but the 500-series limit, AC 5) is rejected whole: acknowledged as rejected so the agent drops it, logged, and counted for the machine. No batch can crash the hub or stop ingest for other machines; decoding and validation are fuzz-tested.
4. Samples older than 24 hours or more than 60 seconds ahead of the hub's clock, repeats of a stored (series, timestamp), and a second sample of a series in the same second, are dropped and counted, never stored.
5. At most 500 series per machine are stored. A sample for a new series beyond that is dropped and counted. A series with no samples left after retention is deleted.
6. The hub stores at most 2,000 samples a second per machine, acknowledging batches no faster, through a bounded queue per machine. A 24-hour backlog drains in a few minutes while other machines' live samples are still stored within seconds, tested with a fake agent flooding.
7. `GET /api/v1/machines` shows each machine's counts of rejected batches and dropped samples, by reason.

### Store

8. `MetricsStore` is an interface in the hub, implemented on SQLite in `metrics.db` (WAL, its own goose migrations). A missing file is recreated empty with a warning; an unreadable one is renamed aside, replaced, and an error logged.
9. Each stored sample updates its 1-minute and 10-minute buckets (min, max, sum, count) in the same transaction; a duplicate is skipped before it touches a rollup. A property test shows that samples arriving out of order, backfilled or repeated give the same rollups as the same samples arriving once, in order.
10. A periodic job deletes raw samples older than 24 hours, 1-minute buckets older than 7 days and 10-minute buckets older than 30 days. The three ages are hub settings, set through the API, validated (within the bounds in Decisions, each tier kept at least as long as the one before) and audited.

### Queries

11. `GET /api/v1/machines/{id}/metrics` takes `name` (`namespace.name`, e.g. `core.cpu_usage_ratio`), optional exact label filters, `from`, `to` and `points` (default 300, at most 1,000). It uses the finest tier whose retention covers `from`, merges into at most `points` buckets, and returns each matching series with its labels and `[time, avg, min, max]` points. Invalid input gives 400 as problem details. Tests compare results with a brute-force computation from raw samples.
12. `GET /api/v1/metrics/latest?name=…` (`namespace.name`) returns the newest sample of that metric for every machine and series, with its timestamp.
13. A benchmark ingests a simulated day for 20 machines × 80 series, including a 24-hour backfill, and records the size of `metrics.db` and the query times for each view. §10.2's size estimate is updated from it.

### End to end

14. An integration test runs the real hub against the real agent over mTLS with injected clocks: the hub opens the stream, samples reach the store, and after a cut and after a certificate renewal the buffered samples are stored once each.

## Out of scope

- Live updates over WebSocket (`m1/ui-shell`).
- Backing up `metrics.db` (with backups, later), deleting machines and their series (M2), alert evaluation (M3).
- Container metrics (M4) and a VictoriaMetrics backend (later).
