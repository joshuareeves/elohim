import type { ChartOptions, Threshold } from "../../api/screen.gen";
import { type MetricsSeries, SampleIntervalMilliseconds } from "../../screens/metrics";
import type { IdentityColor } from "../shared/identity";

/**
 * What a chart's series are, which decides their colors (style guide, Meters
 * and charts): the kinds a declaration may name, and hosts in their identity
 * colors, which only the UI's own charts use until a binding yields one
 * series per host (docs/specs/m1/ui-shell.md, Decisions).
 */
export type SeriesKind = NonNullable<ChartOptions["seriesKind"]> | "hosts";

/** The dusty palette, for chart categories, in its fixed order. */
export const DustyColors = ["oxblood", "mesa", "lavender", "sandstone", "scrub"] as const;
type DustyColor = (typeof DustyColors)[number];

/**
 * A series color, as the token it's drawn in: the neutrals for grey series,
 * an identity color for a host, a dusty color for another category.
 */
export type ChartColor =
  "text" | "text-2" | "text-secondary" | `identity-${IdentityColor}` | `dusty-${DustyColor}`;

/** What a chart's "Other" is of the series it merges (`ChartOptions.other`). */
export type OtherKind = NonNullable<ChartOptions["other"]>;

/** A threshold as a chart draws it. */
export interface ChartThreshold extends Threshold {
  /** The names of those it counts for, where that isn't all of the chart: agent data, shown as text only. Never empty. */
  sources?: string[];
}

/** A stretch of time, as Unix milliseconds. */
export interface TimeSpan {
  from: number;
  to: number;
}

/** A point as drawn: time in Unix milliseconds, and the bucket's average, minimum and maximum. */
export interface ChartPoint {
  time: number;
  average: number;
  minimum: number;
  maximum: number;
  /** How far this point normally is from the ones beside it, in milliseconds. */
  interval: number;
  /** In a stacked part, the sum of the parts below: where its area begins. */
  base?: number;
  /** In a chart of ratios, what the average is the ratio of: both averages, in the unit of the metrics. */
  share?: { amount: number; total: number };
}

/** One series as the chart receives it: a stable key, the name its label shows, and its points (`chartPoints`). */
export interface ChartSeries {
  key: string;
  name: string;
  /** For a host, its identity color. */
  identity?: IdentityColor;
  /**
   * Its place in the declaration, from 0: above or below the axis in a
   * pair, the shade and the layer in a whole. The order of the series if
   * none is given.
   */
  place?: number;
  /**
   * In a mirrored pair by label, what the series shares its color with: the
   * interface, whose other direction is on the other side of the axis.
   */
  category?: string;
  /** In a mirrored pair by label, the name of its side of the axis: "Receive". */
  sideName?: string;
  points: ChartPoint[];
}

/** A series ready to draw: its color, and how it's drawn. */
export interface ChartLine {
  key: string;
  name: string;
  color: ChartColor;
  /** Drawn below the axis: the second of a mirrored pair. */
  mirrored: boolean;
  /** Drawn as an area on top of the parts before it, each point at its `base`. */
  stacked: boolean;
  /**
   * Whether the chart's thresholds are for this line: not for what's below the
   * axis, and in a stack only for the first part.
   */
  hasThresholds: boolean;
  /** In a mirrored pair by label, the name of its side of the axis. */
  sideName?: string;
  /** Oldest first, finite values only, never empty. */
  points: ChartPoint[];
}

/** The light grey of a lone series. */
const LightGrey: ChartColor = "text-2";
/**
 * Grey shades for parts of a whole, lightest first: three neutrals whose
 * lines and bands stay visible on a card, so at most three parts.
 */
const GreyShades = ["text", "text-2", "text-secondary"] as const satisfies ChartColor[];
/** The grey of "Other" and of a host whose color isn't known. */
const OtherGrey: ChartColor = "text-secondary";
/** At most this many categories get a dusty color; the rest are "Other" (style guide). */
const MaximumCategories = DustyColors.length;
/** The key of the merged "Other" line; below the axis of a mirrored pair it's `OtherKey` and "-mirrored". */
export const OtherKey = "other";
/** "Other" says what it is of the series it merges, since an average and a sum look alike. */
const OtherNames: Record<OtherKind, string> = {
  sum: "Other (sum)",
  average: "Other (average)",
  highest: "Other (highest)",
};

