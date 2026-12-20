import type { Client } from "openapi-fetch";
import { inject, type InjectionKey } from "vue";

import { api } from "../api/client";
import type { components, operations, paths } from "../api/openapi.gen";
import type { Screen } from "../api/screen.gen";
import { LabelNamePattern } from "../live/liveMessages";
import type { MetricsHistory, MetricsPoint, MetricsQuery, MetricsSeries } from "./metrics";

/**
 * A panel couldn't get its data. The message is the reason as a sentence,
 * shown in the panel's error state ("The hub answered 404 Not Found."), so
 * write it for the user: what failed, never internal detail.
 */
export class PanelLoadError extends Error {
  override name = "PanelLoadError";
}

/**
 * The hub gave a metrics query up because it took too long. Asking again would
 * most likely take as long, so nothing does by itself while the panel has
 * nothing to show (`hasGivenUp`).
 */
export class MetricsTimeoutError extends PanelLoadError {
  override name = "MetricsTimeoutError";
}

/**
 * What an operation was asked for doesn't exist: the hub answered 404. As with
 * `MetricsTimeoutError`, nothing asks again by itself while there's nothing to show.
 */
export class NotFoundError extends PanelLoadError {
  override name = "NotFoundError";
}

/**
 * An API operation to call, with every parameter already resolved from the route
 * or the declaration. It doesn't say which panel asks: the panels of a screen
 * that ask the same share one request.
 */
export interface OperationRequest {
  operation: string;
  parameters: Record<string, string>;
}

/** A module capability to run on one machine with an input. */
export interface CapabilityRequest {
  /** The panel asking; fixture sources answer by it. */
  panelId: string;
  module: string;
  capability: string;
  machineId: string;
  input: Record<string, unknown>;
}

/**
 * Where the renderer gets screens and panels their data: the hub's API, or
 * fixtures in tests and on the fixture pages. Each method rejects with a
 * `PanelLoadError` whose message is the reason to show; an abort through
 * `signal` rejects as the fetch does. Provide another implementation under
 * `screenDataSourcesKey` for a subtree of components.
 */
export interface ScreenDataSources {
  /** A screen's declaration, as the hub serves it (already checked against the schema). */
  fetchScreen(id: string, signal: AbortSignal): Promise<Screen>;
  fetchOperation(request: OperationRequest, signal: AbortSignal): Promise<unknown>;
  /** A MetricsHistory as it arrives: untrusted until `checkedMetricsHistory` has read it. */
  fetchMetrics(query: MetricsQuery, signal: AbortSignal): Promise<unknown>;
  runCapability(request: CapabilityRequest): Promise<unknown>;
  /**
   * Asks the hub to update a machine's agent. That it resolves says only that
   * the hub took the request: what becomes of it shows in the machine.
   */
  requestMachineUpdate(machineId: string): Promise<void>;
}

// Bounds on a metrics answer. A machine has at most 500 series (the shared
// limit, MaximumSeriesPerAgent in internal/shared/agentprotocol), so a panel
// can ask for that many. Points are far more than any chart draws (300 a
// series), so only a broken or hostile answer reaches that bound.
export const MaximumSeries = 500;
const MaximumPoints = 10_000;
const MaximumLabels = 64;

const UnreadableMetrics = "The hub sent metrics in a shape the UI can't read.";

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function checkedPoint(value: unknown): MetricsPoint {
  if (!Array.isArray(value) || value.length !== 4) throw new PanelLoadError(UnreadableMetrics);
  const [time, average, minimum, maximum] = value as unknown[];
  if (
    typeof time !== "number" ||
    typeof average !== "number" ||
    typeof minimum !== "number" ||
    typeof maximum !== "number"
  )
    throw new PanelLoadError(UnreadableMetrics);

  return [time, average, minimum, maximum];
}

function checkedLabels(value: unknown): Record<string, string> {
  if (!isRecord(value)) throw new PanelLoadError(UnreadableMetrics);
  const entries = Object.entries(value);
  if (entries.length > MaximumLabels) throw new PanelLoadError(UnreadableMetrics);
  // A fresh object without a prototype: a label named __proto__ or
  // constructor is only ever a label.
  const labels = Object.create(null) as Record<string, string>;
  for (const [name, labelValue] of entries) {
    if (typeof labelValue !== "string") throw new PanelLoadError(UnreadableMetrics);
    labels[name] = labelValue;
  }
  return labels;
}

/**
 * Reads a list of metrics series, checking its whole shape: an array of at
 * most 500 series, each a name, string labels and at most 10,000 points of
 * four numbers. Anything else throws a `PanelLoadError`, so a panel shows
 * the reason instead of drawing part of it. Every series and point is
 * copied, so nothing of the list but its checked values reaches a panel.
 * For a whole answer, use `checkedMetricsHistory`.
 */
