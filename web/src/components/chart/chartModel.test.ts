import { describe, expect, it } from "vitest";

import type { MetricsPoint } from "../../screens/metrics";
import {
  categoryPlaces,
  type ChartPoint,
  chartPoints,
  type ChartSeries,
  mergePoints,
  OtherKey,
  prepareChart,
  spreadLabels,
} from "./chartModel";

const Interval = 1000;

function pointsOf(averages: (number | undefined)[]): ChartPoint[] {
  const points: MetricsPoint[] = [];
  for (const [pointIndex, average] of averages.entries()) {
    if (average !== undefined)
      points.push([pointIndex * Interval, average, average - 1, average + 1]);
  }

  return chartPoints({ name: "core.example", labels: {}, points }, Interval);
}

/** A series with a point each second; an undefined average leaves its moment out. */
function series(
  key: string,
  averages: (number | undefined)[],
  extra: Partial<ChartSeries> = {},
): ChartSeries {
  return { key, name: key.toUpperCase(), points: pointsOf(averages), ...extra };
}

function timesOf(points: ChartPoint[] | undefined): number[] {
  const times: number[] = [];
  for (const point of points ?? []) times.push(point.time);
  return times;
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
      `${OtherKey}:text-secondary`,
    ]);
    const other = lines[5];
    // It says what it is.
    expect(other?.name).toBe("Other (sum)");
    // Summed at each time, band too.
    expect(other?.points).toEqual([
      { time: 0, average: 3, minimum: 1, maximum: 5, interval: Interval },
      { time: 1000, average: 2, minimum: 1, maximum: 3, interval: Interval },
    ]);
  });

  it("falls back to categories when the series don't fit the kind", () => {
    const three = [series("a", [1]), series("b", [1]), series("c", [1])];
    expect(colors(prepareChart(three, "pair"))[0]).toBe("a:dusty-oxblood");
    expect(colors(prepareChart(three, "single"))[0]).toBe("a:dusty-oxblood");
  });

  it("gives no line for a series without points", () => {
    expect(colors(prepareChart([series("a", []), series("b", [1])], "categories"))).toEqual([
      "b:dusty-mesa",
    ]);
  });
});

// m1/host-screens AC-9: what the charts need for the host page.
describe("chartPoints", () => {
  function metricsSeries(points: MetricsPoint[], firstAppendedTime?: number) {
    return { name: "core.cpu_usage_ratio", labels: {}, points, firstAppendedTime };
  }

  // Points come from agents: only four finite numbers are drawn.
  it("drops points that aren't four finite numbers", () => {
    const points = chartPoints(
      metricsSeries([
        [0, 1, 0, 2],
        [1000, Number.NaN, 0, 2],
        [2000, 1, Number.NEGATIVE_INFINITY, 2],
      ]),
      Interval,
    );
    expect(timesOf(points)).toEqual([0]);
  });

  it("keeps the points within a section's time span, both ends included", () => {
    const points = chartPoints(
      metricsSeries([
        [999, 1, 1, 1],
        [1000, 1, 1, 1],
        [2000, 1, 1, 1],
        [2001, 1, 1, 1],
      ]),
      Interval,
      { from: 1000, to: 2000 },
    );
    expect(timesOf(points)).toEqual([1000, 2000]);
  });

  it("judges points that came live as samples, 15 s apart, and the rest by the history", () => {
    const points = chartPoints(
      metricsSeries(
        [
          [0, 1, 1, 1],
          [300_000, 1, 1, 1],
          [315_000, 1, 1, 1],
        ],
        300_000,
      ),
      60_000,
    );
    expect(points.map((point) => point.interval)).toEqual([60_000, 15_000, 15_000]);
  });
});

describe("mergePoints", () => {
  const first = pointsOf([10, 20, undefined, undefined]);
  const second = pointsOf([30, undefined, undefined, 5]);

  it.each([
    ["sum", { average: 40, minimum: 38, maximum: 42 }],
    ["average", { average: 20, minimum: 9, maximum: 31 }],
    ["highest", { average: 30, minimum: 29, maximum: 31 }],
  ] as const)("merges by %s, bands too", (kind, atStart) => {
    expect(mergePoints([first, second], kind)[0]).toEqual({
      time: 0,
      interval: Interval,
      ...atStart,
    });
  });

  it("has a point wherever one of the series has, and none only where all lack one", () => {
    const merged = mergePoints([first, second], "average");
    expect(timesOf(merged)).toEqual([0, 1000, 3000]);
    // The average of those that have one, not of all.
    expect(merged[1]?.average).toBe(20);
  });

  it("leaves the given points as they are", () => {
    expect(first[0]?.average).toBe(10);
  });

  it("keeps a spike on any of them in the band", () => {
    const spike: ChartPoint = { time: 0, average: 50, minimum: 49, maximum: 90, interval: 1 };
    const hotter: ChartPoint = { time: 0, average: 60, minimum: 58, maximum: 61, interval: 1 };
    expect(mergePoints([[spike], [hotter]], "highest")).toEqual([
      { time: 0, average: 60, minimum: 58, maximum: 90, interval: 1 },
    ]);
  });
});

