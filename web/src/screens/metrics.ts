import type { MetricsBinding } from "../api/screen.gen";

/**
 * One point of a metrics history: the bucket's time (Unix milliseconds), then
 * its average, minimum and maximum. The store merges buckets server-side to
 * at most a chart's width (docs/specs/m1/metrics-store.md AC 11); a raw
 * sample has minimum = average = maximum.
 */
export type MetricsPoint = [time: number, average: number, minimum: number, maximum: number];

/** One series of a metrics history: its name (namespace.name), its labels and its points, oldest first. */
export interface MetricsSeries {
  name: string;
  labels: Record<string, string>;
  points: MetricsPoint[];
  /**
   * The time of the first point that came live, which `appendSamples` sets:
   * from there on points are samples, however the history before is merged.
   */
  firstAppendedTime?: number;
}

/** The answer to a metrics history query. */
export interface MetricsHistory {
  /**
   * How far apart the points of a series normally are; a longer distance
   * means that data is missing (docs/specs/m1/metrics-store.md).
   */
  pointIntervalMilliseconds: number;
  series: MetricsSeries[];
}

/** How far apart samples are: an agent collects every 15 seconds. */
export const SampleIntervalMilliseconds = 15_000;

/**
 * How far past now a sample may be dated and still be shown: room for the
 * clocks of the hub, its agents and this browser to disagree a little.
 */
export const FutureMarginMilliseconds = 60_000;

/** Whether `labels` has every label of `wanted`, with the same value. */
export function matchesLabels(
  labels: Record<string, string>,
  wanted: Record<string, string>,
): boolean {
  for (const [name, value] of Object.entries(wanted))
    if (!Object.hasOwn(labels, name) || labels[name] !== value) return false;

  return true;
}

/** A time range a metrics binding can ask for. */
export type MetricsRange = NonNullable<MetricsBinding["range"]>;

/** How far back each range reaches. */
export const RangeMilliseconds: Record<MetricsRange, number> = {
  "1h": 3_600_000,
  "6h": 21_600_000,
  "24h": 86_400_000,
  "7d": 604_800_000,
  "30d": 2_592_000_000,
};

/** The range of a metrics binding that names none, and of a range picker until the user picks another. */
export const DefaultRange: MetricsRange = "1h";

/**
 * How many points a chart asks for per series: the store's default. Sizing
 * it to the chart's pixel width would refetch on every resize; 300 is
 * already about one point per two pixels at the widest span.
 */
export const PointsPerSeries = 300;

/** A metrics history query for one machine: every series named, each filtered by the labels. */
export interface MetricsQuery {
  /** The panel asking; fixture sources answer by it. */
  panelId: string;
  machineId: string;
  series: string[];
  labels: Record<string, string>;
  /** The window, as Unix milliseconds. */
  from: number;
  to: number;
  points: number;
}