/**
 * A metrics series' points as a chart draws them: those of four finite
 * numbers (they come from agents), within `timeSpan` if there is one. A
 * point that came live is a sample, so it's judged by how far apart samples
 * are; the rest by the history's point interval.
 */
export function chartPoints(
  series: MetricsSeries,
  pointIntervalMilliseconds: number,
  timeSpan?: TimeSpan,
): ChartPoint[] {
  const from = timeSpan?.from ?? -Infinity;
  const to = timeSpan?.to ?? Infinity;
  const firstAppendedTime = series.firstAppendedTime ?? Infinity;
  const drawable: ChartPoint[] = [];
  for (const [time, average, minimum, maximum] of series.points) {
    if (
      !Number.isFinite(time) ||
      !Number.isFinite(average) ||
      !Number.isFinite(minimum) ||
      !Number.isFinite(maximum) ||
      time < from ||
      time > to
    )
      continue;
    const interval =
      time < firstAppendedTime ? pointIntervalMilliseconds : SampleIntervalMilliseconds;
    drawable.push({ time, average, minimum, maximum, interval });
  }
  return drawable;
}

function addPoint(merged: ChartPoint, point: ChartPoint, kind: OtherKind): void {
  merged.interval = Math.max(merged.interval, point.interval);
  switch (kind) {
    case "sum":
      merged.average += point.average;
      merged.minimum += point.minimum;
      merged.maximum += point.maximum;
      return;
    case "average":
      // A sum until every point is in: mergePoints divides it.
      merged.average += point.average;
      merged.minimum = Math.min(merged.minimum, point.minimum);
      merged.maximum = Math.max(merged.maximum, point.maximum);
      return;
    case "highest":
      merged.average = Math.max(merged.average, point.average);
      merged.minimum = Math.max(merged.minimum, point.minimum);
      merged.maximum = Math.max(merged.maximum, point.maximum);
  }
}

/**
 * Merges several series' points into one series: at each moment that any of
 * them has a point, of those that do, the sum (with the band's edges summed
 * too, so it still bounds the total), the average (with the band from the
 * lowest to the highest), or the highest (of the averages, and of each edge
 * of the bands, so a spike in any of them stays visible). So the merged line
 * breaks only where none of them has a point.
 */
export function mergePoints(merged: ChartPoint[][], kind: OtherKind): ChartPoint[] {
  const byTime = new Map<number, { point: ChartPoint; count: number }>();
  for (const seriesPoints of merged) {
    for (const point of seriesPoints) {
      const atTime = byTime.get(point.time);
      if (atTime === undefined)
        byTime.set(point.time, { point: { ...point, share: undefined }, count: 1 });
      else {
        addPoint(atTime.point, point, kind);
        atTime.count += 1;
      }
    }
  }
  const points: ChartPoint[] = [];
  for (const { point, count } of byTime.values()) {
    if (kind === "average") point.average /= count;
    points.push(point);
  }
  points.sort((first, second) => first.time - second.time);
  return points;
}

function line(series: ChartSeries, color: ChartColor, mirrored = false): ChartLine {
  return {
    key: series.key,
    name: series.name,
    color,
    mirrored,
    stacked: false,
    hasThresholds: !mirrored,
    sideName: series.sideName,
    points: series.points,
  };
}

function otherLine(merged: ChartSeries[], kind: OtherKind, mirrored: boolean): ChartLine {
  const mergedPoints: ChartPoint[][] = [];
  for (const series of merged) mergedPoints.push(series.points);
  return {
    key: mirrored ? `${OtherKey}-mirrored` : OtherKey,
    name: OtherNames[kind],
    color: OtherGrey,
    mirrored,
    stacked: false,
    hasThresholds: !mirrored,
    sideName: merged[0]?.sideName,
    points: mergePoints(mergedPoints, kind),
  };
}

