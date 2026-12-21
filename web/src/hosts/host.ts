import type { components } from "../api/openapi.gen";
import { type HealthState, type ProblemState, StateWords } from "../components/shared/healthState";
import type { IconName } from "../components/shared/IconGlyph.vue";
import { resolvePointer } from "../screens/pointer";
import {
  asFiniteNumber,
  asHealthState,
  asMoment,
  asProblemState,
  asText,
  formatValue,
} from "../screens/values";

type Schemas = components["schemas"];

/** What a host's agent is installed on, or unknown where the hub doesn't know. */
export type HostPlatform = Schemas["Platform"] | "unknown";

/** Each platform by its name, in the order a filter lists them. */
export const PlatformNames: Record<HostPlatform, string> = {
  docker: "Docker",
  linux: "Linux",
  windows: "Windows",
  unknown: "Unknown",
};

/** A kind of machine: its icon, and its name for who can't see that. */
export interface HostKind {
  icon: IconName;
  name?: string;
}

const Kinds: Record<Schemas["MachineIcon"], HostKind> = {
  raspberryPi: { icon: "raspberry-pi", name: "Raspberry Pi" },
  linuxServer: { icon: "linux-server", name: "Linux server" },
  windows: { icon: "windows", name: "Windows" },
  nas: { icon: "nas", name: "NAS" },
};
const UnknownKind: HostKind = { icon: "host" };

/** What an informational host is doing, by the condition its health comes from. */
const InformationalWords: Partial<Record<Schemas["MachineConditionCode"], string>> = {
  waitingForAgent: "Waiting for agent",
  enrolled: "Enrolled",
  updating: "Updating",
};

/** A current value of a host: a ratio or a temperature, and the disk or sensor it's from. */
export interface HostMeter {
  value: number;
  state: ProblemState | "healthy";
  /** Agent data: text only, and up to 256 characters long. */
  name?: string;
}

/** An update of a host's agent that is there to be started, or goes on. */
export type HostUpdate = { state: "available" } | { state: "updating"; targetVersion?: string };

/** The zone that a host is in, by what the hub gave with the host. */
export interface HostZone {
  id: string;
  name: string;
  exposed: boolean;
}

/**
 * A host as the screens show it: everything of the API's machine that has
 * words, an icon or a state of its own in the UI. What isn't known, or isn't
 * current, is absent.
 */
export interface Host {
  id?: string;
  name: string;
  /** The host's page; absent if its ID can't be in an address. */
  link?: string;
  address: string;
  platform: HostPlatform;
  kind: HostKind;
  state: HealthState;
  /** The state in words: the condition's own for an informational host. */
  stateWord: string;
  /** The state of each problem it has, in the hub's order: several can have the same. */
  problemStates: ProblemState[];
  /** The condition its health comes from, in the hub's words. */
  reason?: string;
  /** Model, CPU, cores and memory, as far as they're known. */
  hardware?: string;
  os?: string;
  agentVersion?: string;
  cpu?: HostMeter;
  memory?: HostMeter;
  /** The fullest disk. */
  disk?: HostMeter;
  /** The sensor in the worst state, or the hottest: in °C. */
  temperature?: HostMeter;
  update?: HostUpdate;
  uptimeSeconds?: number;
  /** When the agent last answered, in Unix milliseconds; absent before the first time. */
  lastSeenAt?: number;
  /** Whether the hub couldn't read its metrics, so that missing values say nothing. */
  isMetricsUnavailable: boolean;
  /** Absent for a host in none. */
  zone?: HostZone;
}

// A table's entry for a value from the API, which can be anything: only the
// table's own keys count.
function entryOf<TValue>(table: Record<string, TValue>, key: unknown): TValue | undefined {
  return typeof key === "string" && Object.hasOwn(table, key) ? table[key] : undefined;
}

/**
 * Reads the API's meter that `pointer` leads to in an answer, with its state.
 * One that can't be read, its state included, is no value: never a healthy one.
 */
