import { labelsKey } from "../../screens/liveUpdates";
import type { MetricsSeries } from "../../screens/metrics";
import type { ChartPoint } from "./chartModel";

/** A total's averages above 0 by their time, for each series of the total by its labels. */
export type Totals = Map<string, Map<number, number>>;

/** The points of the metric `totalName`, to divide those of others by (`sharesOf`). */
export function totalsOf(series: MetricsSeries[], totalName: string): Totals {
  const totals: Totals = new Map();
  for (const total of series) {
    if (total.name !== totalName) continue;
    const averages = new Map<number, number>();
    for (const [time, average] of total.points)
      if (average > 0 && Number.isFinite(average)) averages.set(time, average);

    totals.set(labelsKey(total.labels), averages);
  }
  return totals;
}

/**
 * Points as ratios of the total with the same labels at the same time, from 0
 * to 1, each with the amounts behind it. One without a total, or with a total
 * of 0, is left out: nobody knows what share it is. Points of different
 * metrics are at the same times, since all are collected and merged together.
 */
export function sharesOf(
  points: ChartPoint[],
  labels: Record<string, string>,
  totals: Totals,
): ChartPoint[] {
  const averages = totals.get(labelsKey(labels));
  const shares: ChartPoint[] = [];
  for (const point of points) {
    const total = averages?.get(point.time);
    if (total === undefined) continue;
    const ratioOf = (amount: number) => Math.min(1, Math.max(0, amount / total));
    shares.push({
      ...point,
      average: ratioOf(point.average),
      minimum: ratioOf(point.minimum),
      maximum: ratioOf(point.maximum),
      share: { amount: point.average, total },
    });
  }
  return shares;
}