export function checkedMetricsSeries(answer: unknown): MetricsSeries[] {
  if (!Array.isArray(answer) || answer.length > MaximumSeries)
    throw new PanelLoadError(UnreadableMetrics);

  const series: MetricsSeries[] = [];
  for (const item of answer as unknown[]) {
    if (!isRecord(item) || typeof item.name !== "string" || !Array.isArray(item.points))
      throw new PanelLoadError(UnreadableMetrics);

    const rawPoints = item.points as unknown[];
    if (rawPoints.length > MaximumPoints) throw new PanelLoadError(UnreadableMetrics);
    const points: MetricsPoint[] = [];
    for (const point of rawPoints) points.push(checkedPoint(point));
    series.push({ name: item.name, labels: checkedLabels(item.labels), points });
  }
  return series;
}

function checkedPointInterval(value: unknown): number {
  if (typeof value !== "number" || !Number.isFinite(value) || value <= 0)
    throw new PanelLoadError(UnreadableMetrics);

  return value;
}

/**
 * Reads what `fetchMetrics` answered (from the hub, or any source) as a
 * history, before a panel uses any of it: its series as
 * `checkedMetricsSeries` reads them, and a point interval above zero.
 * Anything else throws a `PanelLoadError` too.
 */
export function checkedMetricsHistory(answer: unknown): MetricsHistory {
  if (!isRecord(answer)) throw new PanelLoadError(UnreadableMetrics);
  return {
    pointIntervalMilliseconds: checkedPointInterval(answer.pointIntervalMilliseconds),
    series: checkedMetricsSeries(answer.series),
  };
}

/** Overrides the data sources for every component below the one that provides it. */
export const screenDataSourcesKey: InjectionKey<ScreenDataSources> = Symbol("screenDataSources");

// The path of each GET operation in the contract, by operationId, so a
// binding can name an operation as declarations do. The types tie each entry
// to the contract: a missing GET operation, a wrong path or a path whose GET
// is another operation fails the type check.
type ReadPath<Operation extends keyof operations> = {
  [Path in keyof paths]: paths[Path] extends { get: operations[Operation] } ? Path : never;
}[keyof paths];
type ReadOperation = {
  [Operation in keyof operations]: ReadPath<Operation> extends never ? never : Operation;
}[keyof operations];

const ReadOperationPaths: { [Operation in ReadOperation]: ReadPath<Operation> } = {
  getVersion: "/api/v1/version",
  getScreen: "/api/v1/screens/{id}",
  listMachines: "/api/v1/machines",
  getMachine: "/api/v1/machines/{id}",
  getMachineMetrics: "/api/v1/machines/{id}/metrics",
  getLatestMetrics: "/api/v1/metrics/latest",
  getMeterThresholds: "/api/v1/metrics/thresholds",
  getOverview: "/api/v1/overview",
  getSettings: "/api/v1/settings",
  getRelease: "/api/v1/release",
  getDemo: "/api/v1/demo",
};

/** The path a binding's operation reads from, or undefined for an operation that isn't a GET in the contract. */
export function readOperationPath(operation: string): string | undefined {
  return Object.hasOwn(ReadOperationPaths, operation)
    ? ReadOperationPaths[operation as ReadOperation]
    : undefined;
}

type Problem = components["schemas"]["Problem"];

function isProblem(body: unknown): body is Problem {
  return (
    typeof body === "object" &&
    body !== null &&
    typeof (body as Problem).title === "string" &&
    typeof (body as Problem).status === "number"
  );
}

/** The reason an API call failed, as a sentence for a panel's error state. */
export function failureReason(status: number, body: unknown): string {
  if (!isProblem(body)) return `The hub answered with status ${String(status)}.`;
  const detail = typeof body.detail === "string" && body.detail !== "" ? `: ${body.detail}` : "";
  const reason = `The hub answered ${String(status)} ${body.title}${detail}`;
  // The hub's details are sentences, with their period.
  return reason.endsWith(".") ? reason : `${reason}.`;
}

// A binding's operation and parameters are only known at run time, from the
// declaration (which the hub checked against the contract), so the call
// can't use the client's per-path parameter types.
type UntypedGet = (
  path: string,
  options: {
    params: { path: Record<string, string>; query: Record<string, string> };
    signal: AbortSignal;
  },
) => Promise<{ data?: unknown; error?: unknown; response: Response }>;

// The status of a metrics query that took too long (api/openapi.yaml).
const TimeoutStatus = 503;
const NotFoundStatus = 404;

