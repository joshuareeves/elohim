import { describe, expect, it } from "vitest";

import type { MetricsPoint } from "../../screens/metrics";
import { type ChartSeries, otherKey, prepareChart, spreadLabels } from "./chartModel";

function series(key: string, averages: number[], extra: Partial<ChartSeries> = {}): ChartSeries {
  const points: MetricsPoint[] = [];
  for (const [pointIndex, average] of averages.entries())
    points.push([pointIndex * 1000, average, average - 1, average + 1]);

  return { key, name: key.toUpperCase(), points, ...extra };
}

function colors(lines: ReturnType<typeof prepareChart>): string[] {
  const found: string[] = [];
  for (const chartLine of lines)
    found.push(`${chartLine.key}:${chartLine.color}${chartLine.mirrored ? ":mirrored" : ""}`);
  return found;
}

// AC-11: series colors follow the style guide's chart rules.
describe("prepareChart", () => {
  it("draws one series light grey", () => {
    expect(colors(prepareChart([series("cpu", [1])], "single"))).toEqual(["cpu:text-2"]);
    expect(colors(prepareChart([series("cpu", [1])], undefined))).toEqual(["cpu:text-2"]);
  });

  it("mirrors the second of a pair around the axis, both grey", () => {
    expect(colors(prepareChart([series("read", [1]), series("write", [1])], "pair"))).toEqual([
      "read:text-2",
      "write:text-2:mirrored",
    ]);
  });

  it("shades parts of a whole in visible greys, in order", () => {
    const parts = [series("used", [3]), series("cached", [2]), series("free", [1])];
    expect(colors(prepareChart(parts, "partsOfWhole"))).toEqual([
      "used:text",
      "cached:text-2",
      "free:text-secondary",
    ]);
  });

  // The guide has three shades; the schema caps a declared parts chart at
  // three series, and labels that fan out into more get categories instead.
  it("draws more than three parts as categories, never merging parts", () => {
    const parts = [series("a", [4]), series("b", [3]), series("c", [2]), series("d", [1])];
    expect(colors(prepareChart(parts, "partsOfWhole"))).toEqual([
      "a:dusty-oxblood",
      "b:dusty-mesa",
      "c:dusty-lavender",
      "d:dusty-sandstone",
    ]);
  });

  it("draws hosts in their identity colors, grey when unknown", () => {
    const hosts = [series("nas", [1], { identity: "pink" }), series("new", [1])];
    expect(colors(prepareChart(hosts, "hosts"))).toEqual([
      "nas:identity-pink",
      "new:text-secondary",
    ]);
  });

  it("gives categories the dusty palette in order", () => {
    const categories = [series("a", [1]), series("b", [1]), series("c", [1])];
    expect(colors(prepareChart(categories, "categories"))).toEqual([
      "a:dusty-oxblood",
      "b:dusty-mesa",
      "c:dusty-lavender",
    ]);
  });

  it("keeps the five largest categories in their order and sums the rest as Other in grey", () => {
    const categories = [
      series("small", [1]),
      series("a", [50]),
      series("b", [40]),
      series("tiny", [2, 2]),
      series("c", [30]),
      series("d", [20]),
      series("e", [10]),
    ];
    const lines = prepareChart(categories, "categories");
    expect(colors(lines)).toEqual([
      "a:dusty-oxblood",
      "b:dusty-mesa",
      "c:dusty-lavender",
      "d:dusty-sandstone",
      "e:dusty-scrub",
      `${otherKey}:text-secondary`,
    ]);
    const other = lines[5];
    expect(other?.name).toBe("Other");
    // Summed at each time, band too.
    expect(other?.points).toEqual([
      { time: 0, average: 3, minimum: 1, maximum: 5 },
      { time: 1000, average: 2, minimum: 1, maximum: 3 },
    ]);
  });

  it("falls back to categories when the series don't fit the kind", () => {
    const three = [series("a", [1]), series("b", [1]), series("c", [1])];
    expect(colors(prepareChart(three, "pair"))[0]).toBe("a:dusty-oxblood");
    expect(colors(prepareChart(three, "single"))[0]).toBe("a:dusty-oxblood");
  });

  // Points come from agents: only four finite numbers are drawn.
  it("drops points that aren't four finite numbers", () => {
    const broken: ChartSeries = {
      key: "cpu",
      name: "CPU",
      points: [
        [0, 1, 0, 2],
        [1000, Number.NaN, 0, 2],
        [2000, 1, Number.NEGATIVE_INFINITY, 2],
      ],
    };
    expect(prepareChart([broken], "single")[0]?.points).toHaveLength(1);
  });
});

describe("spreadLabels", () => {
  it("leaves labels that are far enough apart", () => {
    expect(spreadLabels([10, 50, 90], 16, 0, 100)).toEqual([10, 50, 90]);
  });

  it("pushes close labels apart, keeping their order", () => {
    expect(spreadLabels([50, 40, 45], 16, 0, 200)).toEqual([72, 40, 56]);
  });

  it("keeps labels inside the plot", () => {
    expect(spreadLabels([98, 99, 100], 16, 0, 100)).toEqual([68, 84, 100]);
    expect(spreadLabels([0, 0], 16, 0, 100)).toEqual([0, 16]);
  });
});
