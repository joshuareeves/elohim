import { describe, expect, it } from "vitest";

import type { MetricsHistory, MetricsSeries } from "../../screens/metrics";
import { groupTemperatures } from "./temperatureGroups";

function reading(name: string, sensor: string, values: number[]): MetricsSeries {
  const points: MetricsSeries["points"] = [];
  for (const [pointIndex, value] of values.entries())
    points.push([pointIndex * 1000, value, value - 1, value + 1]);

  return { name, labels: { sensor }, points };
}

const Interval = 15_000;

function historyOf(...series: MetricsSeries[]): MetricsHistory {
  return { pointIntervalMilliseconds: Interval, series };
}

const TemperatureSeries = "core.temperature_celsius";
const HighSeries = "core.temperature_high_celsius";
const CriticalSeries = "core.temperature_critical_celsius";

// AC-10: the internal grouped-temperatures panel.
describe("groupTemperatures", () => {
  const history = historyOf(
    reading(TemperatureSeries, "coretemp_core_0", [50, 60]),
    reading(TemperatureSeries, "coretemp_core_1", [55, 52]),
    reading(HighSeries, "coretemp_core_0", [80]),
    reading(HighSeries, "coretemp_core_1", [80]),
    reading(CriticalSeries, "coretemp_core_0", [100]),
    reading(TemperatureSeries, "nvme_composite", [40]),
    reading(HighSeries, "nvme_composite", [70]),
    reading(TemperatureSeries, "acpitz", [35]),
    reading(TemperatureSeries, "pch_skylake", [45]),
  );
  const grouped = groupTemperatures(history, "sensor");

  it("groups sensors in a fixed order, the rest on the board", () => {
    const summary: string[] = [];
    for (const group of grouped.groups) {
      const names: string[] = [];
      for (const sensor of group.sensors) names.push(sensor.name);
      summary.push(`${group.name}: ${names.join(", ")}`);
    }
    expect(summary).toEqual([
      "CPU: coretemp_core_0, coretemp_core_1",
      "Storage: nvme_composite",
      "Board: acpitz, pch_skylake",
    ]);
  });

  it("draws each group's distinct high and critical marks once", () => {
    expect(grouped.groups[0]?.thresholds).toEqual([
      { value: 80, severity: "warning", label: "High" },
      // Only one of the two has it, so it says which.
      {
        value: 100,
        severity: "critical",
        label: "Critical",
        sources: ["coretemp_core_0"],
      },
    ]);
    expect(grouped.groups[2]?.thresholds).toEqual([]);
  });

  // m1/host-screens AC-10: lines of different sensors can't be told apart otherwise.
  it("names the sensors of a mark where a group's sensors have different ones", () => {
    const { groups, thresholds } = groupTemperatures(
      historyOf(
        reading(TemperatureSeries, "nvme_composite", [40]),
        reading(TemperatureSeries, "nvme_composite_2", [40]),
        reading(TemperatureSeries, "drivetemp", [40]),
        reading(HighSeries, "nvme_composite", [82]),
        reading(HighSeries, "nvme_composite_2", [82]),
        reading(HighSeries, "drivetemp", [60]),
        reading(CriticalSeries, "nvme_composite", [85]),
        reading(CriticalSeries, "nvme_composite_2", [85]),
        reading(CriticalSeries, "drivetemp", [85]),
      ),
      "sensor",
    );
    expect(groups[0]?.thresholds).toEqual([
      {
        value: 82,
        severity: "warning",
        label: "High",
        sources: ["nvme_composite", "nvme_composite_2"],
      },
      { value: 85, severity: "critical", label: "Critical" },
      { value: 60, severity: "warning", label: "High", sources: ["drivetemp"] },
    ]);
    // What every group has counts for all of the summary.
    for (const threshold of thresholds) expect(threshold).not.toHaveProperty("sources");
  });

  // m1/host-screens AC-10: some chips report the two the wrong way around.
  it("draws a high mark only if it's below the critical one", () => {
    const marksOf = (high: number, critical: number) =>
      groupTemperatures(
        historyOf(
          reading(TemperatureSeries, "i350bb_loc1", [50]),
          reading(HighSeries, "i350bb_loc1", [high]),
          reading(CriticalSeries, "i350bb_loc1", [critical]),
        ),
        "sensor",
      ).thresholds;
    const critical = { value: 110, severity: "critical", label: "Critical" };
    expect(marksOf(120, 110)).toEqual([critical]);
    expect(marksOf(110, 110)).toEqual([critical]);
    expect(marksOf(96, 110)).toEqual([{ value: 96, severity: "warning", label: "High" }, critical]);
  });

  // Spec review S2: storage's 70 °C mark on the summary made a healthy 75 °C CPU read as a breach.
  it("draws on the summary only the marks every group shares", () => {
    expect(grouped.thresholds).toEqual([]);
    const shared = groupTemperatures(
      historyOf(
        reading(TemperatureSeries, "coretemp_core_0", [50]),
        reading(HighSeries, "coretemp_core_0", [80]),
        reading(CriticalSeries, "coretemp_core_0", [100]),
        reading(TemperatureSeries, "nvme_composite", [40]),
        reading(HighSeries, "nvme_composite", [70]),
        reading(CriticalSeries, "nvme_composite", [100]),
      ),
      "sensor",
    );
    expect(shared.thresholds).toEqual([{ value: 100, severity: "critical", label: "Critical" }]);
  });

  // Labels come from agents: a label named like an inherited property is just a missing label.
  it("reads only a series' own labels", () => {
    const sneaky: MetricsSeries = {
      name: TemperatureSeries,
      labels: {},
      points: [[0, 40, 39, 41]],
    };
    const result = groupTemperatures(historyOf(sneaky), "constructor");
    expect(result.groups[0]?.name).toBe("Board");
    expect(result.groups[0]?.sensors[0]?.name).toBe("Sensor");
  });

  it("summarises each group by its hottest sensor at each moment", () => {
    const cpu = grouped.hottest[0];
    expect(cpu?.name).toBe("CPU");
    expect(cpu?.points).toEqual([
      { time: 0, average: 55, minimum: 54, maximum: 56, interval: Interval },
      { time: 1000, average: 60, minimum: 59, maximum: 61, interval: Interval },
    ]);
  });

  // m1/host-screens AC-9: a section's charts share one time span.
  it("keeps only what's within a section's time span", () => {
    const { groups, hottest } = groupTemperatures(history, "sensor", {
      from: 1000,
      to: 2000,
    });
    expect(groups.map((group) => group.name)).toEqual(["CPU"]);
    expect(hottest[0]?.points.map((point) => point.time)).toEqual([1000]);
  });
});
