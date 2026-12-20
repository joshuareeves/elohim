import type { ChartOptions } from "../../api/screen.gen";
import type { MetricsHistory } from "../../screens/metrics";
import { chartPoints, type ChartSeries, type TimeSpan } from "../chart/chartModel";
import { sharesOf, totalsOf } from "../chart/shares";
import { seriesDisplayName, seriesKey } from "./seriesNames";

/** The part of a chart panel's options that decides which series it shows, in which order and named how. */
export type SeriesOptions = Pick<
  ChartOptions,
  "seriesKind" | "names" | "labelKey" | "labelValues" | "omittedLabelValues" | "totalSeries"
>;

/**
 * A metrics history as the series of a declared chart: without the omitted
 * label values, in the order of the declaration (the binding's metrics, then
 * the declared label values, then the rest as they came), each with the
 * place and the name the declaration gives it. A pair of metrics with a
 * label becomes a mirrored pair for each of the label's values. With a total
 * among the metrics, the others are ratios of it. Only points within `timeSpan`
 * are kept, if there is one. `metricNames` are the binding's series.
 */
export function chartSeriesOf(
  history: MetricsHistory,
  metricNames: string[],
  options: SeriesOptions,
  timeSpan?: TimeSpan,
): ChartSeries[] {
  const {
    seriesKind,
    names,
    labelKey,
    labelValues = [],
    omittedLabelValues = [],
    totalSeries,
  } = options;
  const totals = totalSeries === undefined ? undefined : totalsOf(history.series, totalSeries);
  const omittedValues = new Set(omittedLabelValues);
  const declaredValues = new Map<string, { place: number; name?: string }>();
  for (const [place, { value, name }] of labelValues.entries())
    declaredValues.set(value, { place, name });
  const metricPlaces = new Map<string, number>();
  for (const metricName of metricNames)
    if (metricName !== totalSeries) metricPlaces.set(metricName, metricPlaces.size);

  const placed: { metricPlace: number; labelPlace: number; series: ChartSeries }[] = [];
  for (const series of history.series) {
    if (series.name === totalSeries) continue;
    const labelValue =
      labelKey !== undefined && Object.hasOwn(series.labels, labelKey)
        ? series.labels[labelKey]
        : undefined;
    if (labelValue !== undefined && omittedValues.has(labelValue)) continue;
    const declared = labelValue === undefined ? undefined : declaredValues.get(labelValue);
    const metricPlace = metricPlaces.get(series.name) ?? metricPlaces.size;
    const labelPlace = declared?.place ?? labelValues.length;

    const points = chartPoints(series, history.pointIntervalMilliseconds, timeSpan);
    const chartSeries: ChartSeries = {
      key: seriesKey(series),
      name: declared?.name ?? seriesDisplayName(series, names, labelKey),
      points: totals === undefined ? points : sharesOf(points, series.labels, totals),
    };
    if (metricPlaces.size > 1) chartSeries.place = metricPlace;
    else if (labelValues.length > 0) chartSeries.place = labelPlace;
    if (seriesKind === "pair" && metricPlaces.size > 1 && labelValue !== undefined) {
      chartSeries.category = labelValue;
      chartSeries.sideName = seriesDisplayName(series, names, undefined);
    }
    placed.push({ metricPlace, labelPlace, series: chartSeries });
  }
  placed.sort(
    (first, second) =>
      first.metricPlace - second.metricPlace || first.labelPlace - second.labelPlace,
  );
  const ordered: ChartSeries[] = [];
  for (const { series } of placed) ordered.push(series);
  return ordered;
}
