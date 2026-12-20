import { describe, expect, it } from "vitest";

import { type ChartLine, type ChartPoint, prepareChart } from "./chartModel";
import {
  describeLines,
  missingSince,
  momentAfterKey,
  pointAt,
  readingSteps,
  unbrokenRuns,
  valueExtent,
} from "./chartReading";

const Interval = 15_000;

function pointsAt(...times: number[]): ChartPoint[] {
  const points: ChartPoint[] = [];
  for (const time of times)
    points.push({ time, average: 2, minimum: 1, maximum: 3, interval: Interval });
  return points;
}

function lengths(runs: ChartPoint[][]): number[] {
  const counted: number[] = [];
  for (const run of runs) counted.push(run.length);
  return counted;
}

function lineOf(points: ChartPoint[], extra: Partial<ChartLine> = {}): ChartLine {
  return {
    key: "cpu",
    name: "CPU",
    color: "text-2",
    mirrored: false,
    stacked: false,
    hasThresholds: true,
    points,
    ...extra,
  };
}

// m1/host-screens AC-9: lines break where data is missing.
describe("unbrokenRuns", () => {
  it("is one run while points are at most 2.5 intervals apart", () => {
    expect(lengths(unbrokenRuns(pointsAt(0, 15_000, 45_000, 82_500)))).toEqual([4]);
  });

  it("breaks past 2.5 intervals, even by a millisecond", () => {
    expect(lengths(unbrokenRuns(pointsAt(0, 37_500)))).toEqual([2]);
    expect(lengths(unbrokenRuns(pointsAt(0, 37_501)))).toEqual([1, 1]);
  });

  it("leaves a point between two gaps alone", () => {
    expect(lengths(unbrokenRuns(pointsAt(0, 15_000, 100_000, 200_000, 215_000)))).toEqual([
      2, 1, 2,
    ]);
    expect(unbrokenRuns([])).toEqual([]);
  });

  it("judges live samples by 15 s, and the first of them by the history it follows", () => {
    const history = pointsAt(0, 600_000).map((point) => ({ ...point, interval: 600_000 }));
    // A bucket's point is at its start, so the next sample is up to a bucket later.
    expect(lengths(unbrokenRuns([...history, ...pointsAt(1_100_000, 1_115_000)]))).toEqual([4]);
    expect(lengths(unbrokenRuns([...history, ...pointsAt(1_100_000, 1_140_000)]))).toEqual([3, 1]);
    // Unmerged history, as at 1 h, is as close as the samples themselves.
    expect(lengths(unbrokenRuns([...pointsAt(0, 15_000), ...pointsAt(60_000)]))).toEqual([2, 1]);
  });
});

describe("pointAt", () => {
  const points = pointsAt(0, 15_000, 100_000);

  it("is the nearest point, if it's within one interval", () => {
    expect(pointAt(points, 14_000)?.time).toBe(15_000);
    expect(pointAt(points, 30_000)?.time).toBe(15_000);
    expect(pointAt(points, 30_001)).toBeUndefined();
    expect(pointAt(points, 84_999)).toBeUndefined();
    expect(pointAt(points, 85_000)?.time).toBe(100_000);
    expect(pointAt<ChartPoint>([], 0)).toBeUndefined();
  });
});

describe("momentAfterKey", () => {
  const steps = readingSteps([lineOf(pointsAt(0, 20_000)), lineOf(pointsAt(10_000, 20_000))]);

  it("steps through every moment any line has a point at", () => {
    expect(momentAfterKey("ArrowRight", steps, 0)).toBe(10_000);
    expect(momentAfterKey("ArrowLeft", steps, 20_000)).toBe(10_000);
    expect(momentAfterKey("ArrowLeft", steps, 0)).toBe(0);
    expect(momentAfterKey("ArrowRight", steps, 20_000)).toBe(20_000);
    expect(momentAfterKey("Home", steps, 20_000)).toBe(0);
    expect(momentAfterKey("End", steps, 0)).toBe(20_000);
  });

  it("goes on from a moment another chart set, and from the end if there's none", () => {
    expect(momentAfterKey("ArrowRight", steps, 12_345)).toBe(20_000);
    expect(momentAfterKey("ArrowLeft", steps, 12_345)).toBe(10_000);
    expect(momentAfterKey("ArrowLeft", steps, undefined)).toBe(10_000);
  });

  it("leaves other keys alone, and a chart without points", () => {
    expect(momentAfterKey("a", steps, 0)).toBeUndefined();
    expect(momentAfterKey("ArrowLeft", [], 0)).toBeUndefined();
  });
});

describe("valueExtent", () => {
  it("has zero, every band, the stack's top and the thresholds", () => {
    expect(valueExtent([lineOf(pointsAt(0))], [])).toEqual([0, 3]);
    expect(valueExtent([lineOf(pointsAt(0), { mirrored: true })], [{ value: 5 }])).toEqual([-3, 5]);
    const part = { key: "used", name: "Used", points: pointsAt(0) };
    expect(valueExtent(prepareChart([part, { ...part, key: "free" }], "partsOfWhole"), [])).toEqual(
      [0, 4],
    );
    expect(valueExtent([], [])).toEqual([0, 1]);
  });
});

describe("describeLines", () => {
  const timeText = (time: number) => `${String(time / 1000)} s`;

  it("says the range, each line's latest, lowest and highest, and since when there's no data", () => {
    const latest: ChartPoint = {
      time: 30_000,
      average: 5,
      minimum: 4,
      maximum: 6,
      interval: Interval,
    };
    const lines = [
      lineOf([...pointsAt(0, 15_000), latest]),
      lineOf(pointsAt(0, 60_000), { name: "eth0", sideName: "Receive", mirrored: true }),
    ];
    expect(describeLines(lines, { from: 0, to: 67_501 }, timeText, String)).toBe(
      "From 0 s to 67.501 s. " +
        "CPU: latest 5, lowest 1, highest 6, no data since 30 s. " +
        "eth0 Receive: latest 2, lowest 1, highest 3.",
    );
  });

  it("calls data missing at the end only past 2.5 intervals", () => {
    expect(missingSince(pointsAt(0), 37_500)).toBeUndefined();
    expect(missingSince(pointsAt(0), 37_501)).toBe(0);
  });
});
