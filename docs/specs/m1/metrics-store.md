# Spec m1/metrics-store

**Status:** Agreed · **Milestone:** M1 · **Depends on:** [m1/agent-enrollment](agent-enrollment.md), [m1/metrics-collection](metrics-collection.md) (the sample batch message) · [M1 index](README.md)

Core host metrics on the hub side: strict ingest limits, `MetricsStore` on SQLite, min/avg/max rollups, retention, and downsampled queries. The agent side is [m1/metrics-collection](metrics-collection.md).

## Decisions

- **Prometheus-style model** ([ARCHITECTURE §10.2](../../ARCHITECTURE.md#102-metrics)): a series is a namespace, a name and labels, written `namespace.name{labels}`; a sample is (series, timestamp, value). The namespace is `core` for the core collector and the module ID for a module, stamped by the agent from whichever produced the sample. A new metric is a new series, with no schema change.
- **Sizing:** ~10–20 hosts × ~50 series every 15 s, about 40–70 samples/s; tens of MB on disk.
- **Retention defaults (configurable):** raw ~15 s for 24 h; 1-minute rollups for 7 days; 10-minute rollups for 30 days, then deleted. **Rollups keep min, avg and max** per bucket, so short peaks survive downsampling.
- **Queries are downsampled server-side to the chart's width by merging buckets,** not LTTB: the store picks the finest tier whose retention covers the range (raw up to 24 hours, 1-minute up to 7 days, 10-minute beyond) and merges into at most `points` buckets (min of mins, max of maxes, average weighted by count). Each point is `[time, avg, min, max]`; raw samples count as min = avg = max. The dashboard chooses how to draw the band.
  - **Why not LTTB:** it thins a single line, so it can't recover a spike averaging already flattened. Keeping min and max per bucket does: a 30-second spike to 95% in a 5% hour still shows max 95% at 10-minute resolution.
  - **Confirmed by the spike (2026-12-17):** the user chose bucket merging from the charts in [docs/research/downsampling](../../research/downsampling/README.md). LTTB alone hid most spikes on long views; LTTB with a band kept them but needs two point lists on different time grids, for a line that mainly looks closer to raw. See **Downsampling spike** below.
- **Two queries:** history per machine (`name`, optional exact label filters, `from`, `to`, `points`: default 300, at most 1,000) and the latest sample per machine for a metric (the Hosts tiles). Live updates over WebSocket are `m1/ui-shell`'s.
- **All agent data is untrusted** (§5): strict parsing and size limits on everything an agent sends.
- **Rollups are updated as each sample is stored**, in the same transaction as the raw insert: its 1-minute and 10-minute buckets get min, max, sum and count (average = sum ÷ count when read). A repeated (series, timestamp) is caught by the raw table's uniqueness and skipped entirely, so it never touches a rollup; a backfilled sample updates its old buckets like a live one updates current ones.
  - **Why:** samples arrive late (backfill up to 24 hours) and twice (at-least-once delivery). A periodic rollup job would have to track and recompute buckets already rolled up. The cost, three writes per sample, is trivial at ~100 samples/s in batched transactions. The current bucket is always partial.
  - **Retention is a periodic job** deleting each tier past its age.
- **Metrics live in their own file, `metrics.db`** ([ARCHITECTURE §10.1](../../ARCHITECTURE.md#101-database)), with its own migrations. The main database is snapshotted before every migration and backed up on a schedule; a few hundred MB of fast-changing samples would make both slow. Losing `metrics.db` loses only history, so a missing file is recreated empty with a warning. Series reference machines by ID across files; deleting a machine (M2) deletes its series explicitly.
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

2. For each machine that's up, the hub opens `StreamMetrics` after the version handshake (`m1/agent-update` AC 1). Samples are attributed to the machine from the connection's certificate, never from anything in a batch.
3. Each batch is checked against the shared limits (`m1/metrics-collection` AC 2). A batch that breaks one its content alone decides (all but the 500-series limit, AC 5) is rejected whole: acknowledged as rejected so the agent drops it, logged, and counted for the machine. No batch can crash the hub or stop ingest for other machines; decoding and validation are fuzz-tested.
4. Samples older than 24 hours or more than 60 seconds ahead of the hub's clock, and repeats of a stored (series, timestamp), are dropped and counted, never stored.
5. At most 500 series per machine are stored. A sample for a new series beyond that is dropped and counted. A series with no samples left after retention is deleted.
6. The hub stores at most 2,000 samples a second per machine, acknowledging batches no faster, through a bounded queue per machine. A 24-hour backlog drains in a few minutes while other machines' live samples are still stored within seconds, tested with a fake agent flooding.
7. `GET /api/v1/machines` shows each machine's counts of rejected batches and dropped samples, by reason.

### Store

8. `MetricsStore` is an interface in the hub, implemented on SQLite in `metrics.db` (WAL, its own goose migrations). A missing file is recreated empty with a warning; an unreadable one is renamed aside, replaced, and an error logged.
9. Each stored sample updates its 1-minute and 10-minute buckets (min, max, sum, count) in the same transaction; a duplicate is skipped before it touches a rollup. A property test shows that samples arriving out of order, backfilled or repeated give the same rollups as the same samples arriving once, in order.
10. A periodic job deletes raw samples older than 24 hours, 1-minute buckets older than 7 days and 10-minute buckets older than 30 days. The three ages are hub settings, set through the API, validated (positive, each tier kept at least as long as the one before) and audited.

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
