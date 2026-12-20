import { describe, expect, it } from "vitest";

import type { MetricsHistory, MetricsPoint } from "../../screens/metrics";
import { type ChartLine, prepareChart } from "../chart/chartModel";
import { chartSeriesOf, type SeriesOptions } from "./chartSeries";

const ReceiveSeries = "core.network_receive_bytes_per_second";
const TransmitSeries = "core.network_transmit_bytes_per_second";
const ExamplePoint: MetricsPoint = [1000, 2, 1, 3];

function historyOf(...series: [name: string, labels: Record<string, string>][]): MetricsHistory {
  const history: MetricsHistory = { pointIntervalMilliseconds: 15_000, series: [] };
  for (const [name, labels] of series)
    history.series.push({ name, labels, points: [ExamplePoint] });
  return history;
}

function linesOf(history: MetricsHistory, metricNames: string[], options: SeriesOptions) {
  return prepareChart(chartSeriesOf(history, metricNames, options), options.seriesKind);
}

function namesOf(named: { name: string }[]): string[] {
  const names: string[] = [];
  for (const { name } of named) names.push(name);
  return names;
}

function drawnAs(lines: ChartLine[]): string[] {
  const drawn: string[] = [];
  for (const { name, color, mirrored } of lines)
    drawn.push(`${name}:${color}${mirrored ? ":mirrored" : ""}`);
  return drawn;
}

// m1/host-screens AC-9: the declaration leaves out, orders and names label values.
describe("chartSeriesOf", () => {
  const load = historyOf(
    ["core.load_average", { window: "15m" }],
    ["core.load_average", { window: "1m" }],
    ["core.load_average", { window: "30m" }],
    ["core.load_average", { window: "5m" }],
  );

  it("orders and names label values as declared, the others after them", () => {
    const series = chartSeriesOf(load, ["core.load_average"], {
      labelKey: "window",
      labelValues: [
        { value: "1m", name: "1 min" },
        { value: "5m" },
        { value: "15m", name: "15 min" },
      ],
    });
    expect(namesOf(series)).toEqual(["1 min", "5m", "15 min", "30m"]);
  });

  it("leaves out omitted label values", () => {
    const states = historyOf(
      ["core.cpu_time_ratio", { state: "idle" }],
      ["core.cpu_time_ratio", { state: "user" }],
      ["core.cpu_time_ratio", {}],
    );
    const series = chartSeriesOf(states, ["core.cpu_time_ratio"], {
      labelKey: "state",
      omittedLabelValues: ["idle"],
    });
    expect(namesOf(series)).toEqual(["user", "cpu time ratio"]);
  });

  // Labels come from agents: one named like an inherited property is only a label.
  it("reads only a series' own labels", () => {
    const series = chartSeriesOf(historyOf(["core.x", {}]), ["core.x"], {
      labelKey: "constructor",
      omittedLabelValues: ["x"],
    });
    expect(namesOf(series)).toEqual(["x"]);
  });

  it("puts metrics in the binding's order, with a missing part's place left free", () => {
    const memory = historyOf(["core.memory_free_bytes", {}], ["core.memory_used_bytes", {}]);
    const lines = linesOf(
      memory,
      ["core.memory_used_bytes", "core.memory_cached_bytes", "core.memory_free_bytes"],
      { seriesKind: "partsOfWhole" },
    );
    expect(drawnAs(lines)).toEqual(["memory used bytes:text", "memory free bytes:text-secondary"]);
  });

  it("gives a labelled part the place of its declared value", () => {
    const parts = historyOf(["core.x", { part: "free" }], ["core.x", { part: "used" }]);
    const lines = linesOf(parts, ["core.x"], {
      seriesKind: "partsOfWhole",
      labelKey: "part",
      labelValues: [{ value: "used" }, { value: "cached" }, { value: "free" }],
    });
    expect(drawnAs(lines)).toEqual(["used:text", "free:text-secondary"]);
  });

  it("draws a pair with a label as one color for each interface, mirrored", () => {
    const history = historyOf(
      [ReceiveSeries, { interface: "eth0" }],
      [ReceiveSeries, { interface: "eth1" }],
      [TransmitSeries, { interface: "eth0" }],
      [TransmitSeries, { interface: "eth1" }],
    );
    const options: SeriesOptions = {
      seriesKind: "pair",
      names: { [ReceiveSeries]: "Receive", [TransmitSeries]: "Transmit" },
    };
    const lines = linesOf(history, [ReceiveSeries, TransmitSeries], {
      ...options,
      labelKey: "interface",
    });
    expect(drawnAs(lines)).toEqual([
      "eth0:dusty-oxblood",
      "eth1:dusty-mesa",
      "eth0:dusty-oxblood:mirrored",
      "eth1:dusty-mesa:mirrored",
    ]);
    expect(lines[3]?.sideName).toBe("Transmit");

    const totals = historyOf([ReceiveSeries, {}], [TransmitSeries, {}]);
    expect(drawnAs(linesOf(totals, [ReceiveSeries, TransmitSeries], options))).toEqual([
      "Receive:text-2",
      "Transmit:text-2:mirrored",
    ]);
  });

  it("keeps only the points in the section's time span", () => {
    const [series] = chartSeriesOf(load, ["core.load_average"], {}, { from: 0, to: 999 });
    expect(series?.points).toEqual([]);
  });
});
