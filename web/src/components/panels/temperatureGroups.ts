import type { Threshold } from "../../api/screen.gen";
import type { MetricsPoint, MetricsSeries } from "../../screens/metrics";
import type { ChartSeries } from "../chart/chartModel";

/** The temperature series, and each sensor's own high and critical marks. */
export const temperatureSeries = "core.temperature_celsius";
const highSeries = "core.temperature_high_celsius";
const criticalSeries = "core.temperature_critical_celsius";

/** The groups, in the order they're shown; a sensor in no known group is on the board. */
const groupNames = new Map([
  ["cpu", "CPU"],
  ["storage", "Storage"],
  ["network", "Network"],
  ["board", "Board"],
]);
const boardGroup = "Board";

/** One group's sensors, each its own series, with their distinct high and critical marks. */
export interface SensorGroup {
  name: string;
  sensors: ChartSeries[];
  thresholds: Threshold[];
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
  thresholds: Threshold[];
}

/** A label's value; only the series' own labels, never inherited properties such as `constructor`. */
function labelOf(series: MetricsSeries, label: string): string | undefined {
  return Object.hasOwn(series.labels, label) ? series.labels[label] : undefined;
}

function latestAverage(series: MetricsSeries): number | undefined {
  const latest = series.points[series.points.length - 1];
  return latest !== undefined && Number.isFinite(latest[1]) ? latest[1] : undefined;
}

/**
 * The hottest of several sensors at each moment: the highest average, and a
 * band from the highest minimum to the highest maximum, so a spike on any
 * sensor stays visible in the summary.
 */
export function hottestOf(sensors: MetricsPoint[][]): MetricsPoint[] {
  const byTime = new Map<number, MetricsPoint>();
  for (const points of sensors) {
    for (const [time, average, minimum, maximum] of points) {
      const hottest = byTime.get(time);
      if (hottest === undefined) byTime.set(time, [time, average, minimum, maximum]);
      else {
        byTime.set(time, [
          time,
          Math.max(hottest[1], average),
          Math.max(hottest[2], minimum),
          Math.max(hottest[3], maximum),
        ]);
      }
    }
  }
  const merged = [...byTime.values()];
  merged.sort((first, second) => first[0] - second[0]);
  return merged;
}

/** A group's sensors and marks, with the keys of the marks it has (see `thresholdKey`). */
type GroupBeingBuilt = SensorGroup & { seen: Set<string> };

function thresholdKey(threshold: Threshold): string {
  return `${threshold.severity}:${String(threshold.value)}`;
}

function addThreshold(thresholds: Threshold[], seen: Set<string>, threshold: Threshold): void {
  const key = thresholdKey(threshold);
  if (seen.has(key)) return;
  seen.add(key);
  thresholds.push(threshold);
}

/** The thresholds every group has, in the first group's order. */
function sharedThresholds(groups: GroupBeingBuilt[]): Threshold[] {
  const [first, ...rest] = groups;
  const shared: Threshold[] = [];
  for (const threshold of first?.thresholds ?? []) {
    const key = thresholdKey(threshold);
    let everyGroupHasIt = true;
    for (const group of rest) if (!group.seen.has(key)) everyGroupHasIt = false;
    if (everyGroupHasIt) shared.push(threshold);
  }
  return shared;
}

/**
 * Groups temperature sensors (CPU, storage, network, board) by the value of
 * `groupLabel`, each sensor named by `sensorLabel`; a sensor without a known
 * group is on the board. Each sensor's latest high and critical marks become
 * its group's threshold lines (warning and critical), counted once per value.
 * The mapping from a sensor's name to its group is the agent's or the hub's;
 * this only reads the label.
 */
export function groupTemperatures(
  series: MetricsSeries[],
  sensorLabel: string,
  groupLabel: string,
): GroupedTemperatures {
  const marks = new Map<string, { high?: number; critical?: number }>();
  for (const mark of series) {
    const sensor = labelOf(mark, sensorLabel) ?? "";
    const value = latestAverage(mark);
    if (value === undefined) continue;
    const sensorMarks = marks.get(sensor) ?? {};
    if (mark.name === highSeries) sensorMarks.high = value;
    else if (mark.name === criticalSeries) sensorMarks.critical = value;
    else continue;
    marks.set(sensor, sensorMarks);
  }

  const groups = new Map<string, GroupBeingBuilt>();
  for (const groupName of groupNames.values())
    groups.set(groupName, { name: groupName, sensors: [], thresholds: [], seen: new Set() });

  for (const sensorSeries of series) {
    if (sensorSeries.name !== temperatureSeries) continue;
    const sensor = labelOf(sensorSeries, sensorLabel) ?? "Sensor";
    const groupName =
      groupNames.get((labelOf(sensorSeries, groupLabel) ?? "").toLowerCase()) ?? boardGroup;
    const group = groups.get(groupName);
    if (group === undefined) continue;
    group.sensors.push({
      key: `${groupName}/${sensor}`,
      name: sensor,
      points: sensorSeries.points,
    });
    const sensorMarks = marks.get(sensor);
    if (sensorMarks?.high !== undefined) {
      addThreshold(group.thresholds, group.seen, {
        value: sensorMarks.high,
        severity: "warning",
        label: "High",
      });
    }
    if (sensorMarks?.critical !== undefined) {
      addThreshold(group.thresholds, group.seen, {
        value: sensorMarks.critical,
        severity: "critical",
        label: "Critical",
      });
    }
  }

  const shownGroups: SensorGroup[] = [];
  const groupsWithSensors: GroupBeingBuilt[] = [];
  const hottest: ChartSeries[] = [];
  for (const group of groups.values()) {
    if (group.sensors.length === 0) continue;
    groupsWithSensors.push(group);
    shownGroups.push({ name: group.name, sensors: group.sensors, thresholds: group.thresholds });
    const sensorPoints: MetricsPoint[][] = [];
    for (const sensor of group.sensors) sensorPoints.push(sensor.points);
    hottest.push({ key: group.name, name: group.name, points: hottestOf(sensorPoints) });
  }

  return { groups: shownGroups, hottest, thresholds: sharedThresholds(groupsWithSensors) };
}
