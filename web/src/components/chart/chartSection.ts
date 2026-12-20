import {
  computed,
  type ComputedRef,
  inject,
  type InjectionKey,
  onScopeDispose,
  provide,
  type Ref,
  shallowReactive,
  shallowRef,
} from "vue";

import {
  FutureMarginMilliseconds,
  type MetricsHistory,
  type MetricsRange,
  RangeMilliseconds,
} from "../../screens/metrics";
import type { TimeSpan } from "./chartModel";

/** The moment at which charts show their values, and the chart it's read from. */
export interface Crosshair {
  /** In Unix milliseconds. */
  moment: number;
  /** The chart under the pointer or with the focus: the only one that shows and announces the readout. */
  chartId: string;
}

/** The room that a chart needs beside its plot, and how wide it is with it, in pixels. */
export interface ChartMargins {
  width: number;
  left: number;
  right: number;
}

/** What the charts of a section share. */
export interface ChartSection {
  /** The range picked for the section. A chart can still show the last one (`provideShownRange`). */
  range: Readonly<Ref<MetricsRange>>;
  /** The time axis of every chart: the picked range up to now, whatever data each has. */
  timeSpan: ComputedRef<TimeSpan>;
  /** What each chart panel shows (`useChartTimeSpan`): the axis reaches every chart's newest point. */
  histories: Set<() => MetricsHistory | undefined>;
  /** Undefined while no chart is being read. */
  crosshair: Ref<Crosshair | undefined>;
  /** The margins each chart needs, by its ID: those of the same width take the widest, so that their time axes line up below each other. */
  margins: Map<string, ChartMargins>;
}

const chartSectionKey: InjectionKey<ChartSection> = Symbol("chartSection");

// How often a section's time axes move on: under two pixels at a time on the
// shortest range and the widest chart.
const AxisStepMilliseconds = 5_000;

/** The newest point of `history` that isn't after `limit`; -Infinity if there's none. */
function newestTime(history: MetricsHistory | undefined, limit: number): number {
  let newest = -Infinity;
  for (const { points } of history?.series ?? []) {
    // Oldest first, so the last that counts is the series' newest.
    for (let pointIndex = points.length - 1; pointIndex >= 0; pointIndex -= 1) {
      const time = points[pointIndex]?.[0] ?? -Infinity;
      if (time > limit) continue;
      newest = Math.max(newest, time);
      break;
    }
  }
  return newest;
}

/**
 * Makes every chart below the calling component share one time axis, the
 * given range up to now, and one crosshair. Call it in the setup of the
 * component that holds the section. The axis moves on by itself, also while
 * no data comes, so that an outage shows as an empty stretch at its end. It
 * reaches the newest point of any of its charts where that's a little later
 * (at most `FutureMarginMilliseconds`), so a live sample shows at once, on
 * the same axis as the rest.
 */
export function provideChartSection(range: Ref<MetricsRange>): void {
  const now = shallowRef(Date.now());
  const clock = setInterval(() => {
    now.value = Date.now();
  }, AxisStepMilliseconds);
  onScopeDispose(() => {
    clearInterval(clock);
  });
  const histories = shallowReactive(new Set<() => MetricsHistory | undefined>());
  const timeSpan = computed(() => {
    // Not `now`, which is a few seconds behind when a sample comes.
    const limit = Date.now() + FutureMarginMilliseconds;
    let to = now.value;
    for (const historyOf of histories) to = Math.max(to, newestTime(historyOf(), limit));
    return { from: to - RangeMilliseconds[range.value], to };
  });
  provide(chartSectionKey, {
    range,
    timeSpan,
    histories,
    crosshair: shallowRef(),
    margins: shallowReactive(new Map<string, ChartMargins>()),
  });
}

/**
 * Gives the charts below the calling component the time axis of the range that
 * their data is of, for while the section's range has changed and theirs isn't
 * there yet: a chart then stays as it was until it is. `shownRange` gives
 * undefined for as long as there's no data. The end of the axis and the
 * crosshair stay the section's. Outside a section it does nothing. Call it in
 * setup.
 */
export function provideShownRange(shownRange: () => MetricsRange | undefined): void {
  const section = useChartSection();
  if (section === undefined) return;
  const timeSpan = computed(() => {
    const { to } = section.timeSpan.value;
    return { from: to - RangeMilliseconds[shownRange() ?? section.range.value], to };
  });
  provide(chartSectionKey, { ...section, timeSpan });
}

/**
 * The section the calling component's charts are in, or undefined for a
 * chart on its own: its axis is then the stretch that has data, and its
 * crosshair only its own. Call it in setup.
 */
export function useChartSection(): ChartSection | undefined {
  return inject(chartSectionKey, undefined);
}

/**
 * The time span a chart panel's points are cut to: its section's, which then
 * reaches the newest point of the panel's `history`. Undefined for a panel
 * on its own, which shows every point it has. Call it in setup.
 */
export function useChartTimeSpan(
  history: () => MetricsHistory | undefined,
): ComputedRef<TimeSpan | undefined> {
  const section = useChartSection();
  section?.histories.add(history);
  onScopeDispose(() => {
    section?.histories.delete(history);
  });
  return computed(() => section?.timeSpan.value);
}
