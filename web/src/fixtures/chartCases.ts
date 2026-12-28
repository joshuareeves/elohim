import type { Screen } from "../api/screen.gen";
import { PanelLoadError, type ScreenDataSources } from "../screens/dataSources";
import type { MetricsPoint, MetricsSeries } from "../screens/metrics";
import { syntheticPoints } from "./metricSeries";
import declaration from "./screens/chart-cases.json";

const StepMilliseconds = 30_000;
const PointCount = 120;

function pointsAround(base: number, seed: number, ceiling?: number): MetricsPoint[] {
  return syntheticPoints({
    count: PointCount,
    stepMilliseconds: StepMilliseconds,
    base,
    swing: base * 0.2,
    spread: base * 0.25,
    ceiling,
    seed,
  });
}

/** `points` without those from index `first` up to `end`: an outage. */
function withoutPoints(points: MetricsPoint[], first: number, end: number): MetricsPoint[] {
  return [...points.slice(0, first), ...points.slice(end)];
}

const ReceiveSeries = "core.network_receive_bytes_per_second";
const TransmitSeries = "core.network_transmit_bytes_per_second";

function interfaceSeries(): MetricsSeries[] {
  const received: MetricsSeries[] = [];
  const transmitted: MetricsSeries[] = [];
  const names = ["br0", "enp3s0", "enp4s0", "tailscale0", "veth1a2b", "veth3c4d", "vlan20"];
  for (const [interfaceIndex, name] of names.entries()) {
    const labels = { interface: name };
    const base = 900_000 - 110_000 * interfaceIndex;
    received.push({
      name: ReceiveSeries,
      labels,
      points: pointsAround(base, 110 + interfaceIndex),
    });
    transmitted.push({
      name: TransmitSeries,
      labels,
      points: pointsAround(base * 0.6, 120 + interfaceIndex),
    });
  }
  return [...received, ...transmitted];
}

function coreSeries(): MetricsSeries[] {
  const busyCores = new Map([
    [3, 0.85],
    [7, 0.7],
    [12, 0.58],
    [20, 0.46],
    [29, 0.36],
  ]);
  const series: MetricsSeries[] = [];
  for (let core = 0; core < 32; core += 1) {
    series.push({
      name: "core.cpu_core_usage_ratio",
      labels: { core: String(core) },
      points: pointsAround(busyCores.get(core) ?? 0.1, 200 + core, 1),
    });
  }
  return series;
}

/** One series for each value of a label, around the value's typical level. */
function seriesByLabel(
  name: string,
  label: string,
  levels: [labelValue: string, base: number][],
): MetricsSeries[] {
  const series: MetricsSeries[] = [];
  for (const [levelIndex, [labelValue, base]] of levels.entries()) {
    series.push({
      name,
      labels: { [label]: labelValue },
      points: pointsAround(base, 300 + levelIndex),
    });
  }

  return series;
}

const cpuPoints = pointsAround(0.35, 101);

const seriesByPanel = new Map<string, MetricsSeries[]>([
  ["gap", [{ name: "core.cpu_usage_ratio", labels: {}, points: withoutPoints(cpuPoints, 50, 75) }]],
  [
    "lone-point",
    [
      {
        name: "core.cpu_usage_ratio",
        labels: {},
        // The point at index 50 is alone; nothing after index 90.
        points: withoutPoints(withoutPoints(cpuPoints.slice(0, 90), 51, 62), 38, 50),
      },
    ],
  ],
  [
    "mirrored-gap",
    [
      {
        name: ReceiveSeries,
        labels: {},
        points: withoutPoints(pointsAround(2_400_000, 102), 60, 80),
      },
      { name: TransmitSeries, labels: {}, points: pointsAround(1_500_000, 103) },
    ],
  ],
  [
    "missing-part",
    [
      { name: "core.memory_used_bytes", labels: {}, points: pointsAround(9e9, 104) },
      { name: "core.memory_free_bytes", labels: {}, points: pointsAround(5e9, 105) },
    ],
  ],
  ["interfaces", interfaceSeries()],
  ["cores", coreSeries()],
  [
    "cpu-states",
    seriesByLabel("core.cpu_time_ratio", "state", [
      ["idle", 0.7],
      ["iowait", 0.06],
      ["softirq", 0.02],
      ["system", 0.09],
      ["user", 0.13],
    ]),
  ],
  [
    "load",
    // In the order the hub answers: by label.
    seriesByLabel("core.load_average", "window", [
      ["15m", 1.1],
      ["1m", 2.4],
      ["5m", 1.7],
    ]),
  ],
]);

/**
 * Data sources for the chart cases page: its declaration is a fixture too, and
 * each panel's history is made up, by panel ID, and the same on every run. It ends at `fixtureEnd`, so freeze the clock there.
 */
export const chartCasesSources: ScreenDataSources = {
  fetchScreen: () => Promise.resolve(declaration as unknown as Screen),
  fetchOperation: () => Promise.reject(new PanelLoadError("The chart cases only have metrics.")),
  fetchMetrics: (query) =>
    Promise.resolve({
      pointIntervalMilliseconds: StepMilliseconds,
      series: seriesByPanel.get(query.panelId) ?? [],
    }),
  runCapability: () => Promise.reject(new PanelLoadError("The chart cases only have metrics.")),
  requestMachineUpdate: () =>
    Promise.reject(new PanelLoadError("The chart cases only have metrics.")),
  saveOperation: () => Promise.reject(new PanelLoadError("The chart cases only have metrics.")),
  saveMachineModule: () => Promise.reject(new PanelLoadError("The chart cases only have metrics.")),
  registerMachine: () => Promise.reject(new PanelLoadError("The chart cases only have metrics.")),
  issueMachineToken: () => Promise.reject(new PanelLoadError("The chart cases only have metrics.")),
  createZone: () => Promise.reject(new PanelLoadError("The chart cases only have metrics.")),
  deleteZone: () => Promise.reject(new PanelLoadError("The chart cases only have metrics.")),
  createBackup: () => Promise.reject(new PanelLoadError("The chart cases only have metrics.")),
  deleteReplacedData: () =>
    Promise.reject(new PanelLoadError("The chart cases only have metrics.")),
  dismissRestoreNotice: () =>
    Promise.reject(new PanelLoadError("The chart cases only have metrics.")),
};