describe("the kind of Other", () => {
  it("is declared for the chart, and its label says it", () => {
    const cores: ChartSeries[] = [];
    for (let core = 0; core < 32; core += 1) cores.push(series(`core${String(core)}`, [32 - core]));
    const average = prepareChart(cores, "categories", { other: "average" })[5];
    expect(average?.name).toBe("Other (average)");
    expect(average?.points[0]).toMatchObject({ average: 14, minimum: 0, maximum: 28 });
    const highest = prepareChart(cores, "categories", { other: "highest" })[5];
    expect(highest?.name).toBe("Other (highest)");
    expect(highest?.points[0]).toMatchObject({ average: 27, maximum: 28 });
  });
});

describe("parts of a whole", () => {
  it("stack in order, as averages without bands", () => {
    const lines = prepareChart([series("used", [3]), series("free", [1])], "partsOfWhole");
    expect(lines.map((part) => part.stacked)).toEqual([true, true]);
    expect(lines[0]?.points[0]).toMatchObject({ base: 0, average: 3, minimum: 3, maximum: 3 });
    expect(lines[1]?.points[0]).toMatchObject({ base: 3, average: 1, minimum: 1, maximum: 1 });
  });

  it("keep the color of their declared place where one is missing", () => {
    const parts = [series("used", [3], { place: 0 }), series("free", [1], { place: 2 })];
    expect(colors(prepareChart(parts, "partsOfWhole"))).toEqual([
      "used:text",
      "free:text-secondary",
    ]);
    const withEmpty = [series("used", [3]), series("cached", []), series("free", [1])];
    expect(colors(prepareChart(withEmpty, "partsOfWhole"))).toEqual([
      "used:text",
      "free:text-secondary",
    ]);
  });

  it("draw only the moments at which every part that has any data has a point", () => {
    const lines = prepareChart(
      [
        series("used", [3, 3, 3, undefined]),
        series("cached", []),
        series("free", [1, undefined, 1, 1]),
      ],
      "partsOfWhole",
    );
    expect(timesOf(lines[0]?.points)).toEqual([0, 2000]);
    expect(timesOf(lines[1]?.points)).toEqual([0, 2000]);
  });
});

describe("a pair", () => {
  it("keeps each metric on its declared side, also alone", () => {
    expect(colors(prepareChart([series("write", [1], { place: 1 })], "pair"))).toEqual([
      "write:text-2:mirrored",
    ]);
  });

  function direction(category: string, place: number, average: number): ChartSeries {
    return series(`${category}/${String(place)}`, [average], {
      category,
      place,
      sideName: place === 0 ? "Receive" : "Transmit",
    });
  }

  it("by label has one color for each interface on both sides, five at most, and the rest", () => {
    const interfaces: ChartSeries[] = [];
    for (const place of [0, 1]) {
      for (const [interfaceIndex, name] of ["a", "b", "c", "d", "e", "f", "g"].entries())
        interfaces.push(direction(name, place, 70 - interfaceIndex * 10));
    }
    const lines = prepareChart(interfaces, "pair");
    expect(colors(lines)).toEqual([
      "a/0:dusty-oxblood",
      "b/0:dusty-mesa",
      "c/0:dusty-lavender",
      "d/0:dusty-sandstone",
      "e/0:dusty-scrub",
      "other:text-secondary",
      "a/1:dusty-oxblood:mirrored",
      "b/1:dusty-mesa:mirrored",
      "c/1:dusty-lavender:mirrored",
      "d/1:dusty-sandstone:mirrored",
      "e/1:dusty-scrub:mirrored",
      "other-mirrored:text-secondary:mirrored",
    ]);
    // Each side's rest is its own.
    expect(lines[5]).toMatchObject({ name: "Other (sum)", sideName: "Receive" });
    expect(lines[5]?.points[0]?.average).toBe(30);
    expect(lines[11]?.sideName).toBe("Transmit");
  });

  it("by label chooses the largest by both directions together", () => {
    const interfaces = [direction("uploads", 0, 1), direction("uploads", 1, 100)];
    for (const name of ["a", "b", "c", "d", "e"]) interfaces.push(direction(name, 0, 10));
    const places = categoryPlaces(interfaces);
    expect([...places]).toEqual([
      ["uploads", 0],
      ["a", 1],
      ["b", 2],
      ["c", 3],
      ["d", 4],
    ]);
  });
});

describe("colors while samples come live", () => {
  const names = ["a", "b", "c", "d", "e", "f"];
  const fetched: ChartSeries[] = [];
  for (const [index, name] of names.entries()) fetched.push(series(name, [60 - index * 10]));
  const places = categoryPlaces(fetched);

  it("stay with the series that were the largest when fetched", () => {
    const liveSeries = [...fetched];
    // f is now by far the largest, and a has left the range.
    liveSeries[5] = series("f", [10, 10_000]);
    expect(colors(prepareChart(liveSeries.slice(1), "categories", { places }))).toEqual([
      "b:dusty-mesa",
      "c:dusty-lavender",
      "d:dusty-sandstone",
      "e:dusty-scrub",
      "other:text-secondary",
    ]);
  });

  it("go to a new series only while one is free", () => {
    const twoPlaces = categoryPlaces(fetched.slice(0, 2));
    const liveSeries = [...fetched.slice(0, 2), series("new", [1])];
    expect(colors(prepareChart(liveSeries, "categories", { places: twoPlaces }))[2]).toBe(
      "new:dusty-lavender",
    );
    expect(
      colors(prepareChart([...fetched, series("new", [1])], "categories", { places })),
    ).toHaveLength(6);
  });

  it("stay when a chart without a declared kind is down to one series", () => {
    expect(colors(prepareChart([series("b", [1])], undefined, { places }))).toEqual([
      "b:dusty-mesa",
    ]);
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
