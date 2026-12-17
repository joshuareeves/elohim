import type { ChartOptions } from "../../api/screen.gen";
import type { MetricsPoint } from "../../screens/metrics";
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

/** One series as the chart receives it: a stable key, the name its label shows, and for hosts their identity color. */
export interface ChartSeries {
  key: string;
  name: string;
  identity?: IdentityColor;
  points: MetricsPoint[];
}

/** A point as drawn: time in Unix milliseconds, and the bucket's average, minimum and maximum. */
export interface ChartPoint {
  time: number;
  average: number;
  minimum: number;
  maximum: number;
}

/** A series ready to draw: its color, and whether it's drawn below the axis (the second of a mirrored pair). */
export interface ChartLine {
  key: string;
  name: string;
  color: ChartColor;
  mirrored: boolean;
  /** Oldest first, finite values only. */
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
/** The key of the merged "Other" line. */
export const OtherKey = "other";

function drawablePoints(points: MetricsPoint[]): ChartPoint[] {
  const drawable: ChartPoint[] = [];
  for (const [time, average, minimum, maximum] of points) {
    // Metrics come from agents: a point that isn't four finite numbers isn't drawn.
    if (
      Number.isFinite(time) &&
      Number.isFinite(average) &&
      Number.isFinite(minimum) &&
      Number.isFinite(maximum)
    )
      drawable.push({ time, average, minimum, maximum });
  }
  return drawable;
}

/**
 * Sums series into one, point by point at the same times: the "Other" of a
 * chart. The bands add up too (sum of minimums to sum of maximums), so the
 * merged band still bounds every merged series' total.
 */
function mergeIntoOther(merged: ChartSeries[]): ChartPoint[] {
  const byTime = new Map<number, ChartPoint>();
  for (const series of merged) {
    for (const point of drawablePoints(series.points)) {
      const total = byTime.get(point.time);
      if (total === undefined) byTime.set(point.time, { ...point });
      else {
        total.average += point.average;
        total.minimum += point.minimum;
        total.maximum += point.maximum;
      }
    }
  }
  const points = [...byTime.values()];
  points.sort((first, second) => first.time - second.time);
  return points;
}

function line(series: ChartSeries, color: ChartColor, mirrored = false): ChartLine {
  return {
    key: series.key,
    name: series.name,
    color,
    mirrored,
    points: drawablePoints(series.points),
  };
}

function otherLine(merged: ChartSeries[], color: ChartColor): ChartLine {
  return { key: OtherKey, name: "Other", color, mirrored: false, points: mergeIntoOther(merged) };
}

function meanAverage(points: ChartPoint[]): number {
  let total = 0;
  for (const point of points) total += point.average;
  return points.length === 0 ? 0 : total / points.length;
}

function categoryLines(series: ChartSeries[]): ChartLine[] {
  if (series.length <= MaximumCategories) {
    const lines: ChartLine[] = [];
    for (const [seriesIndex, category] of series.entries())
      lines.push(line(category, `dusty-${DustyColors[seriesIndex] ?? "oxblood"}`));

    return lines;
  }
  // The five largest on average keep a color, in the order they came, so a
  // category keeps its color while the five stay the same; the rest are Other.
  const means = new Map<ChartSeries, number>();
  for (const category of series) means.set(category, meanAverage(drawablePoints(category.points)));
  const ranked = [...series];
  ranked.sort((first, second) => (means.get(second) ?? 0) - (means.get(first) ?? 0));
  const kept = new Set(ranked.slice(0, MaximumCategories));
  const lines: ChartLine[] = [];
  const rest: ChartSeries[] = [];
  for (const category of series) {
    if (kept.has(category))
      lines.push(line(category, `dusty-${DustyColors[lines.length] ?? "oxblood"}`));
    else rest.push(category);
  }
  lines.push(otherLine(rest, OtherGrey));
  return lines;
}

function partLines(series: ChartSeries[]): ChartLine[] {
  const lines: ChartLine[] = [];
  for (const [partIndex, part] of series.entries())
    lines.push(line(part, GreyShades[partIndex] ?? OtherGrey));

  return lines;
}

/**
 * Colors a chart's series by what they are, following the style guide: one
 * series light grey; a pair in one grey, the second mirrored below the axis;
 * parts of a whole in grey shades, in order (at most three); hosts in their
 * identity colors (grey if unknown); other categories in the dusty palette
 * in its fixed order, at most five, the rest summed as "Other" in grey. A
 * kind the series don't fit (a "pair" of three, four parts) falls back to
 * categories. Without a kind, one series is
 * single and more are categories. Series never change color between lines.
 */
export function prepareChart(series: ChartSeries[], kind: SeriesKind | undefined): ChartLine[] {
  const resolved = kind ?? (series.length === 1 ? "single" : "categories");
  const [first, second] = series;
  if (resolved === "single" && first !== undefined && series.length === 1)
    return [line(first, LightGrey)];

  if (resolved === "pair" && first !== undefined && second !== undefined && series.length === 2)
    return [line(first, LightGrey), line(second, LightGrey, true)];

  if (resolved === "partsOfWhole" && series.length <= GreyShades.length) return partLines(series);
  if (resolved === "hosts") {
    const lines: ChartLine[] = [];
    for (const host of series)
      lines.push(line(host, host.identity ? `identity-${host.identity}` : OtherGrey));

    return lines;
  }
  return categoryLines(series);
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
