import type { MetricsHistory } from "../../screens/metrics";
import { chartPoints, type ChartPoint, type TimeSpan } from "../chart/chartModel";
import { missingSince } from "../chart/chartReading";
import { sharesOf, totalsOf } from "../chart/shares";

const UsedSeries = "core.disk_used_bytes";
const TotalSeries = "core.disk_total_bytes";
const MountLabel = "mount";

/** How much older than the newest point of all mounts a mount's newest may be and still count as current. */
const MaximumAgeMilliseconds = 60_000;

/** A history of the disks' series, and the stretch of it that counts: all of it without one. */
export interface UsageHistory {
  history: MetricsHistory;
  timeSpan?: TimeSpan;
}

/** One mount's usage. */
export interface MountUsage {
  /** The mount's path: agent data, to be shown as text only. */
  mount: string;
  /** The ratio of the used space over the shown range, oldest first, each with the amounts behind it. Never empty. */
  points: ChartPoint[];
  /** The mount's last point, of the last hour if it has any there. */
  newest: ChartPoint;
  /** Whether `newest` can be shown as how full the disk is now; otherwise it's only when the mount was last seen. */
  isCurrent: boolean;
}

/** The points of each mount that has any. Only series with the mount as their only label count, as on the hub. */
function pointsByMount({ history, timeSpan }: UsageHistory): Map<string, ChartPoint[]> {
  const totals = totalsOf(history.series, TotalSeries);
  const mounts = new Map<string, ChartPoint[]>();
  for (const used of history.series) {
    const mount = Object.hasOwn(used.labels, MountLabel) ? used.labels[MountLabel] : undefined;
    if (used.name !== UsedSeries || mount === undefined || Object.keys(used.labels).length > 1)
      continue;
    const points = sharesOf(
      chartPoints(used, history.pointIntervalMilliseconds, timeSpan),
      used.labels,
      totals,
    );
    if (points.length > 0) mounts.set(mount, points);
  }
  return mounts;
}

/** The time from which on a mount's newest point makes it current; Infinity if no mount is, since the data has stopped. */
function currentSince(lastHour: UsageHistory, mounts: Map<string, ChartPoint[]>): number {
  let newest: ChartPoint | undefined;
  for (const points of mounts.values()) {
    const last = points[points.length - 1];
    if (last !== undefined && (newest === undefined || last.time > newest.time)) newest = last;
  }
  if (newest === undefined) return Infinity;
  const end = lastHour.timeSpan?.to ?? newest.time;
  const hasDataStopped =
    missingSince([newest], end) !== undefined && end - newest.time > MaximumAgeMilliseconds;
  return hasDataStopped ? Infinity : newest.time - MaximumAgeMilliseconds;
}

/**
 * The usage of each mount that has any in the `shown` range, in the order of
 * their paths. How full each is now comes from `lastHour`, whose points are
 * the samples themselves. A mount isn't current if its newest point is over a
 * minute older than the newest of all, as one that was unplugged; and none is
 * if the newest of all has no data after it, as on a host that's down, which
 * has no current values anywhere.
 */
export function mountUsages(shown: UsageHistory, lastHour: UsageHistory): MountUsage[] {
  const lastHourMounts = pointsByMount(lastHour);
  const oldestCurrentTime = currentSince(lastHour, lastHourMounts);
  const usages: MountUsage[] = [];
  for (const [mount, points] of pointsByMount(shown)) {
    const newestPoints = lastHourMounts.get(mount) ?? points;
    const newest = newestPoints[newestPoints.length - 1];
    if (newest === undefined) continue;
    usages.push({ mount, points, newest, isCurrent: newest.time >= oldestCurrentTime });
  }
  usages.sort((first, second) => (first.mount < second.mount ? -1 : 1));
  return usages;
}