function metricsError(status: number, reason: string): PanelLoadError {
  return status === TimeoutStatus ? new MetricsTimeoutError(reason) : new PanelLoadError(reason);
}

function operationError(status: number, reason: string): PanelLoadError {
  return status === NotFoundStatus ? new NotFoundError(reason) : new PanelLoadError(reason);
}

async function call<Result>(
  signal: AbortSignal | undefined,
  send: () => Promise<{ data?: Result; error?: unknown; response: Response }>,
  errorOf = (_: number, reason: string) => new PanelLoadError(reason),
): Promise<Result | undefined> {
  let result: Awaited<ReturnType<typeof send>>;
  try {
    result = await send();
  } catch (fetchError) {
    if (signal?.aborted) throw fetchError;
    throw new PanelLoadError("Couldn't reach the hub.", { cause: fetchError });
  }
  // Not whether there's an error: a failure without a body has none.
  if (!result.response.ok) {
    const { status } = result.response;
    throw errorOf(status, failureReason(status, result.error));
  }

  return result.data;
}

/**
 * The real data sources: screens, API operations and metrics history through
 * the generated client. Capabilities aren't in the contract yet (they arrive
 * with m1/module-sdk), so those reject with a reason until then.
 */
export function createHubDataSources(client: Client<paths>): ScreenDataSources {
  return {
    async fetchScreen(id, signal) {
      const declaration = await call(signal, () =>
        client.GET("/api/v1/screens/{id}", { params: { path: { id } }, signal }),
      );
      // The contract's Screen is an opaque object (OpenAPI 3.0 can't express
      // the declaration schema); the hub serves only declarations it checked
      // against api/screen.schema.json, whose generated type this is.
      return declaration as unknown as Screen;
    },
    async fetchOperation(request, signal) {
      const path = readOperationPath(request.operation);
      if (path === undefined)
        throw new PanelLoadError(`The hub has no operation ${request.operation} to read from.`);

      // Parameters named in the path template go in the path; the rest in the query.
      const pathParameters: Record<string, string> = {};
      const queryParameters: Record<string, string> = {};
      for (const [name, value] of Object.entries(request.parameters)) {
        if (path.includes(`{${name}}`)) pathParameters[name] = value;
        else queryParameters[name] = value;
      }
      return call(
        signal,
        () =>
          (client.GET as UntypedGet)(path, {
            params: { path: pathParameters, query: queryParameters },
            signal,
          }),
        operationError,
      );
    },
    async fetchMetrics(query, signal) {
      // openapi-fetch doesn't encode the name of a filter, so one such as
      // "a]=1&points=1&label[b" would change the rest of the request.
      for (const name of Object.keys(query.labels)) {
        if (!LabelNamePattern.test(name))
          throw new PanelLoadError("This panel asks for a label name the hub can't have.");
      }

      // The hub answers one metric at a time. Points of different metrics
      // are at the same times, since the range and points are the same.
      const requests: Promise<components["schemas"]["MetricHistory"] | undefined>[] = [];
      for (const name of query.series) {
        requests.push(
          call(
            signal,
            () =>
              client.GET("/api/v1/machines/{id}/metrics", {
                params: {
                  path: { id: query.machineId },
                  query: {
                    name,
                    from: query.from,
                    to: query.to,
                    points: query.points,
                    label: query.labels,
                  },
                },
                signal,
              }),
            metricsError,
          ),
        );
      }
      const series: unknown[] = [];
      let pointIntervalMilliseconds = 0;
      for (const history of await Promise.all(requests)) {
        if (!Array.isArray(history?.series)) throw new PanelLoadError(UnreadableMetrics);
        for (const item of history.series) series.push(item);
        // The answers' intervals are the same, except where the history ages
        // into a coarser tier between two requests: the longest then calls
        // no data missing that isn't.
        pointIntervalMilliseconds = Math.max(
          pointIntervalMilliseconds,
          checkedPointInterval(history.pointIntervalMilliseconds),
        );
      }
      return { pointIntervalMilliseconds, series };
    },
    runCapability() {
      return Promise.reject(new PanelLoadError("The hub can't run module capabilities yet."));
    },
    async requestMachineUpdate(machineId) {
      await call(undefined, () =>
        client.POST("/api/v1/machines/{id}/update", { params: { path: { id: machineId } } }),
      );
    },
  };
}

/** The data sources the renderer uses unless a parent component provides others. */
export const hubDataSources = createHubDataSources(api);

/** The data sources: those provided under `screenDataSourcesKey`, or the hub's. Call it in a component's setup. */
export function useScreenDataSources(): ScreenDataSources {
  return inject(screenDataSourcesKey, hubDataSources);
}
