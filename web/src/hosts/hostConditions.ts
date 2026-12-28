import type { components } from "../api/openapi.gen";
import type { ProblemState } from "../components/shared/healthState";
import { resolvePointer } from "../screens/pointer";
import { asHealthState, asMoment, asProblemState, asText, formatMoment } from "../screens/values";
import { hasFailedUpdate } from "./agentUpdate";
import type { Host } from "./host";
import { updateFailureText } from "./updateFailures";

type ConditionCode = components["schemas"]["MachineConditionCode"];

/**
 * Where the host's page shows a condition:
 * - `banner`: what is about the connection;
 * - `enrollment`: what is about the token, which the enrollment banner says in
 *   its own words, with the bundle and Issue new token (`enrollmentBannerOf`);
 * - `besideState`: a meter, which the page's values and charts show too. Its
 *   reason stands in the header, and only if the host's state comes from it;
 * - `header`: what the header says in words of its own.
 */
const ConditionPlaces: Record<ConditionCode, "banner" | "enrollment" | "besideState" | "header"> = {
  down: "banner",
  certificateRejected: "banner",
  certificateNewerThanRestore: "banner",
  certificateOfOtherMachine: "banner",
  tokenExpired: "enrollment",
  tokenRejected: "enrollment",
  incompatible: "banner",
  certificateExpired: "banner",
  noMetrics: "banner",
  clockSkewed: "banner",
  metricsDropped: "banner",
  updateFailed: "banner",
  memoryHigh: "besideState",
  diskHigh: "besideState",
  temperatureHigh: "besideState",
  moreMetersHigh: "besideState",
  waitingForAgent: "enrollment",
  enrolled: "header",
  updating: "header",
  updateAvailable: "header",
};

// What a newer hub has and this page doesn't know is said rather than left out.
function placeOf(code: unknown): (typeof ConditionPlaces)[ConditionCode] {
  return typeof code === "string" && Object.hasOwn(ConditionPlaces, code)
    ? ConditionPlaces[code as ConditionCode]
    : "banner";
}

/** Something about a host that its page has a banner for. */
export interface HostBanner {
  /** Tells it from the machine's other banners, and stays the same for as long as the condition lasts. */
  key: string;
  /** The condition's code. Only those that this page knows are sure to be there once. */
  code: string;
  severity: ProblemState;
  /** The condition in the hub's words, with since when. */
  message: string;
  /** What to do about it, or why it happened. */
  detail?: string;
}

const ReinstallText =
  "To fix this, issue a new token in Settings and install the agent again with it.";
const ReinstallAfterUpdateText =
  "If the agent doesn't come back by itself, issue a new token in Settings and install the agent again with it.";

const NewTokenAfterRestoreText =
  "The agent got it after the time that the hub was restored to, so the hub refuses it. Issue a new token in Settings and run the new command on the host.";
const CheckAddressText = "To fix this, check the address and the port in Settings.";

function detailOf(machine: unknown, code: string): string | undefined {
  switch (code) {
    case "certificateRejected":
    case "incompatible":
      return ReinstallText;
    case "certificateNewerThanRestore":
      return NewTokenAfterRestoreText;
    case "certificateOfOtherMachine":
      return CheckAddressText;
    case "down":
      return hasFailedUpdate(machine) ? ReinstallAfterUpdateText : undefined;
    case "updateFailed":
      return updateFailureText(resolvePointer(machine, "/update/failureReason"));
    default:
      return undefined;
  }
}

// The hub has no "since" for a host that's down: when it was last seen is the
// nearest there is.
function momentOf(machine: unknown, condition: unknown, code: string): string {
  const isDown = code === "down";
  const time = asMoment(
    isDown ? resolvePointer(machine, "/lastSeenAt") : resolvePointer(condition, "/since"),
  );
  if (time === undefined) return "";
  return isDown ? ` Last seen ${formatMoment(time)}.` : ` Since ${formatMoment(time)}.`;
}

/**
 * The banners of one of the API's machines, in the hub's order: one for each
 * condition about its connection at warning or worse, but those about its
 * token, which the enrollment banner has. A condition that this page doesn't
 * know has one too, in the hub's words. The texts hold agent data: render them
 * as text only.
 */
export function readBanners(machine: unknown): HostBanner[] {
  const conditions = resolvePointer(machine, "/conditions");
  const banners: HostBanner[] = [];
  const countByCode = new Map<string, number>();
  for (const condition of Array.isArray(conditions) ? (conditions as unknown[]) : []) {
    const code = asText(resolvePointer(condition, "/code")) ?? "unknown";
    const reportedSeverity = resolvePointer(condition, "/severity");
    if (placeOf(code) !== "banner" || reportedSeverity === "informational") continue;
    const reason = asText(resolvePointer(condition, "/reason")) ?? "The hub doesn't say what.";
    const count = (countByCode.get(code) ?? 0) + 1;
    countByCode.set(code, count);
    banners.push({
      key: `${String(count)} ${code}`,
      code,
      // A severity this page doesn't know is never a calm one.
      severity: asProblemState(reportedSeverity) ?? "warning",
      message: `${reason}${momentOf(machine, condition, code)}`,
      detail: detailOf(machine, code),
    });
  }
  return banners;
}

/**
 * The reason for a host's state that the header gives beside it: a meter's,
 * since those have no banner, or that this page doesn't know the state. Any
 * other has its banner, or says it in its state's word.
 */
export function reasonBesideState(machine: unknown, host: Host): string | undefined {
  const isStateKnown = asHealthState(resolvePointer(machine, "/health")) !== undefined;
  const isMeter = placeOf(resolvePointer(machine, "/healthCause/code")) === "besideState";
  return isMeter || !isStateKnown ? host.reason : undefined;
}