export function meterAt(answer: unknown, pointer: string): HostMeter | undefined {
  const value = asFiniteNumber(resolvePointer(answer, `${pointer}/value`));
  const reportedState = resolvePointer(answer, `${pointer}/state`);
  const state = reportedState === "healthy" ? reportedState : asProblemState(reportedState);
  if (value === undefined || state === undefined) return undefined;
  return { value, state, name: asText(resolvePointer(answer, `${pointer}/name`)) };
}

/** A value that stays in one piece where its line wraps (style guide §2). */
export function unbroken(text: string): string {
  return text.replaceAll(" ", "\u00a0");
}

/**
 * Reads the reason of the API's condition that `pointer` leads to, with the
 * temperature at its end ("96 °C") in one piece.
 */
export function reasonAt(answer: unknown, pointer: string): string | undefined {
  return asText(resolvePointer(answer, `${pointer}/reason`))?.replace(/ °C$/, "\u00a0°C");
}

function hardwareOf(machine: unknown): string | undefined {
  const parts: string[] = [];
  for (const pointer of ["/agent/hardwareModel", "/agent/cpuModel"]) {
    const part = asText(resolvePointer(machine, pointer));
    if (part !== undefined) parts.push(part);
  }
  const cores = asFiniteNumber(resolvePointer(machine, "/agent/cpuCoreCount"));
  if (cores !== undefined) parts.push(unbroken(cores === 1 ? "1 core" : `${String(cores)} cores`));
  const memory = asFiniteNumber(resolvePointer(machine, "/totalMemoryBytes"));
  if (memory !== undefined) parts.push(unbroken(formatValue(memory, "bytes")));
  return parts.length === 0 ? undefined : parts.join(" · ");
}

// The distribution and its version ("Debian 13"), or the system's own name
// where there's no distribution ("Windows 10.0.26100").
function osOf(machine: unknown): string | undefined {
  const name =
    asText(resolvePointer(machine, "/agent/osId")) ?? asText(resolvePointer(machine, "/agent/os"));
  if (name === undefined) return undefined;
  const capitalized = `${name.slice(0, 1).toUpperCase()}${name.slice(1)}`;
  const version = asText(resolvePointer(machine, "/agent/osVersion"));
  return version === undefined ? capitalized : `${capitalized} ${version}`;
}

function conditionsOf(machine: unknown): unknown[] {
  const conditions = resolvePointer(machine, "/conditions");
  return Array.isArray(conditions) ? (conditions as unknown[]) : [];
}

/** The condition with this code that one of the API's machines has, unread; undefined without one. */
export function conditionOf(machine: unknown, code: Schemas["MachineConditionCode"]): unknown {
  for (const condition of conditionsOf(machine))
    if (resolvePointer(condition, "/code") === code) return condition;

  return undefined;
}

// An informational condition is no problem, and one of a severity this page
// doesn't know says nothing here: `healthOf` has the words for that.
function problemStatesOf(machine: unknown): ProblemState[] {
  const states: ProblemState[] = [];
  for (const condition of conditionsOf(machine)) {
    const state = asProblemState(resolvePointer(condition, "/severity"));
    if (state !== undefined) states.push(state);
  }
  return states;
}

// Whether one goes on is the condition's to say: until the hub has verified
// its release, such as right after a restart, the machine has no update field.
function updateOf(machine: unknown): HostUpdate | undefined {
  const updateState = resolvePointer(machine, "/update/state");
  if (updateState === "available") return { state: "available" };
  if (updateState !== "updating" && conditionOf(machine, "updating") === undefined)
    return undefined;
  return {
    state: "updating",
    targetVersion:
      updateState === "updating"
        ? asText(resolvePointer(machine, "/update/targetVersion"))
        : undefined,
  };
}

// A state this page doesn't know comes from a hub that is newer than the
// page. It's Elohim's view that is impaired, so it's a warning (style guide
// §2), and never healthy.
const UnknownState = {
  state: "warning",
  stateWord: "Unknown state",
  reason: "This page doesn't know the state that the hub reports. Reload the page.",
} as const;

