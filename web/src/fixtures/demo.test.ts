import { describe, expect, it } from "vitest";

import { PanelLoadError } from "../screens/dataSources";
import { demoMetrics } from "./demo";

const State = {
  metrics: [
    {
      name: "core.cpu_usage_ratio",
      labels: {},
      points: [
        [1000, 0.1, 0.1, 0.1],
        [2000, 0.2, 0.2, 0.2],
        [3000, 0.3, 0.3, 0.3],
      ],
    },
    {
      name: "core.temperature_celsius",
      labels: { sensor: "Core 0" },
      points: [[2000, 50, 50, 50]],
    },
    { name: "core.temperature_celsius", labels: { sensor: "nvme0" }, points: [[2000, 40, 40, 40]] },
  ],
};

// AC-14: the demo page answers metrics queries from the demo's state.
describe("demoMetrics", () => {
  it("answers with the series named, with the labels asked for, in the window", () => {
    const query = { panelId: "p", machineId: "demo", from: 1500, to: 2500, points: 300 };
    expect(demoMetrics(State, { ...query, series: ["core.cpu_usage_ratio"], labels: {} })).toEqual({
      pointIntervalMilliseconds: 1000,
      series: [{ name: "core.cpu_usage_ratio", labels: {}, points: [[2000, 0.2, 0.2, 0.2]] }],
    });
    expect(
      demoMetrics(State, {
        ...query,
        series: ["core.temperature_celsius"],
        labels: { sensor: "nvme0" },
      }).series,
    ).toEqual([
      {
        name: "core.temperature_celsius",
        labels: { sensor: "nvme0" },
        points: [[2000, 40, 40, 40]],
      },
    ]);
  });

  it("rejects a state whose metrics it can't read", () => {
    expect(() =>
      demoMetrics(
        { metrics: "none" },
        { panelId: "p", machineId: "demo", series: [], labels: {}, from: 0, to: 1, points: 300 },
      ),
    ).toThrow(PanelLoadError);
  });
});
