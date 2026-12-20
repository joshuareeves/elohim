import type { MetricSample, Topic } from "../api/live.gen";
import type { Panel } from "../api/screen.gen";
import { readTopic } from "../live/liveMessages";
import { resolveSource, type RouteParameters } from "./bindings";
import { MaximumSeries } from "./dataSources";
import {
  FutureMarginMilliseconds,
  matchesLabels,
  type MetricsPoint,
  type MetricsSeries,
} from "./metrics";

/**
 * What a panel's `live` field follows on this page: its topics (one per
 * series for metric samples, and the fleet's without a machine), and for module events the module and event it
 * narrows them to, if it does.
 */
export interface PanelLiveTopics {
  topics: Topic[];
  module?: string;
  event?: string;
}

/**
 * Resolves a panel's `live` field against the page's route. A panel without
 * one, or whose machine the route lacks, follows nothing; so does a topic
 * the hub wouldn't serve (a machine ID it doesn't accept), which would only
 * be refused.
 */
export function resolveLiveTopics(panel: Panel, route: RouteParameters): PanelLiveTopics {
  const live = panel.live;
  if (live === undefined) return { topics: [] };
  if (live.topic === "fleet") return { topics: [{ kind: "fleet" }] };
  const machine = resolveSource(live.machine, route);
  if ("missing" in machine) return { topics: [] };

  const candidates: unknown[] = [];
  if (live.topic === "metricSamples") {
    for (const series of live.series)
      candidates.push({ kind: live.topic, machineId: machine.value, series });
  } else candidates.push({ kind: live.topic, machineId: machine.value });

  const topics: Topic[] = [];
  for (const candidate of candidates) {
    const topic = readTopic(candidate);
    if (topic !== undefined) topics.push(topic);
  }
  return live.topic === "moduleEvents"
    ? { topics, module: live.module, event: live.event }
    : { topics };
}

/** A key for a label set that two different sets can't share, whatever their values hold. */
export function labelsKey(labels: Record<string, string>): string {
  const entries = Object.entries(labels);
  // An object's names are unique, so no two entries compare equal.
  entries.sort(([first], [second]) => (first < second ? -1 : 1));
  return JSON.stringify(entries);
}

// Bounds a series that keeps growing live on a long range: the same bound
// as a metrics answer (checkedMetricsSeries). Past it the oldest go first.
const MaximumPoints = 10_000;

/** What `appendSamples` made of an event's samples. */
export interface AppendedSamples {
  /** The panel's series after the event. */
  series: MetricsSeries[];
  /**
   * How many samples were dropped for their date: before the panel's range,
   * or more than a minute after `now`. A browser whose clock is behind the
   * hub's sees every sample as in the future.
   */
  samplesOutOfRange: number;
}

/**
 * Appends a metricSamples event's samples to a metrics panel's series, as
 * raw points, and returns the new series (the given ones are left as they
 * are) with how many samples were dropped for their date. Each series that
 * gets a sample says where its samples begin (`firstAppendedTime`). The
 * panel shows the `rangeMilliseconds` up to `now`:
 *
 * - A sample dated before that range, or more than a minute after `now`,
 *   is dropped.
 * - Each other sample joins the series of `seriesName` with the same
 *   labels, or starts one if its labels match the binding's `labelFilter`
 *   and the panel holds fewer than `MaximumSeries` (as many as a metrics
 *   answer may), so a stream of new label sets can't grow it without end.
 * - A sample no newer than its series' last point is already there (the
 *   refetch had it) and is skipped.
 * - Points that have left the range drop off, and so does a series of
 *   `seriesName` whose newest point has (its samples stopped coming).
 *   Series of other names stay: live samples don't feed them, such as a
 *   sensor's high and critical marks.
 */
export function appendSamples(
  current: MetricsSeries[],
  seriesName: string,
  samples: MetricSample[],
  labelFilter: Record<string, string>,
  rangeMilliseconds: number,
  now: number,
): AppendedSamples {
  const oldestKept = now - rangeMilliseconds;
  const newestKept = now + FutureMarginMilliseconds;
  const next: MetricsSeries[] = [];
  const indexByLabels = new Map<string, number>();
  for (const series of current) {
    const last = series.points[series.points.length - 1];
    if (series.name === seriesName) {
      if (last !== undefined && last[0] < oldestKept) continue;
      indexByLabels.set(labelsKey(series.labels), next.length);
    }
    next.push(series);
  }

  let samplesOutOfRange = 0;
  for (const sample of samples) {
    if (sample.time < oldestKept || sample.time > newestKept) {
      samplesOutOfRange += 1;
      continue;
    }
    if (!matchesLabels(sample.labels, labelFilter)) continue;
    const point: MetricsPoint = [sample.time, sample.value, sample.value, sample.value];
    const key = labelsKey(sample.labels);
    const seriesIndex = indexByLabels.get(key);
    const series = seriesIndex === undefined ? undefined : next[seriesIndex];
    if (seriesIndex === undefined || series === undefined) {
      if (next.length >= MaximumSeries) continue;
      indexByLabels.set(key, next.length);
      next.push({
        name: seriesName,
        labels: sample.labels,
        points: [point],
        firstAppendedTime: sample.time,
      });
      continue;
    }
    const last = series.points[series.points.length - 1];
    if (last !== undefined && sample.time <= last[0]) continue;

    const points: MetricsPoint[] = [];
    for (const kept of series.points) if (kept[0] >= oldestKept) points.push(kept);
    points.push(point);
    next[seriesIndex] = {
      ...series,
      points: points.length > MaximumPoints ? points.slice(-MaximumPoints) : points,
      firstAppendedTime: series.firstAppendedTime ?? sample.time,
    };
  }
  return { series: next, samplesOutOfRange };
}
