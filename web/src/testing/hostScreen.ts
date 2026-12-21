import type { Screen } from "../api/screen.gen";
import { type FixtureHost, fixtureMachines, hostHistory } from "../fixtures/hosts";
import type { ScreenDataSources } from "../screens/dataSources";
import type { MetricsHistory, MetricsQuery } from "../screens/metrics";
import { testSources } from "./screenTesting";
import declaration from "../../../internal/hub/screens/core/host.json";

/**
 * The declaration that the hub embeds and validates, so tests render what it
 * serves. The hub's own tests check it: TypeScript can't tell for a JSON file.
 */
export const HostScreen = declaration as unknown as Screen;

// Far fewer points than the page asks for: jsdom draws every chart again each
// time the clock moves on, which takes seconds with all of them.
const PointsPerSeries = 40;

/** A fixture host's answer to a panel's whole query, as the hub's one-series answers put together. */
export function fixtureMetrics({ machineId, series, from, to }: MetricsQuery) {
  const answer: MetricsHistory = { pointIntervalMilliseconds: 15_000, series: [] };
  for (const name of series) {
    const history = hostHistory(machineId as FixtureHost, {
      name,
      from,
      to,
      points: PointsPerSeries,
    });
    answer.pointIntervalMilliseconds = history.pointIntervalMilliseconds;
    answer.series.push(...history.series);
  }
  return answer;
}

/**
 * Data sources that serve the host screen and answer for the fixture hosts by
 * their IDs, with the hub's thresholds, unless overridden.
 */
export function hostSources(overrides: Partial<ScreenDataSources> = {}): ScreenDataSources {
  return testSources({
    fetchScreen: () => Promise.resolve(HostScreen),
    fetchOperation: ({ operation, parameters }) => {
      if (operation === "getMachine")
        return Promise.resolve(fixtureMachines[parameters.id as FixtureHost]);
      if (operation === "getMeterThresholds") return Promise.resolve(FixtureThresholds);
      if (operation === "getRelease") return Promise.resolve(VerifiedRelease);
      if (operation === "listZones") return Promise.resolve({ zones: [] });
      return Promise.reject(new Error(`The host screen asked for ${operation}.`));
    },
    fetchMetrics: (query) => Promise.resolve(fixtureMetrics(query)),
    ...overrides,
  });
}

/** What GET /api/v1/release answers once the hub has its release. */
export const VerifiedRelease = { status: "verified", version: "v0.3.0", artifacts: [] };

/** What GET /api/v1/metrics/thresholds answers, with numbers that aren't the hub's, so that a copy of those in the UI shows. */
export const FixtureThresholds = {
  memory: { warning: 0.7, critical: 0.91 },
  disk: { warning: 0.6, critical: 0.88 },
};