function meanAverage(points: ChartPoint[]): number {
  let total = 0;
  for (const point of points) total += point.average;
  return points.length === 0 ? 0 : total / points.length;
}

function categoryOf(series: ChartSeries): string {
  return series.category ?? series.key;
}

/**
 * Which place in the dusty palette each category has: the five largest, on
 * average over their points, in the order they came. The rest have none and
 * go in "Other". Call it with the series as they were fetched and pass the
 * result to every `prepareChart` until the next fetch, so that live samples
 * don't change colors.
 */
export function categoryPlaces(fetched: ChartSeries[]): Map<string, number> {
  const sizes = new Map<string, number>();
  for (const series of fetched) {
    const category = categoryOf(series);
    sizes.set(category, (sizes.get(category) ?? 0) + meanAverage(series.points));
  }
  const ranked = [...sizes];
  ranked.sort(([, firstSize], [, secondSize]) => secondSize - firstSize);
  const kept = new Set<string>();
  for (const [category] of ranked.slice(0, MaximumCategories)) kept.add(category);

  const places = new Map<string, number>();
  for (const category of sizes.keys()) if (kept.has(category)) places.set(category, places.size);
  return places;
}

/**
 * The lines of a chart of categories on one side of the axis: those with a
 * place in the palette, then the rest as "Other".
 */
function categoryLines(
  series: ChartSeries[],
  places: Map<string, number>,
  other: OtherKind,
  mirrored = false,
): ChartLine[] {
  const lines: ChartLine[] = [];
  const rest: ChartSeries[] = [];
  for (const category of series) {
    const color = DustyColors[places.get(categoryOf(category)) ?? MaximumCategories];
    if (color === undefined) rest.push(category);
    else lines.push(line(category, `dusty-${color}`, mirrored));
  }
  if (rest.length > 0) lines.push(otherLine(rest, other, mirrored));
  return lines;
}

/** `places`, and a free one for each category that came live since: "Other" only once none is free. */
function withNewCategories(
  series: ChartSeries[],
  places: Map<string, number>,
): Map<string, number> {
  const extended = new Map(places);
  for (const category of series) {
    if (extended.size >= MaximumCategories) break;
    if (!extended.has(categoryOf(category))) extended.set(categoryOf(category), extended.size);
  }
  return extended;
}

/**
 * Each series' place in a chart that has `placeCount` of them, in the order
 * of the series; undefined if they don't fit: two in one place, or one past
 * the last.
 */
function placesOf(series: ChartSeries[], placeCount: number): number[] | undefined {
  const places = new Set<number>();
  for (const [seriesIndex, placed] of series.entries()) places.add(placed.place ?? seriesIndex);
  for (const place of places) if (place >= placeCount) return undefined;
  return places.size === series.length ? [...places] : undefined;
}

/** A pair by label: the first metric's categories above the axis, the second's below, in the same colors. */
function mirroredCategoryLines(
  series: ChartSeries[],
  places: Map<string, number>,
  other: OtherKind,
): ChartLine[] {
  const above: ChartSeries[] = [];
  const below: ChartSeries[] = [];
  for (const direction of series) (direction.place === 1 ? below : above).push(direction);
  return [...categoryLines(above, places, other), ...categoryLines(below, places, other, true)];
}

/**
 * Parts of a whole, stacked in the order of their places: the averages only,
 * since bands on top of each other would overlap. A moment is drawn only if
 * every part that has any data has a point at it, or the whole would dip by
 * the one that's missing.
 */
function stackedLines(series: ChartSeries[], places: number[]): ChartLine[] {
  const layers: { part: ChartSeries; place: number }[] = [];
  for (const [partIndex, part] of series.entries())
    if (part.points.length > 0) layers.push({ part, place: places[partIndex] ?? partIndex });

  layers.sort((first, second) => first.place - second.place);

  let sharedTimes: Set<number> | undefined;
  for (const { part } of layers) {
    const times = new Set<number>();
    for (const { time } of part.points) if (sharedTimes?.has(time) ?? true) times.add(time);
    sharedTimes = times;
  }

  const tops = new Map<number, number>();
  const lines: ChartLine[] = [];
  for (const { part, place } of layers) {
    const points: ChartPoint[] = [];
    for (const { time, average, interval, share } of part.points) {
      if (!sharedTimes?.has(time)) continue;
      const base = tops.get(time) ?? 0;
      tops.set(time, base + average);
      points.push({ time, average, minimum: average, maximum: average, interval, base, share });
    }
    lines.push({
      ...line(part, GreyShades[place] ?? OtherGrey),
      stacked: true,
      hasThresholds: place === 0,
      points,
    });
  }
  return lines;
}

