import { describe, expect, it } from "vitest";

import type { Panel } from "../api/screen.gen";
import { appendSamples, resolveLiveTopics } from "./liveUpdates";
import type { MetricsSeries } from "./metrics";

function panelWith(live: Panel["live"]): Panel {
  return {
    id: "panel",
    type: "stat",
    layout: { span: 3 },
    binding: { kind: "api", operation: "getVersion" },
    live,
  };
}

// AC-13: a panel follows the topics its live field names, on this page.
describe("resolveLiveTopics", () => {
  it("follows one topic per series, on the route's machine", () => {
    const panel = panelWith({
      topic: "metricSamples",
      machine: { route: "id" },
      series: ["core.cpu_usage_ratio", "core.uptime_seconds"],
    });
    expect(resolveLiveTopics(panel, { id: "nas" }).topics).toEqual([
      { kind: "metricSamples", machineId: "nas", series: "core.cpu_usage_ratio" },
      { kind: "metricSamples", machineId: "nas", series: "core.uptime_seconds" },
    ]);
  });

  // m1/host-screens AC-4 (settled: live updates).
  it("follows the fleet, which has no machine", () => {
    expect(resolveLiveTopics(panelWith({ topic: "fleet" }), {}).topics).toEqual([
      { kind: "fleet" },
    ]);
  });

  it("keeps a module events topic's narrowing", () => {
    const panel = panelWith({
      topic: "moduleEvents",
      machine: { value: "nas" },
      module: "backup",
      event: "snapshot_taken",
    });
    expect(resolveLiveTopics(panel, {})).toEqual({
      topics: [{ kind: "moduleEvents", machineId: "nas" }],
      module: "backup",
      event: "snapshot_taken",
    });
  });

  it("follows nothing without a live field, a machine, or a machine the hub accepts", () => {
    expect(resolveLiveTopics(panelWith(undefined), {}).topics).toEqual([]);
    const fromRoute = panelWith({ topic: "machineState", machine: { route: "id" } });
    expect(resolveLiveTopics(fromRoute, {}).topics).toEqual([]);
    expect(resolveLiveTopics(fromRoute, { id: "nas.local" }).topics).toEqual([]);
  });
});

const Minute = 60_000;

function cpuSeries(points: MetricsSeries["points"]): MetricsSeries {
  return { name: "core.cpu_usage_ratio", labels: {}, points };
}

