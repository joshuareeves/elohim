import { describe, expect, it } from "vitest";

import type { MetricsSeries } from "../../screens/metrics";
import { groupTemperatures, hottestOf } from "./temperatureGroups";

function reading(name: string, sensor: string, group: string, values: number[]): MetricsSeries {
  const points: MetricsSeries["points"] = [];
  for (const [pointIndex, value] of values.entries())
    points.push([pointIndex * 1000, value, value - 1, value + 1]);

  return { name, labels: { sensor, group }, points };
}

const TemperatureSeries = "core.temperature_celsius";
const HighSeries = "core.temperature_high_celsius";
const CriticalSeries = "core.temperature_critical_celsius";

// AC-10: the internal grouped-temperatures panel.
describe("groupTemperatures", () => {
  const series = [
    reading(TemperatureSeries, "Core 0", "cpu", [50, 60]),
    reading(TemperatureSeries, "Core 1", "CPU", [55, 52]),
    reading(HighSeries, "Core 0", "cpu", [80]),
    reading(HighSeries, "Core 1", "cpu", [80]),
    reading(CriticalSeries, "Core 0", "cpu", [100]),
    reading(TemperatureSeries, "nvme0", "storage", [40]),
    reading(HighSeries, "nvme0", "storage", [70]),
    reading(TemperatureSeries, "acpitz", "", [35]),
    reading(TemperatureSeries, "mystery", "gpu", [45]),
  ];
  const grouped = groupTemperatures(series, "sensor", "group");

  it("groups sensors in a fixed order, unknown groups on the board", () => {
    const summary: string[] = [];
    for (const group of grouped.groups) {
      const names: string[] = [];
      for (const sensor of group.sensors) names.push(sensor.name);
      summary.push(`${group.name}: ${names.join(", ")}`);
    }
    expect(summary).toEqual(["CPU: Core 0, Core 1", "Storage: nvme0", "Board: acpitz, mystery"]);
  });

  it("draws each group's distinct high and critical marks once", () => {
    expect(grouped.groups[0]?.thresholds).toEqual([
      { value: 80, severity: "warning", label: "High" },
      { value: 100, severity: "critical", label: "Critical" },
    ]);
    expect(grouped.groups[2]?.thresholds).toEqual([]);
  });

  // Spec review S2: storage's 70 °C mark on the summary made a healthy 75 °C CPU read as a breach.
  it("draws on the summary only the marks every group shares", () => {
    expect(grouped.thresholds).toEqual([]);
    const shared = groupTemperatures(
      [
        reading(TemperatureSeries, "Core 0", "cpu", [50]),
        reading(HighSeries, "Core 0", "cpu", [80]),
        reading(CriticalSeries, "Core 0", "cpu", [100]),
        reading(TemperatureSeries, "nvme0", "storage", [40]),
        reading(HighSeries, "nvme0", "storage", [70]),
        reading(CriticalSeries, "nvme0", "storage", [100]),
      ],
      "sensor",
      "group",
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
    const result = groupTemperatures([sneaky], "constructor", "toString");
    expect(result.groups[0]?.name).toBe("Board");
    expect(result.groups[0]?.sensors[0]?.name).toBe("Sensor");
  });

  it("summarises each group by its hottest sensor at each moment", () => {
    const cpu = grouped.hottest[0];
    expect(cpu?.name).toBe("CPU");
    expect(cpu?.points).toEqual([
      [0, 55, 54, 56],
      [1000, 60, 59, 61],
    ]);
  });
});

describe("hottestOf", () => {
  it("keeps a spike on any sensor in the band", () => {
    expect(hottestOf([[[0, 50, 49, 90]], [[0, 60, 58, 61]]])).toEqual([[0, 60, 58, 90]]);
  });
});
