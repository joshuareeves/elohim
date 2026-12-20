import { bisector } from "d3-array";

import type { Threshold } from "../../api/screen.gen";
import type { ChartLine, ChartPoint, TimeSpan } from "./chartModel";

/** Where a line is on the value axis at one of its points: negative below the axis, and on top of the parts under it. */
export function axisValue(chartLine: ChartLine, point: ChartPoint): number {
  const value = (point.base ?? 0) + point.average;
  return chartLine.mirrored ? -value : value;
}

/**
 * The stretch of the value axis that shows every line with its band, the
 * thresholds, and `reached` if it's given. Zero is always on it, so a quiet
 * series doesn't look busy.
 */
export function valueExtent(
  lines: ChartLine[],
  thresholds: Pick<Threshold, "value">[],
  reached = 0,
): [lowest: number, highest: number] {
  let lowest = 0;
  let highest = Math.max(0, reached);
  for (const chartLine of lines) {
    const sign = chartLine.mirrored ? -1 : 1;
    for (const { base = 0, minimum, maximum } of chartLine.points) {
      const minimumEdge = sign * (base + minimum);
      const maximumEdge = sign * (base + maximum);
      lowest = Math.min(lowest, minimumEdge, maximumEdge);
      highest = Math.max(highest, minimumEdge, maximumEdge);
    }
  }
  for (const threshold of thresholds) highest = Math.max(highest, threshold.value);
  return lowest === highest ? [lowest, lowest + 1] : [lowest, highest];
}

/** The stretch of time the lines have points in: the axis of a chart on its own. */
export function timeSpanOf(lines: ChartLine[]): TimeSpan {
  let from = Infinity;
  let to = -Infinity;
  for (const chartLine of lines) {
    for (const point of chartLine.points) {
      from = Math.min(from, point.time);
      to = Math.max(to, point.time);
    }
  }
  return from <= to ? { from, to } : { from: 0, to: 1 };
}

/** 24-hour time, with the day or without. */
export function timeFormatOf(hasDay: boolean): Intl.DateTimeFormat {
  return new Intl.DateTimeFormat("en-GB", {
    ...(hasDay ? { weekday: "short", day: "numeric", month: "short" } : {}),
    hour: "2-digit",
    minute: "2-digit",
  });
}

/** The day alone, for an axis with a step at each midnight. */
export const dayFormat = new Intl.DateTimeFormat("en-GB", {
  weekday: "short",
  day: "numeric",
  month: "short",
});

/** Points further apart than this many intervals have missing data between them (docs/specs/m1/host-screens.md). */
const MaximumIntervalsApart = 2.5;

// Where a point that came live follows one of a merged history, the history's
// interval counts: a bucket's point is at its start, so the first sample
// after it normally comes up to a whole bucket later.
function isDataMissing(distance: number, firstInterval: number, secondInterval: number): boolean {
  return distance > MaximumIntervalsApart * Math.max(firstInterval, secondInterval);
}

/**
 * Splits a line's points where data is missing: two neighbours more than 2.5
 * times their normal distance apart. Each run is drawn as one unbroken line,
 * and a run of one point as a dot, so that no line claims values nobody
 * measured.
 */
export function unbrokenRuns(points: ChartPoint[]): ChartPoint[][] {
  const runs: ChartPoint[][] = [];
  let run: ChartPoint[] = [];
  let previous: ChartPoint | undefined;
  for (const point of points) {
    if (
      previous !== undefined &&
      isDataMissing(point.time - previous.time, previous.interval, point.interval)
    ) {
      runs.push(run);
      run = [];
    }
    run.push(point);
    previous = point;
  }
  if (run.length > 0) runs.push(run);
  return runs;
}

/** Since when a line has no data, at the end of its chart: the time of its last point, unless that's as recent as it should be. */
export function missingSince(points: ChartPoint[], end: number): number | undefined {
  const last = points[points.length - 1];
  return last !== undefined && isDataMissing(end - last.time, last.interval, last.interval)
    ? last.time
    : undefined;
}

/** A moment at which a chart has values, and how far around it they count. */
export type ReadingStep = Pick<ChartPoint, "time" | "interval">;

const byTime = bisector<ReadingStep, number>((step) => step.time);

/**
 * What a line shows at a moment: its nearest point, if that's at most one
 * point interval away. Undefined means that the line has no data there.
 * Works on a chart's reading steps too.
 */
export function pointAt<TPoint extends ReadingStep>(
  points: TPoint[],
  moment: number,
): TPoint | undefined {
  const nearest = points[byTime.center(points, moment)];
  return nearest !== undefined && Math.abs(nearest.time - moment) <= nearest.interval
    ? nearest
    : undefined;
}

/** Every moment at which any of the lines has a point, oldest first: what the arrow keys step through. */
export function readingSteps(lines: ChartLine[]): ReadingStep[] {
  const intervals = new Map<number, number>();
  for (const chartLine of lines) {
    for (const { time, interval } of chartLine.points)
      intervals.set(time, Math.max(interval, intervals.get(time) ?? 0));
  }
  const steps: ReadingStep[] = [];
  for (const [time, interval] of intervals) steps.push({ time, interval });
  steps.sort((first, second) => first.time - second.time);
  return steps;
}

/**
 * The moment a key moves the crosshair to, from where it is (which may be a
 * moment this chart has no point at, when another chart set it) or from the
 * last step if it's nowhere. Undefined for a key that doesn't move it, and
 * on a chart without steps.
 */
export function momentAfterKey(
  key: string,
  steps: ReadingStep[],
  current: number | undefined,
): number | undefined {
  const first = steps[0];
  const last = steps[steps.length - 1];
  if (first === undefined || last === undefined) return undefined;
  const moment = current ?? last.time;
  switch (key) {
    case "ArrowLeft":
      return (steps[byTime.left(steps, moment) - 1] ?? first).time;
    case "ArrowRight":
      return (steps[byTime.right(steps, moment)] ?? last).time;
    case "Home":
      return first.time;
    case "End":
      return last.time;
    default:
      return undefined;
  }
}

/** The name of a line where its margin label and its side of the axis aren't there to say which it is. */
export function fullName(chartLine: ChartLine): string {
  return chartLine.sideName === undefined
    ? chartLine.name
    : `${chartLine.name} ${chartLine.sideName}`;
}

/**
 * A chart in words, for a screen reader: the stretch of time it covers, and
 * for each line its latest value, its lowest and highest (of the bands), and
 * since when it has no data, if that's the case at the chart's end.
 */
export function describeLines(
  lines: ChartLine[],
  timeSpan: TimeSpan,
  timeText: (time: number) => string,
  valueText: (value: number) => string,
): string {
  const sentences = [`From ${timeText(timeSpan.from)} to ${timeText(timeSpan.to)}.`];
  for (const chartLine of lines) {
    const latest = chartLine.points[chartLine.points.length - 1];
    if (latest === undefined) continue;
    let lowest = Infinity;
    let highest = -Infinity;
    for (const point of chartLine.points) {
      lowest = Math.min(lowest, point.minimum);
      highest = Math.max(highest, point.maximum);
    }
    const facts = [
      `latest ${valueText(latest.average)}`,
      `lowest ${valueText(lowest)}`,
      `highest ${valueText(highest)}`,
    ];
    const noDataSince = missingSince(chartLine.points, timeSpan.to);
    if (noDataSince !== undefined) facts.push(`no data since ${timeText(noDataSince)}`);
    sentences.push(`${fullName(chartLine)}: ${facts.join(", ")}.`);
  }
  return sentences.join(" ");
}
