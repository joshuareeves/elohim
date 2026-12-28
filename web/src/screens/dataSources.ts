import type { Client } from "openapi-fetch";
import { inject, type InjectionKey } from "vue";

import { api } from "../api/client";
import type { components, operations, paths } from "../api/openapi.gen";
import type { Screen } from "../api/screen.gen";
import { CapabilityFailureTexts, ModuleRefusalTexts } from "../hosts/moduleTexts";
import { LabelNamePattern } from "../live/liveMessages";
import { isZoneId } from "../zones/zone";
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
 * What an operation was asked for doesn't exist, or not any more: the hub
 * answered 404. As with `MetricsTimeoutError`, nothing asks again by itself while
 * there's nothing to show.
 */
export class NotFoundError extends PanelLoadError {
  override name = "NotFoundError";
}

/**
 * The hub refused to store changes because some of their fields are wrong: 400,
 * with what's wrong with each in `fieldDetails`, by the JSON pointer to it.
 */
export class RefusedFieldsError extends PanelLoadError {
  override name = "RefusedFieldsError";

  constructor(
    message: string,
    readonly fieldDetails: ReadonlyMap<string, string>,
  ) {
    super(message);
  }
}

/** The hub refused to store changes because of something else that it stores: 409. */
export class ConflictError extends PanelLoadError {
  override name = "ConflictError";
}

/**
 * A capability's call that failed, though not for its input (that is a
 * `RefusedFieldsError`). `mayHaveRun` says that the module may have done some or
 * all of it all the same: the call failed at the module, its answer got lost,
 * came too late, or the connection broke off. Nothing runs it again by itself.
 */
export class CapabilityRunError extends PanelLoadError {
  override name = "CapabilityRunError";

  constructor(
    message: string,
    readonly mayHaveRun: boolean,
    options?: ErrorOptions,
  ) {
    super(message, options);
  }
}