function healthOf(machine: unknown): Pick<Host, "state" | "stateWord" | "reason"> {
  const state = asHealthState(resolvePointer(machine, "/health"));
  // No host is deliberately off before hosts can be paused (M3).
  if (state === undefined || state === "off") return UnknownState;
  const ownWord =
    state === "informational"
      ? entryOf(InformationalWords, resolvePointer(machine, "/healthCause/code"))
      : undefined;
  return {
    state,
    stateWord: ownWord ?? StateWords[state],
    reason: reasonAt(machine, "/healthCause"),
  };
}

// Encoding leaves these as they are, and a router reads them as "this
// segment" and "the one above".
const PathSegmentsThatMove = new Set([".", ".."]);

/**
 * The page of the host with this ID, percent-encoded so that an ID from the
 * API can't add path segments or a query. Undefined without an ID or with one
 * that would lead elsewhere: the host then shows without a link rather than
 * with a broken one.
 */
function hostPath(id: string | undefined): string | undefined {
  if (id === undefined || id === "" || PathSegmentsThatMove.has(id)) return undefined;
  return `/hosts/${encodeURIComponent(id)}`;
}

/**
 * Reads which host one of the API's machines is, or a reference to one: its
 * ID, name and page. For everything about a machine call `readHost`.
 */
export function hostIdentity(machine: unknown): Pick<Host, "id" | "name" | "link"> {
  const id = asText(resolvePointer(machine, "/id"));
  return {
    id,
    name: asText(resolvePointer(machine, "/displayName")) ?? "Unnamed",
    link: hostPath(id),
  };
}

/** The zone a machine is in; undefined for none, or one without an ID and a name. */
function zoneOf(machine: unknown): HostZone | undefined {
  const id = resolvePointer(machine, "/zoneId");
  const name = resolvePointer(machine, "/zone/name");
  if (typeof id !== "string" || id === "" || typeof name !== "string") return undefined;
  return { id, name, exposed: resolvePointer(machine, "/zone/exposed") === true };
}

/**
 * Reads one of the API's machines (listMachines, getMachine) as a host. Every
 * field is checked on the way, since much of a machine is agent data: one
 * of the wrong type reads as absent, and a health the page doesn't know as a
 * warning that says so.
 */
export function readHost(machine: unknown): Host {
  const platform = resolvePointer(machine, "/platform");
  return {
    ...hostIdentity(machine),
    address: asText(resolvePointer(machine, "/address")) ?? "",
    platform:
      typeof platform === "string" && Object.hasOwn(PlatformNames, platform)
        ? (platform as HostPlatform)
        : "unknown",
    kind: entryOf(Kinds, resolvePointer(machine, "/icon")) ?? UnknownKind,
    ...healthOf(machine),
    problemStates: problemStatesOf(machine),
    hardware: hardwareOf(machine),
    os: osOf(machine),
    agentVersion: asText(resolvePointer(machine, "/agent/version")),
    cpu: meterAt(machine, "/meters/cpu"),
    memory: meterAt(machine, "/meters/memory"),
    disk: meterAt(machine, "/meters/disk"),
    temperature: meterAt(machine, "/meters/temperature"),
    update: updateOf(machine),
    uptimeSeconds: asFiniteNumber(resolvePointer(machine, "/uptimeSeconds")),
    lastSeenAt: asMoment(resolvePointer(machine, "/lastSeenAt")),
    isMetricsUnavailable: resolvePointer(machine, "/metricsUnavailable") === true,
    zone: zoneOf(machine),
  };
}

/** What an update's chip says: "Update available", or which version it goes to. */
export function updateText(update: HostUpdate): string {
  if (update.state === "available") return "Update available";
  return update.targetVersion === undefined ? "Updating" : `Updating to ${update.targetVersion}`;
}
