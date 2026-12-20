import type { Threshold } from "../../api/screen.gen";
import type { MetricsHistory, MetricsSeries } from "../../screens/metrics";
import {
  type ChartPoint,
  chartPoints,
  type ChartSeries,
  type ChartThreshold,
  mergePoints,
  type TimeSpan,
} from "../chart/chartModel";
import { sensorGroupOf, type SensorGroupName, SensorGroupNames } from "./sensorGroups";

/** The temperature series, and each sensor's own high and critical marks. */
export const TemperatureSeries = "core.temperature_celsius";
const HighSeries = "core.temperature_high_celsius";
const CriticalSeries = "core.temperature_critical_celsius";

/** One group's sensors, each its own series, with their distinct high and critical marks, which name their sensors unless they're those of all. */
export interface SensorGroup {
  name: SensorGroupName;
  sensors: ChartSeries[];
  thresholds: ChartThreshold[];
}

/** Sensors grouped for the panel, with each group's hottest sensor as one series per group. */
export interface GroupedTemperatures {
  groups: SensorGroup[];
  /** Per group, the hottest sensor at each moment; named after the group. */
  hottest: ChartSeries[];
  /**
   * The marks every group shares, if any: a mark one group doesn't have
   * would make another group's healthy line read as a breach. Each group's
   * own marks are in `groups`.
   */
  thresholds: ChartThreshold[];
}

/** A label's value; only the series' own labels, never inherited properties such as `constructor`. */
function labelOf(series: MetricsSeries, label: string): string | undefined {
  return Object.hasOwn(series.labels, label) ? series.labels[label] : undefined;
}

function latestAverage(series: MetricsSeries): number | undefined {
  const latest = series.points[series.points.length - 1];
  return latest !== undefined && Number.isFinite(latest[1]) ? latest[1] : undefined;
}

/** A group's sensors, and its marks by `addMark`'s key, each with the names of the sensors that have it. */
interface GroupBeingBuilt {
  name: SensorGroupName;
  sensors: ChartSeries[];
  marks: Map<string, { threshold: Threshold; sensors: string[] }>;
}

function addMark({ marks }: GroupBeingBuilt, sensor: string, threshold: Threshold): void {
  const key = `${threshold.severity}:${String(threshold.value)}`;
  const mark = marks.get(key) ?? { threshold, sensors: [] };
  marks.set(key, mark);
  mark.sensors.push(sensor);
}

function groupThresholds({ sensors, marks }: GroupBeingBuilt): ChartThreshold[] {
  const thresholds: ChartThreshold[] = [];
  for (const mark of marks.values()) {
    thresholds.push(
      mark.sensors.length < sensors.length
        ? { ...mark.threshold, sources: mark.sensors }
        : mark.threshold,
    );
  }
  return thresholds;
}

/** The thresholds every group has, in the first group's order. */
function sharedThresholds(groups: GroupBeingBuilt[]): Threshold[] {
  const [first, ...rest] = groups;
  const shared: Threshold[] = [];
  for (const [key, { threshold }] of first?.marks ?? []) {
    let everyGroupHasIt = true;
    for (const group of rest) if (!group.marks.has(key)) everyGroupHasIt = false;
    if (everyGroupHasIt) shared.push(threshold);
  }
  return shared;
}

/**
 * Groups temperature sensors (CPU, storage, network, board) by their names
 * (`sensorGroupOf`), which are the values of `sensorLabel`. Each sensor's
 * latest high and critical marks become its group's threshold lines (warning
 * and critical), counted once per value; a high mark that isn't below the
 * critical one is left out, since some chips report them the wrong way around.
 * Only the points within `timeSpan` are kept, if there is one; a sensor
 * without any isn't shown.
 */
export function groupTemperatures(
  { series, pointIntervalMilliseconds }: MetricsHistory,
  sensorLabel: string,
  timeSpan?: TimeSpan,
): GroupedTemperatures {
  const marks = new Map<string, { high?: number; critical?: number }>();
  for (const mark of series) {
    const sensor = labelOf(mark, sensorLabel) ?? "";
    const value = latestAverage(mark);
    if (value === undefined) continue;
    const sensorMarks = marks.get(sensor) ?? {};
    if (mark.name === HighSeries) sensorMarks.high = value;
    else if (mark.name === CriticalSeries) sensorMarks.critical = value;
    else continue;
    marks.set(sensor, sensorMarks);
  }

  const groups = new Map<SensorGroupName, GroupBeingBuilt>();
  for (const groupName of SensorGroupNames)
    groups.set(groupName, { name: groupName, sensors: [], marks: new Map() });

  for (const sensorSeries of series) {
    if (sensorSeries.name !== TemperatureSeries) continue;
    const points = chartPoints(sensorSeries, pointIntervalMilliseconds, timeSpan);
    if (points.length === 0) continue;
    const sensor = labelOf(sensorSeries, sensorLabel) ?? "Sensor";
    const groupName = sensorGroupOf(sensor);
    const group = groups.get(groupName);
    if (group === undefined) continue;
    group.sensors.push({ key: `${groupName}/${sensor}`, name: sensor, points });
    const { high, critical = Infinity } = marks.get(sensor) ?? {};
    if (high !== undefined && high < critical)
      addMark(group, sensor, { value: high, severity: "warning", label: "High" });

    if (critical !== Infinity)
      addMark(group, sensor, { value: critical, severity: "critical", label: "Critical" });
  }

  const shownGroups: SensorGroup[] = [];
  const groupsWithSensors: GroupBeingBuilt[] = [];
  const hottest: ChartSeries[] = [];
  for (const group of groups.values()) {
    if (group.sensors.length === 0) continue;
    groupsWithSensors.push(group);
    shownGroups.push({
      name: group.name,
      sensors: group.sensors,
      thresholds: groupThresholds(group),
    });
    const sensorPoints: ChartPoint[][] = [];
    for (const sensor of group.sensors) sensorPoints.push(sensor.points);
    // So that a spike on any sensor stays visible in the summary.
    hottest.push({
      key: group.name,
      name: group.name,
      points: mergePoints(sensorPoints, "highest"),
    });
  }

  return { groups: shownGroups, hottest, thresholds: sharedThresholds(groupsWithSensors) };
}