/** What a capability answered: its result, and how long the call took from the hub to the agent and back. */
export interface CapabilityAnswer {
  /** The module's own JSON: text only. */
  result: unknown;
  durationMilliseconds: number;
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

/** Why the hub couldn't make an install bundle (the API's `BundleProblem`), as far as the page reads it. */
export interface BundleProblem {
  /** One of the API's codes, or one of a newer hub. */
  code: string;
  /** The settings without a value, by their names in the API; only with `settingMissing`. */
  missingSettings: string[];
  /** Why the hub has no verified release, if that's the problem and the hub knows. */
  releaseReason?: string;
  /** The hub's own sentence. */
  detail?: string;
}

/**
 * What the page keeps of a new enrollment token: the install bundle, which
 * holds the token, or why there is none, and when the token expires. The token
 * and the pin that come beside it are dropped as the answer arrives: the
 * bundle is the one way to install.
 */
export type IssuedBundle = {
  machineId: string;
  /** Unix milliseconds. */
  tokenExpiresAt: number;
} & ({ bundle: string; bundleProblem?: never } | { bundle?: never; bundleProblem: BundleProblem });

/** What a machine is registered with (the API's `MachineRegistration`). */
export type MachineRegistration = components["schemas"]["MachineRegistration"];

/** What a zone is made with (the API's `ZoneCreation`). */
export type ZoneCreation = components["schemas"]["ZoneCreation"];

/** A platform that an agent is installed on, which decides the form of its bundle. */
export type Platform = components["schemas"]["Platform"];

/**
 * What `saveMachineModule` changes of a module on a machine (the API's
 * `MachineModuleChange`): what it leaves out stays as it's stored, and an empty
 * one retries an enabled module.
 */
export type ModuleChange = components["schemas"]["MachineModuleChange"];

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
  /**
   * A screen's declaration, as the hub serves it (already checked against the
   * schema). The host screen for a machine (`machineId`) has the panels of the
   * modules enabled on it too.
   */
  fetchScreen(id: string, signal: AbortSignal, machineId?: string): Promise<Screen>;
  fetchOperation(request: OperationRequest, signal: AbortSignal): Promise<unknown>;
  /** A MetricsHistory as it arrives: untrusted until `checkedMetricsHistory` has read it. */
  fetchMetrics(query: MetricsQuery, signal: AbortSignal): Promise<unknown>;
  /**
   * Runs a capability once, never again by itself. Rejects with a
   * `RefusedFieldsError` for an input that the hub refuses at its fields, a
   * `NotFoundError` for a machine that the hub doesn't know, and a
   * `CapabilityRunError` for anything else.
   */
  runCapability(request: CapabilityRequest): Promise<CapabilityAnswer>;
  /**
   * Asks the hub to update a machine's agent. That it resolves says only that
   * the hub took the request: what becomes of it shows in the machine.
   */
  requestMachineUpdate(machineId: string): Promise<void>;
  /**
   * Stores changes through an operation that writes, and returns its answer:
   * what's stored then. Rejects with a `RefusedFieldsError` or `ConflictError`
   * if the hub says that it's the changes it won't have. For what a screen
   * shows, call it through `useOperationSave`.
   */
  saveOperation(request: OperationRequest, changes: Record<string, unknown>): Promise<unknown>;
  /**
   * Enables, disables, configures or retries a module on a machine, and returns
   * the module as the hub has it then (a `MachineModule`, unchecked). Rejects with
   * a `RefusedFieldsError` for settings that the hub refuses at their fields,
   * whose pointers begin with /config; a `ConflictError` whose message says in
   * words why the hub won't now (409, such as a host that isn't up); and a
   * `NotFoundError` for a machine that the hub doesn't know.
   */
  saveMachineModule(machineId: string, moduleId: string, change: ModuleChange): Promise<unknown>;
  /**
   * Registers a machine, and gives its first token's bundle. Rejects like
   * `saveOperation` when it's the registration that the hub won't have.
   */
  registerMachine(registration: MachineRegistration): Promise<IssuedBundle>;
  /** Gives a machine a new token, for an agent on `platform`, which replaces the one before. */
  issueMachineToken(machineId: string, platform: Platform): Promise<IssuedBundle>;
  /**
   * Makes a zone, and gives its ID. Rejects like `saveOperation` when it's the
   * zone that the hub won't have.
   */
  createZone(creation: ZoneCreation): Promise<string>;
  /** Deletes a zone; rejects with a `NotFoundError` if the hub has none with the ID. */
  deleteZone(zoneId: string): Promise<void>;
  /**
   * Has the hub begin a backup, which goes on after this resolves: what becomes of it
   * shows in `getBackups`. Rejects with a `ConflictError` whose message is the hub's own
   * sentence if it won't now, such as while another one runs.
   */
  createBackup(): Promise<void>;
  /**
   * Deletes the data that the last restore replaced, for good. Rejects as `createBackup`
   * does, and with a `NotFoundError` if there is none any more. Restoring takes a code of
   * the user's, so it's the session's (`Session.startRestore`).
   */
  deleteReplacedData(): Promise<void>;
  /**
   * Dismisses the notice about the restore with this ID, for everybody. Rejects with a
   * `NotFoundError` if the hub's last restore is another one, whose notice stays.
   */
  dismissRestoreNotice(restoreId: string): Promise<void>;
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
// is another operation fails the type check. Two are left out on purpose: no
// declaration may put an authenticator's secret on a screen.
type ReadPath<Operation extends keyof operations> = {
  [Path in keyof paths]: paths[Path] extends { get: operations[Operation] } ? Path : never;
}[keyof paths];
type ReadOperation = Exclude<
  {
    [Operation in keyof operations]: ReadPath<Operation> extends never ? never : Operation;
  }[keyof operations],
  "getAuthenticatorSetup" | "getSignInSetup"
>;

const ReadOperationPaths: { [Operation in ReadOperation]: ReadPath<Operation> } = {
  getVersion: "/api/v1/version",
  getSetup: "/api/v1/setup",
  getSignedInUser: "/api/v1/session",
  getSignInStep: "/api/v1/session/step",
  getSecondFactor: "/api/v1/account/second-factor",
  getScreen: "/api/v1/screens/{id}",
  listMachines: "/api/v1/machines",
  getMachine: "/api/v1/machines/{id}",
  getMachineMetrics: "/api/v1/machines/{id}/metrics",
  listMachineModules: "/api/v1/machines/{id}/modules",
  listModuleEvents: "/api/v1/machines/{id}/events",
  getModule: "/api/v1/modules/{module}",
  getLatestMetrics: "/api/v1/metrics/latest",
  getMeterThresholds: "/api/v1/metrics/thresholds",
  getOverview: "/api/v1/overview",
  listZones: "/api/v1/zones",
  getZone: "/api/v1/zones/{id}",
  getSettings: "/api/v1/settings",
  getRelease: "/api/v1/release",
  getBackups: "/api/v1/backups",
  getRestoreNotice: "/api/v1/restore-notice",
};

/** The path a binding's operation reads from, or undefined for an operation that isn't a GET in the contract. */
export function readOperationPath(operation: string): string | undefined {
  return Object.hasOwn(ReadOperationPaths, operation)
    ? ReadOperationPaths[operation as ReadOperation]
    : undefined;
}

// The same for the PATCH operations, which change what the hub stores. The
// type wants every PATCH of the contract listed, so changeZone is here before
// anything saves with it (the Zones screens will).
type ChangePath<Operation extends keyof operations> = {
  [Path in keyof paths]: paths[Path] extends { patch: operations[Operation] } ? Path : never;
}[keyof paths];
/** A PATCH operation of the API: one that changes what the hub stores of something. */
export type ChangeOperation = {
  [Operation in keyof operations]: ChangePath<Operation> extends never ? never : Operation;
}[keyof operations];

const ChangeOperationPaths: { [Operation in ChangeOperation]: ChangePath<Operation> } = {
  changeMachine: "/api/v1/machines/{id}",
  changeZone: "/api/v1/zones/{id}",
  updateSettings: "/api/v1/settings",
};

/** The path an operation changes what the hub stores at, or undefined for one that isn't a PATCH in the contract. */
function changeOperationPath(operation: string): string | undefined {
  return Object.hasOwn(ChangeOperationPaths, operation)
    ? ChangeOperationPaths[operation as ChangeOperation]
    : undefined;
}

type Problem = components["schemas"]["Problem"];

/** Whether a failure's body is the hub's: a proxy in between answers with something else. */
export function isProblem(body: unknown): body is Problem {
  return (
    typeof body === "object" &&
    body !== null &&
    typeof (body as Problem).title === "string" &&
    typeof (body as Problem).status === "number"
  );
}

/** The hub's own words about a failed call, if its answer has any. */
export function detailOf(body: unknown): string | undefined {
  if (!isProblem(body) || typeof body.detail !== "string") return undefined;
  return body.detail === "" ? undefined : body.detail;
}

const UnauthorizedStatus = 401;

/**
 * The reason an API call failed, as a sentence for a panel's error state. A 401
 * only gets as far as a panel while the user is signed in (`createSession`), so
 * it's never "nobody is signed in".
 */
export function failureReason(status: number, body: unknown): string {
  if (status === UnauthorizedStatus)
    return "Your session changed while this was sent, so the hub didn't take it. Try again.";
  if (!isProblem(body)) return `The hub answered with status ${String(status)}.`;
  const detail = detailOf(body);
  const reason = `The hub answered ${String(status)} ${body.title}${detail === undefined ? "" : `: ${detail}`}`;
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

type UntypedPatch = (
  path: string,
  options: {
    params: { path: Record<string, string>; query: Record<string, string> };
    body: Record<string, unknown>;
  },
) => Promise<{ data?: unknown; error?: unknown; response: Response }>;

/** An operation's parameters as its call takes them: those that its path names go in the path, the rest in the query. */
function parametersByPlace(path: string, parameters: Record<string, string>) {
  const places: Record<"path" | "query", Record<string, string>> = { path: {}, query: {} };
  for (const [name, value] of Object.entries(parameters))
    places[path.includes(`{${name}}`) ? "path" : "query"][name] = value;

  return places;
}

// The status of a metrics query that took too long (api/openapi.yaml).
const TimeoutStatus = 503;
const NotFoundStatus = 404;
const InvalidFieldsStatus = 400;
const ConflictStatus = 409;

function metricsError(status: number, reason: string): PanelLoadError {
  return status === TimeoutStatus ? new MetricsTimeoutError(reason) : new PanelLoadError(reason);
}

function operationError(status: number, reason: string): PanelLoadError {
  return status === NotFoundStatus ? new NotFoundError(reason) : new PanelLoadError(reason);
}

/** What the hub says is wrong with each field of a request, by the JSON pointer to it. */
export function fieldDetailsOf(body: unknown): Map<string, string> {
  const details = new Map<string, string>();
  const entries = isRecord(body) && Array.isArray(body.errors) ? (body.errors as unknown[]) : [];
  for (const entry of entries) {
    if (isRecord(entry) && typeof entry.pointer === "string" && typeof entry.detail === "string")
      details.set(entry.pointer, entry.detail);
  }
  return details;
}

/** Why the hub wouldn't back up or delete: a 409 in its own words, which say all there is to say. */
function backupError(status: number, reason: string, body: unknown): PanelLoadError {
  const detail = detailOf(body);
  return status === ConflictStatus && detail !== undefined
    ? new ConflictError(detail)
    : operationError(status, reason);
}

function saveError(status: number, reason: string, body: unknown): PanelLoadError {
  if (status === ConflictStatus) return new ConflictError(reason);
  const fieldDetails = fieldDetailsOf(body);
  return status === InvalidFieldsStatus && fieldDetails.size > 0
    ? new RefusedFieldsError(reason, fieldDetails)
    : new PanelLoadError(reason);
}

async function call<Result>(
  signal: AbortSignal | undefined,
  send: () => Promise<{ data?: Result; error?: unknown; response: Response }>,
  errorOf: (status: number, reason: string, body: unknown) => PanelLoadError = (_, reason) =>
    new PanelLoadError(reason),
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
    throw errorOf(status, failureReason(status, result.error), result.error);
  }

  return result.data;
}

// What a call of a capability says when the hub's answer can't be had or read.
const LostCapabilityAnswer = "The hub couldn't be reached, or its answer got lost.";
const UnreadableCapabilityAnswer = "The hub answered in a shape the UI can't read.";
const TooManyCallsStatus = 429;
const TooManyCallsText = "4 other calls wait for this host. Try again in a moment.";
const ModuleConflictStatus = 409;
const FailedCallStatus = 502;
const CallTimeoutStatus = 504;

function isCode<TCode extends string>(table: Record<TCode, unknown>, code: unknown): code is TCode {
  return typeof code === "string" && Object.hasOwn(table, code);
}

/**
 * Why the hub didn't run a capability, or what became of a call that failed, in
 * words: the API's codes by the UI's own tables, never a module's text.
 */
function capabilityError(status: number, body: unknown): PanelLoadError {
  const code = isRecord(body) ? body.code : undefined;
  if (status === InvalidFieldsStatus) {
    const fieldDetails = fieldDetailsOf(body);
    if (fieldDetails.size > 0)
      return new RefusedFieldsError(failureReason(status, body), fieldDetails);
  }
  if (status === ModuleConflictStatus && isCode(ModuleRefusalTexts, code))
    return new CapabilityRunError(ModuleRefusalTexts[code], false);
  if (status === FailedCallStatus && isCode(CapabilityFailureTexts, code)) {
    const { text, mayHaveRun } = CapabilityFailureTexts[code];
    return new CapabilityRunError(text, mayHaveRun);
  }
  if (status === CallTimeoutStatus)
    return new CapabilityRunError("The host's agent didn't answer within 30 seconds.", true);
  if (status === TooManyCallsStatus) return new CapabilityRunError(TooManyCallsText, false);
  if (status === NotFoundStatus) return new NotFoundError(failureReason(status, body));
  // A failure of the hub's own, such as one to audit the call, can come after it.
  return new CapabilityRunError(failureReason(status, body), status >= 500);
}

/** Why the hub didn't change a module: a 409's code in words from the UI's table, else as `saveError` says. */
function moduleSaveError(status: number, reason: string, body: unknown): PanelLoadError {
  const code = isRecord(body) ? body.code : undefined;
  if (status === ModuleConflictStatus && isCode(ModuleRefusalTexts, code))
    return new ConflictError(ModuleRefusalTexts[code]);
  if (status === NotFoundStatus) return new NotFoundError(reason);
  return saveError(status, reason, body);
}

/** Reads what the hub answered to a capability's call, before anything shows it. */
function checkedCapabilityAnswer(answer: unknown): CapabilityAnswer {
  const duration = isRecord(answer) ? answer.durationMilliseconds : undefined;
  if (
    !isRecord(answer) ||
    !Object.hasOwn(answer, "result") ||
    typeof duration !== "number" ||
    !Number.isSafeInteger(duration) ||
    duration < 0
  )
    throw new CapabilityRunError(UnreadableCapabilityAnswer, true);
  return { result: answer.result, durationMilliseconds: duration };
}

/** The real data sources: screens, API operations, metrics history and capabilities, through the generated client. */
export function createHubDataSources(client: Client<paths>): ScreenDataSources {
  return {
    async fetchScreen(id, signal, machineId) {
      const query = machineId === undefined ? {} : { machine: machineId };
      const declaration = await call(signal, () =>
        client.GET("/api/v1/screens/{id}", { params: { path: { id }, query }, signal }),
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

      return call(
        signal,
        () =>
          (client.GET as UntypedGet)(path, {
            params: parametersByPlace(path, request.parameters),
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
    async runCapability({ module, capability, machineId, input }) {
      let answered: Awaited<ReturnType<typeof client.POST>>;
      try {
        answered = await client.POST("/api/v1/machines/{id}/modules/{module}/capabilities/{name}", {
          params: { path: { id: machineId, module, name: capability } },
          body: input,
        });
      } catch (fetchError) {
        throw new CapabilityRunError(LostCapabilityAnswer, true, { cause: fetchError });
      }
      if (!answered.response.ok) throw capabilityError(answered.response.status, answered.error);
      return checkedCapabilityAnswer(answered.data);
    },
    async requestMachineUpdate(machineId) {
      await call(undefined, () =>
        client.POST("/api/v1/machines/{id}/update", { params: { path: { id: machineId } } }),
      );
    },
    async saveOperation(request, changes) {
      const path = changeOperationPath(request.operation);
      if (path === undefined)
        throw new PanelLoadError(`The hub has no operation ${request.operation} to save with.`);

      return call(
        undefined,
        () =>
          (client.PATCH as UntypedPatch)(path, {
            params: parametersByPlace(path, request.parameters),
            body: changes,
          }),
        saveError,
      );
    },
    async saveMachineModule(machineId, moduleId, change) {
      return call(
        undefined,
        () =>
          client.PUT("/api/v1/machines/{id}/modules/{module}", {
            params: { path: { id: machineId, module: moduleId } },
            body: change,
          }),
        moduleSaveError,
      );
    },
    async registerMachine(registration) {
      const answer = await call(
        undefined,
        () => client.POST("/api/v1/machines", { body: registration }),
        saveError,
      );
      return checkedIssuedBundle(answer);
    },
    async issueMachineToken(machineId, platform) {
      const answer = await call(undefined, () =>
        client.POST("/api/v1/machines/{id}/token", {
          params: { path: { id: machineId } },
          body: { platform },
        }),
      );
      return checkedIssuedBundle(answer);
    },
    async createZone(creation) {
      const answer = await call(
        undefined,
        () => client.POST("/api/v1/zones", { body: creation }),
        saveError,
      );
      return checkedZoneId(answer);
    },
    async deleteZone(zoneId) {
      await call(
        undefined,
        () => client.DELETE("/api/v1/zones/{id}", { params: { path: { id: zoneId } } }),
        operationError,
      );
    },
    async createBackup() {
      await call(undefined, () => client.POST("/api/v1/backups"), backupError);
    },
    async deleteReplacedData() {
      await call(undefined, () => client.DELETE("/api/v1/backups/replaced-data"), backupError);
    },
    async dismissRestoreNotice(restoreId) {
      await call(
        undefined,
        () => client.DELETE("/api/v1/restore-notice/{id}", { params: { path: { id: restoreId } } }),
        operationError,
      );
    },
  };
}

/** The ID in the hub's answer with a new zone, which the page then goes to. */
function checkedZoneId(answer: unknown): string {
  if (!isRecord(answer) || typeof answer.id !== "string" || !isZoneId(answer.id))
    throw new PanelLoadError("The hub sent the new zone in a shape the UI can't read.");
  return answer.id;
}

const UnreadableCredentials = "The hub sent a new token in a shape the UI can't read.";

// The machine's ID goes into the page's address.
const MachineIdPattern = /^[a-z2-7]{26}$/;

function checkedBundleProblem(value: unknown): BundleProblem {
  if (!isRecord(value) || typeof value.code !== "string")
    throw new PanelLoadError(UnreadableCredentials);
  const missingSettings: string[] = [];
  for (const name of Array.isArray(value.missingSettings)
    ? (value.missingSettings as unknown[])
    : [])
    if (typeof name === "string") missingSettings.push(name);
  return {
    code: value.code,
    missingSettings,
    releaseReason: typeof value.releaseReason === "string" ? value.releaseReason : undefined,
    detail: typeof value.detail === "string" ? value.detail : undefined,
  };
}

/**
 * Reads the hub's answer with a new token (`EnrollmentCredentials`) as what
 * the page keeps of it. The token and the pin aren't copied, and nothing of the
 * answer is in the error for one that can't be read.
 */
export function checkedIssuedBundle(answer: unknown): IssuedBundle {
  if (
    !isRecord(answer) ||
    typeof answer.machineId !== "string" ||
    !MachineIdPattern.test(answer.machineId) ||
    typeof answer.tokenExpiresAt !== "number" ||
    !Number.isFinite(answer.tokenExpiresAt)
  )
    throw new PanelLoadError(UnreadableCredentials);
  const token = { machineId: answer.machineId, tokenExpiresAt: answer.tokenExpiresAt };
  return typeof answer.bundle === "string"
    ? { ...token, bundle: answer.bundle }
    : { ...token, bundleProblem: checkedBundleProblem(answer.bundleProblem) };
}

/** The data sources the renderer uses unless a parent component provides others. */
export const hubDataSources = createHubDataSources(api);

/** The data sources: those provided under `screenDataSourcesKey`, or the hub's. Call it in a component's setup. */
export function useScreenDataSources(): ScreenDataSources {
  return inject(screenDataSourcesKey, hubDataSources);
}