// AC-13: metric samples append to a metrics panel's series, within its range.
describe("appendSamples", () => {
  it("appends each sample as a raw point, leaving the given series as they are", () => {
    const current = [cpuSeries([[10 * Minute, 0.2, 0.1, 0.3]])];
    const next = appendSamples(
      current,
      "core.cpu_usage_ratio",
      [{ labels: {}, time: 11 * Minute, value: 0.5 }],
      {},
      60 * Minute,
      11 * Minute,
    ).series;
    expect(next[0]?.points).toEqual([
      [10 * Minute, 0.2, 0.1, 0.3],
      [11 * Minute, 0.5, 0.5, 0.5],
    ]);
    expect(current[0]?.points).toHaveLength(1);
  });

  // m1/host-screens AC-9: samples are judged by 15 s, also after a merged history.
  it("says from when on a series' points are samples", () => {
    const append = (current: MetricsSeries[], time: number) =>
      appendSamples(
        current,
        "core.cpu_usage_ratio",
        [{ labels: {}, time, value: 0.5 }],
        {},
        60 * Minute,
        time,
      ).series;
    const once = append([cpuSeries([[10 * Minute, 0.2, 0.1, 0.3]])], 11 * Minute);
    expect(once[0]?.firstAppendedTime).toBe(11 * Minute);
    expect(append(once, 12 * Minute)[0]?.firstAppendedTime).toBe(11 * Minute);
  });

  it("skips a sample the series already has", () => {
    const current = [cpuSeries([[10 * Minute, 0.2, 0.2, 0.2]])];
    const next = appendSamples(
      current,
      "core.cpu_usage_ratio",
      [{ labels: {}, time: 10 * Minute, value: 0.9 }],
      {},
      60 * Minute,
      10 * Minute,
    ).series;
    expect(next[0]?.points).toEqual([[10 * Minute, 0.2, 0.2, 0.2]]);
  });

  it("drops points that fall out of the range", () => {
    const current = [
      cpuSeries([
        [0, 0.1, 0.1, 0.1],
        [30 * Minute, 0.2, 0.2, 0.2],
      ]),
    ];
    const next = appendSamples(
      current,
      "core.cpu_usage_ratio",
      [{ labels: {}, time: 61 * Minute, value: 0.3 }],
      {},
      60 * Minute,
      61 * Minute,
    ).series;
    expect(next[0]?.points.map((point) => point[0])).toEqual([30 * Minute, 61 * Minute]);
  });

  it("matches samples to series by their labels, and starts a series for new ones the binding wants", () => {
    const core0 = { name: "core.temperature_celsius", labels: { sensor: "Core 0" }, points: [] };
    const next = appendSamples(
      [core0],
      "core.temperature_celsius",
      [
        { labels: { sensor: "Core 0" }, time: Minute, value: 50 },
        { labels: { sensor: "nvme0" }, time: Minute, value: 40 },
      ],
      {},
      60 * Minute,
      Minute,
    ).series;
    expect(next).toEqual([
      { ...core0, points: [[Minute, 50, 50, 50]], firstAppendedTime: Minute },
      {
        name: "core.temperature_celsius",
        labels: { sensor: "nvme0" },
        points: [[Minute, 40, 40, 40]],
        firstAppendedTime: Minute,
      },
    ]);

    const filtered = appendSamples(
      [],
      "core.temperature_celsius",
      [{ labels: { sensor: "nvme0" }, time: Minute, value: 40 }],
      { sensor: "Core 0" },
      60 * Minute,
      Minute,
    ).series;
    expect(filtered).toEqual([]);
  });

  it("keeps at most 10,000 points, dropping the oldest", () => {
    const points: MetricsSeries["points"] = [];
    for (let second = 0; second < 10_000; second += 1) points.push([second * 1000, 0.1, 0.1, 0.1]);
    const next = appendSamples(
      [cpuSeries(points)],
      "core.cpu_usage_ratio",
      [{ labels: {}, time: 10_000_000, value: 0.2 }],
      {},
      30 * 24 * 60 * Minute,
      10_000_000,
    ).series;
    expect(next[0]?.points).toHaveLength(10_000);
    expect(next[0]?.points[0]?.[0]).toBe(1000);
  });

  // Event data is hostile: a stream of new label sets can't grow a panel
  // past what a metrics answer may hold (MaximumSeries).
  it("starts no series past the 500 a metrics answer may hold", () => {
    const current: MetricsSeries[] = [];
    for (let sensor = 0; sensor < 500; sensor += 1) {
      current.push({
        name: "core.temperature_celsius",
        labels: { sensor: `sensor${String(sensor)}` },
        points: [[Minute, 40, 40, 40]],
      });
    }
    const next = appendSamples(
      current,
      "core.temperature_celsius",
      [
        { labels: { sensor: "sensor999" }, time: 2 * Minute, value: 41 },
        { labels: { sensor: "sensor0" }, time: 2 * Minute, value: 42 },
      ],
      {},
      60 * Minute,
      2 * Minute,
    ).series;
    expect(next).toHaveLength(500);
    expect(next[0]?.points.map((point) => point[0])).toEqual([Minute, 2 * Minute]);
    expect(next.some((series) => series.labels.sensor === "sensor999")).toBe(false);
  });

  it("drops a series of its name whose newest point has left the range", () => {
    const stale = { name: "core.temperature_celsius", labels: { sensor: "gone" }, points: [] };
    const next = appendSamples(
      [
        { ...stale, points: [[0, 40, 40, 40]] },
        { ...stale, labels: { sensor: "empty" } },
        { ...stale, labels: { sensor: "Core 0" }, points: [[50 * Minute, 45, 45, 45]] },
      ],
      "core.temperature_celsius",
      [{ labels: { sensor: "Core 0" }, time: 61 * Minute, value: 46 }],
      {},
      60 * Minute,
      61 * Minute,
    ).series;
    expect(next.map((series) => series.labels.sensor)).toEqual(["empty", "Core 0"]);
  });

  // Fix round 2, B1: a binding's other series, which live samples don't
  // feed, keep what the fetch gave them however old.
  it("keeps series of other names, however old their newest point", () => {
    const highMark = {
      name: "core.temperature_high_celsius",
      labels: { sensor: "Core 0" },
      points: [[0, 80, 80, 80]] as MetricsSeries["points"],
    };
    const next = appendSamples(
      [highMark, { ...highMark, name: "core.temperature_celsius", points: [] }],
      "core.temperature_celsius",
      [{ labels: { sensor: "Core 0" }, time: 61 * Minute, value: 46 }],
      {},
      60 * Minute,
      61 * Minute,
    ).series;
    expect(next[0]).toEqual(highMark);
    expect(next[1]?.points).toEqual([[61 * Minute, 46, 46, 46]]);
  });

  it("frees the place of a series that left the range for a new one", () => {
    const current: MetricsSeries[] = [];
    for (let sensor = 0; sensor < 500; sensor += 1) {
      current.push({
        name: "core.temperature_celsius",
        labels: { sensor: `sensor${String(sensor)}` },
        points: [[sensor === 0 ? 0 : 30 * Minute, 40, 40, 40]],
      });
    }
    const next = appendSamples(
      current,
      "core.temperature_celsius",
      [{ labels: { sensor: "new" }, time: 61 * Minute, value: 41 }],
      {},
      60 * Minute,
      61 * Minute,
    ).series;
    expect(next).toHaveLength(500);
    expect(next[499]?.labels).toEqual({ sensor: "new" });
  });

  // Fix round 2, W1: the panel can say why it stopped moving.
  it("counts the samples it drops for their date", () => {
    const appended = appendSamples(
      [],
      "core.cpu_usage_ratio",
      [
        { labels: {}, time: 39 * Minute, value: 0.1 },
        { labels: {}, time: 102 * Minute, value: 0.9 },
        { labels: {}, time: 100 * Minute, value: 0.4 },
        { labels: { other: "x" }, time: 100 * Minute, value: 0.4 },
      ],
      { other: "y" },
      60 * Minute,
      100 * Minute,
    );
    expect(appended.samplesOutOfRange).toBe(2);
    expect(appended.series).toEqual([]);
  });

  it("drops samples dated before the range, or more than a minute after now", () => {
    const now = 100 * Minute;
    const next = appendSamples(
      [cpuSeries([[50 * Minute, 0.2, 0.2, 0.2]])],
      "core.cpu_usage_ratio",
      [
        { labels: {}, time: 39 * Minute, value: 0.1 },
        { labels: {}, time: now + 2 * Minute, value: 0.9 },
        { labels: {}, time: now + Minute, value: 0.4 },
      ],
      {},
      60 * Minute,
      now,
    ).series;
    expect(next[0]?.points.map((point) => point[0])).toEqual([50 * Minute, now + Minute]);

    for (const time of [39 * Minute, Number.MAX_SAFE_INTEGER]) {
      const started = appendSamples(
        [],
        "core.cpu_usage_ratio",
        [{ labels: {}, time, value: 0.9 }],
        {},
        60 * Minute,
        now,
      ).series;
      expect(started).toEqual([]);
    }
  });
});
