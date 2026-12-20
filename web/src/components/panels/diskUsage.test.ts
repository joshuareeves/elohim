import { describe, expect, it } from "vitest";

import type { MetricsSeries } from "../../screens/metrics";
import { mountUsages } from "./diskUsage";

const Interval = 15_000;

/** A mount's two series, half full, with a point at each of `times`. */
function mountSeries(labels: Record<string, string>, ...times: number[]): MetricsSeries[] {
  const used: MetricsSeries["points"] = [];
  const total: MetricsSeries["points"] = [];
  for (const time of times) {
    used.push([time, 50, 50, 50]);
    total.push([time, 100, 100, 100]);
  }
  return [
    { name: "core.disk_used_bytes", labels, points: used },
    { name: "core.disk_total_bytes", labels, points: total },
  ];
}

function usagesOf(series: MetricsSeries[], to: number, pointIntervalMilliseconds = Interval) {
  const shown = { history: { series, pointIntervalMilliseconds }, timeSpan: { from: 0, to } };
  return mountUsages(shown, shown);
}

function currentMounts(...usages: Parameters<typeof usagesOf>): string[] {
  const mounts: string[] = [];
  for (const { mount, isCurrent } of usagesOf(...usages)) if (isCurrent) mounts.push(mount);
  return mounts;
}

// m1/host-screens AC-9: a row for each mount, and no meter for what isn't current.
describe("mountUsages", () => {
  it("is in the order of the paths, not of how full they are or how they came", () => {
    const series = [
      ...mountSeries({ mount: "/var" }, 0),
      ...mountSeries({ mount: "/" }, 0),
      ...mountSeries({ mount: "/srv/media" }, 0),
      ...mountSeries({ mount: "/srv" }, 0),
    ];
    expect(usagesOf(series, 0).map(({ mount }) => mount)).toEqual([
      "/",
      "/srv",
      "/srv/media",
      "/var",
    ]);
  });

  it("counts a mount as current up to a minute before the newest point of all", () => {
    const minute = 60_000;
    const series = [
      ...mountSeries({ mount: "/" }, 10 * minute),
      ...mountSeries({ mount: "/a-minute" }, 9 * minute),
      ...mountSeries({ mount: "/longer" }, 9 * minute - 1),
    ];
    expect(currentMounts(series, 10 * minute)).toEqual(["/", "/a-minute"]);
  });

  it("has nothing current on a host whose data has stopped", () => {
    const series = mountSeries({ mount: "/" }, 0, Interval);
    expect(currentMounts(series, Interval + 60_000)).toEqual(["/"]);
    expect(currentMounts(series, Interval + 60_001)).toEqual([]);
  });

  // A longer range's points are averages over up to 2.4 hours.
  it("takes how full a mount is now from the last hour, whatever the shown range", () => {
    const hour = 3_600_000;
    const day = 24 * hour;
    const shown = {
      history: {
        series: [
          ...mountSeries({ mount: "/" }, 0, 20 * hour),
          ...mountSeries({ mount: "/unplugged" }, 0, 10 * hour),
        ],
        pointIntervalMilliseconds: 2 * hour,
      },
      timeSpan: { from: 0, to: day },
    };
    const [used, total] = mountSeries({ mount: "/" }, day - Interval);
    if (used === undefined || total === undefined) throw new Error("a mount has two series");
    const lastHour = {
      history: {
        series: [
          { ...used, points: [[day - Interval, 93, 93, 93]] satisfies typeof used.points },
          total,
        ],
        pointIntervalMilliseconds: Interval,
      },
      timeSpan: { from: day - hour, to: day },
    };
    const [current, unplugged] = mountUsages(shown, lastHour);
    expect(current).toMatchObject({ isCurrent: true, newest: { average: 0.93 } });
    expect(current?.points.map(({ average }) => average)).toEqual([0.5, 0.5]);
    expect(unplugged).toMatchObject({ isCurrent: false, newest: { time: 10 * hour } });
    // Without anything in the last hour nothing is current.
    const nothing = { ...lastHour, history: { ...lastHour.history, series: [] } };
    for (const { isCurrent } of mountUsages(shown, nothing)) expect(isCurrent).toBe(false);
  });

  it("counts only series with the mount as their one label", () => {
    const series = [
      ...mountSeries({ mount: "/", device: "sda1" }, 0),
      ...mountSeries({ device: "sda1" }, 0),
    ];
    expect(usagesOf(series, 0)).toEqual([]);
  });
});
