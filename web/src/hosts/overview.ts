import type { HealthState, ProblemState } from "../components/shared/healthState";
import { asIdentityColor, type IdentityColor } from "../components/shared/identity";
import { resolvePointer } from "../screens/pointer";
import { asFiniteNumber, asProblemState, asText } from "../screens/values";
import { type Host, hostIdentity, type HostMeter, meterAt, reasonAt } from "./host";
import { HostStates } from "./hostRows";

/** A host where something else points at it: what its chip shows. */
export interface HostReference extends Pick<Host, "name" | "link"> {
  color?: IdentityColor;
}

/** Something about a host that needs attention. */
export interface HostProblem {
  /** Unique among the problems, and the same after a refetch. */
  key: string;
  severity: ProblemState;
  /** In the hub's words, with the name of a disk or sensor in some: text only. */
  reason: string;
  host: HostReference;
}

/** The highest value of its kind among all hosts. */
export interface HotSpot {
  host: HostReference;
  meter: HostMeter;
}

/** Why there is no hot spot: no host has a current value, or there may be one that couldn't be read. */
export type MissingSpot = "noData" | "unreadable";

type HotSpotKind = "cpu" | "disk" | "temperature";

/** The fleet summed up, as the Overview shows it. */
export interface Overview {
  hostCount: number;
  /** The hosts in each state, worst first, also those that no host is in. */
  counts: { state: HealthState; count: number }[];
  /** Worst first, as the hub orders them. */
  problems: HostProblem[];
  hotSpots: Record<HotSpotKind, HotSpot | MissingSpot>;
  /** Whether the hub couldn't read its metrics, so that what's missing says nothing. */
  isMetricsUnavailable: boolean;
}

function referenceAt(answer: unknown, pointer: string): HostReference {
  const machine = resolvePointer(answer, pointer);
  const { name, link } = hostIdentity(machine);
  return { name, link, color: asIdentityColor(resolvePointer(machine, "/chipColor")) };
}

function readProblems(entries: unknown[]): HostProblem[] {
  const problems: HostProblem[] = [];
  // A host can have the same condition several times, one for each full disk.
  const occurrences = new Map<string, number>();
  for (const entry of entries) {
    const machineId = asText(resolvePointer(entry, "/machine/id")) ?? "";
    const code = asText(resolvePointer(entry, "/condition/code")) ?? "";
    const reason = reasonAt(entry, "/condition");
    const hostAndCode = JSON.stringify([machineId, code]);
    const occurrence = occurrences.get(hostAndCode) ?? 0;
    occurrences.set(hostAndCode, occurrence + 1);
    problems.push({
      key: `${hostAndCode}/${String(occurrence)}`,
      // The hub lists only problems: one whose severity the page doesn't know is never left out.
      severity: asProblemState(resolvePointer(entry, "/condition/severity")) ?? "warning",
      reason: reason ?? "This page can't read the reason that the hub gives.",
      host: referenceAt(entry, "/machine"),
    });
  }
  return problems;
}

function readHotSpot(
  answer: unknown,
  kind: HotSpotKind,
  isMetricsUnavailable: boolean,
): HotSpot | MissingSpot {
  const spot = resolvePointer(answer, `/hotSpots/${kind}`);
  if (spot === undefined) return isMetricsUnavailable ? "unreadable" : "noData";
  const meter = meterAt(spot, "/meter");
  return meter === undefined ? "unreadable" : { host: referenceAt(spot, "/machine"), meter };
}

/**
 * Reads the API's overview (getOverview). Undefined if it has no list of
 * problems or lacks a count, since showing the rest would look like a calm
 * fleet; anything less is read field by field, as `readHost` does.
 */
export function readOverview(answer: unknown): Overview | undefined {
  const hostCount = asFiniteNumber(resolvePointer(answer, "/counts/total"));
  const entries = resolvePointer(answer, "/needsAttention");
  if (hostCount === undefined || !Array.isArray(entries)) return undefined;

  const counts: Overview["counts"] = [];
  for (const state of HostStates) {
    const count = asFiniteNumber(resolvePointer(answer, `/counts/${state}`));
    if (count === undefined) return undefined;
    counts.push({ state, count });
  }

  const isMetricsUnavailable = resolvePointer(answer, "/metricsUnavailable") === true;
  return {
    hostCount,
    counts,
    problems: readProblems(entries as unknown[]),
    hotSpots: {
      cpu: readHotSpot(answer, "cpu", isMetricsUnavailable),
      disk: readHotSpot(answer, "disk", isMetricsUnavailable),
      temperature: readHotSpot(answer, "temperature", isMetricsUnavailable),
    },
    isMetricsUnavailable,
  };
}
