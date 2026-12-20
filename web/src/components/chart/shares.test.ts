import { describe, expect, it } from "vitest";

import type { MetricsSeries } from "../../screens/metrics";
import { chartPoints } from "./chartModel";
import { sharesOf, totalsOf } from "./shares";

const Interval = 15_000;
const TotalSeries = "core.disk_total_bytes";

function series(
  name: string,
  labels: Record<string, string>,
  points: MetricsSeries["points"],
): MetricsSeries {
  return { name, labels, points };
}

function ratios(used: MetricsSeries, ...totals: MetricsSeries[]) {
  return sharesOf(chartPoints(used, Interval), used.labels, totalsOf(totals, TotalSeries));
}

// m1/host-screens AC-9: ratios of two metrics are computed in the page.
describe("sharesOf", () => {
  const used = series("core.disk_used_bytes", { mount: "/" }, [
    [0, 50, 40, 60],
    [Interval, 80, 80, 80],
    [2 * Interval, 90, 90, 90],
  ]);

  it("divides by the total with the same labels at the same time, and keeps both amounts", () => {
    const shares = ratios(
      used,
      series(TotalSeries, { mount: "/var" }, [[0, 1000, 1000, 1000]]),
      series(TotalSeries, { mount: "/" }, [
        [0, 100, 100, 100],
        [Interval, 160, 160, 160],
      ]),
    );
    expect(shares).toEqual([
      {
        time: 0,
        average: 0.5,
        minimum: 0.4,
        maximum: 0.6,
        interval: Interval,
        share: { amount: 50, total: 100 },
      },
      {
        time: Interval,
        average: 0.5,
        minimum: 0.5,
        maximum: 0.5,
        interval: Interval,
        share: { amount: 80, total: 160 },
      },
    ]);
  });

  it("leaves out a point whose total is 0, missing or no number", () => {
    const shares = ratios(
      used,
      series(TotalSeries, { mount: "/" }, [
        [0, 0, 0, 0],
        [2 * Interval, NaN, NaN, NaN],
      ]),
    );
    expect(shares).toEqual([]);
    expect(ratios(used)).toEqual([]);
  });

  it("is never more than the whole", () => {
    const [first] = ratios(used, series(TotalSeries, { mount: "/" }, [[0, 45, 45, 45]]));
    expect(first).toMatchObject({ average: 1, maximum: 1 });
    expect(first?.minimum).toBeCloseTo(40 / 45);
  });
});