function linesOf(
  series: ChartSeries[],
  kind: SeriesKind | undefined,
  other: OtherKind,
  places: Map<string, number>,
): ChartLine[] {
  const resolved = kind ?? (series.length === 1 && places.size <= 1 ? "single" : "categories");
  const [first] = series;
  if (resolved === "single" && first !== undefined && series.length === 1)
    return [line(first, LightGrey)];

  if (resolved === "hosts") {
    const lines: ChartLine[] = [];
    for (const host of series)
      lines.push(line(host, host.identity ? `identity-${host.identity}` : OtherGrey));

    return lines;
  }

  const extendedPlaces = withNewCategories(series, places);
  if (resolved === "pair") {
    if (first?.category !== undefined) return mirroredCategoryLines(series, extendedPlaces, other);
    const sides = placesOf(series, 2);
    if (sides !== undefined) {
      const lines: ChartLine[] = [];
      for (const [seriesIndex, direction] of series.entries())
        lines.push(line(direction, LightGrey, sides[seriesIndex] === 1));

      return lines;
    }
  }
  if (resolved === "partsOfWhole") {
    const layers = placesOf(series, GreyShades.length);
    if (layers !== undefined) return stackedLines(series, layers);
  }
  return categoryLines(series, extendedPlaces, other);
}

/**
 * Colors a chart's series by what they are, following the style guide: one
 * series light grey; a pair in one grey, the second mirrored below the axis,
 * or by label in the dusty palette, each category in one color on both
 * sides; parts of a whole stacked in grey shades (at most three); hosts in
 * their identity colors (grey if unknown); other categories in the dusty
 * palette in its fixed order, at most five, the rest merged as "Other" in
 * grey. A kind the series don't fit (a "pair" of three, four parts) falls
 * back to categories. Without a kind, one series is single and more are
 * categories. A series without points gives no line.
 *
 * `other` says what "Other" is (default the sum); `places` is the
 * `categoryPlaces` of the series as fetched, for a chart that live samples
 * change (default: those of `series`).
 */
export function prepareChart(
  series: ChartSeries[],
  kind: SeriesKind | undefined,
  {
    other = "sum",
    places = categoryPlaces(series),
  }: { other?: OtherKind; places?: Map<string, number> } = {},
): ChartLine[] {
  const lines: ChartLine[] = [];
  for (const chartLine of linesOf(series, kind, other, places))
    if (chartLine.points.length > 0) lines.push(chartLine);

  return lines;
}

/**
 * Spreads label positions (in pixels, top to bottom) so that no two are
 * closer than `gap`, moving each as little as possible and keeping them
 * within `top` and `bottom`. Returns the new positions in the input's order.
 * Direct labels at the ends of lines use it, so lines ending close together
 * keep readable labels.
 */
export function spreadLabels(
  positions: number[],
  gap: number,
  top: number,
  bottom: number,
): number[] {
  const order: number[] = [];
  for (const [positionIndex] of positions.entries()) order.push(positionIndex);
  order.sort((first, second) => (positions[first] ?? 0) - (positions[second] ?? 0));

  const spread = [...positions];
  let previous = top - gap;
  for (const positionIndex of order) {
    const placed = Math.max(spread[positionIndex] ?? 0, previous + gap);
    spread[positionIndex] = placed;
    previous = placed;
  }
  // Past the bottom: push back up, keeping the gaps.
  let next = bottom + gap;
  for (const positionIndex of [...order].reverse()) {
    const placed = Math.min(spread[positionIndex] ?? 0, next - gap);
    spread[positionIndex] = placed;
    next = placed;
  }
  return spread;
}
