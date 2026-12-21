import {
  checkedMetricsSeries,
  hubDataSources,
  type ScreenDataSources,
} from "../screens/dataSources";
import {
  matchesLabels,
  type MetricsHistory,
  type MetricsQuery,
  type MetricsSeries,
} from "../screens/metrics";
import { resolvePointer } from "../screens/pointer";

// The demo's source makes a sample of each series every second.
const DemoIntervalMilliseconds = 1_000;

/**
 * The series of the demo's state (GET /api/v1/demo) that a metrics query
 * asks for: its names, with its labels, and only the points in its window,
 * as the metrics store answers. Rejects as `checkedMetricsSeries` does
 * when the state's metrics aren't readable.
 */
export function demoMetrics(state: unknown, query: MetricsQuery): MetricsHistory {
  const wantedNames = new Set(query.series);
  const answered: MetricsSeries[] = [];
  for (const series of checkedMetricsSeries(resolvePointer(state, "/metrics"))) {
    if (!wantedNames.has(series.name) || !matchesLabels(series.labels, query.labels)) continue;
    const points = [];
    for (const point of series.points)
      if (point[0] >= query.from && point[0] <= query.to) points.push(point);
    answered.push({ ...series, points });
  }
  return { pointIntervalMilliseconds: DemoIntervalMilliseconds, series: answered };
}

/**
 * Data sources for the demo page: everything from the hub, with the demo's
 * metrics history read from its state (GET /api/v1/demo), since the hub's
 * metrics history endpoint comes with m1/metrics-store. Development only,
 * like the hub's demo source.
 */
export const demoSources: ScreenDataSources = {
  fetchScreen: (id, signal) => hubDataSources.fetchScreen(id, signal),
  fetchOperation: (request, signal) => hubDataSources.fetchOperation(request, signal),
  async fetchMetrics(query, signal) {
    const state = await hubDataSources.fetchOperation(
      { operation: "getDemo", parameters: {} },
      signal,
    );
    return demoMetrics(state, query);
  },
  runCapability: (request) => hubDataSources.runCapability(request),
  requestMachineUpdate: (machineId) => hubDataSources.requestMachineUpdate(machineId),
  saveOperation: (request, changes) => hubDataSources.saveOperation(request, changes),
  saveMachineModule: (machineId, moduleId, change) =>
    hubDataSources.saveMachineModule(machineId, moduleId, change),
  registerMachine: (registration) => hubDataSources.registerMachine(registration),
  issueMachineToken: (machineId, platform) => hubDataSources.issueMachineToken(machineId, platform),
  createZone: (creation) => hubDataSources.createZone(creation),
  deleteZone: (zoneId) => hubDataSources.deleteZone(zoneId),
};
