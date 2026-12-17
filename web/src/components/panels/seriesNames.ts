import type { MetricsSeries } from "../../screens/metrics";

/**
 * A key for a series that stays the same across refetches: its name and its
 * labels, in label order.
 */
export function seriesKey(series: MetricsSeries): string {
  const labels: string[] = [];
  for (const [name, value] of Object.entries(series.labels)) labels.push(`${name}=${value}`);
  labels.sort();
  return `${series.name}{${labels.join(",")}}`;
}

/**
 * The name a series' label shows: the value of `labelKey` among its labels,
 * else its entry in `names`, else the series name without its namespace,
 * in words ("cpu usage ratio").
 */
export function seriesDisplayName(
  series: MetricsSeries,
  names: Record<string, string> | undefined,
  labelKey: string | undefined,
): string {
  if (labelKey !== undefined && Object.hasOwn(series.labels, labelKey)) {
    const labelValue = series.labels[labelKey];
    if (labelValue !== undefined && labelValue !== "") return labelValue;
  }
  if (names !== undefined && Object.hasOwn(names, series.name)) {
    const named = names[series.name];
    if (named !== undefined) return named;
  }
  const namespaceEnd = series.name.indexOf(".");
  return series.name.slice(namespaceEnd + 1).replaceAll("_", " ");
}
