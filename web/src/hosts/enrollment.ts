import { shallowReactive } from "vue";

import type { components } from "../api/openapi.gen";
import type { BundleProblem, IssuedBundle, Platform } from "../screens/dataSources";
import { resolvePointer } from "../screens/pointer";
import { asFiniteNumber, asText } from "../screens/values";

type Schemas = components["schemas"];

/** Each platform as the choice of it says it, in the API's order. */
export const PlatformChoices: { value: Platform; label: string }[] = [
  { value: "docker", label: "Docker or TrueNAS app" },
  { value: "linux", label: "Linux service (systemd)" },
  { value: "windows", label: "Windows service" },
];

/** A field as one of the platforms, if it names one exactly. */
export function asPlatform(value: unknown): Platform | undefined {
  for (const { value: platform } of PlatformChoices) if (platform === value) return platform;
  return undefined;
}

/** A part of an instruction: text, or something to type, in code type. */
export interface InstructionPart {
  text: string;
  isCode?: boolean;
}

/** What to do with a bundle, for each platform: one line, for a first install and a new token alike. */
export const Instructions: Record<Platform, InstructionPart[]> = {
  docker: [
    { text: "Save this as " },
    { text: "compose.yaml", isCode: true },
    { text: " on the host and run " },
    { text: "docker compose up -d", isCode: true },
    { text: " in its folder. On TrueNAS, paste it as a custom app's YAML." },
  ],
  linux: [
    { text: "Paste this into a root shell on the host (" },
    { text: "sudo -i", isCode: true },
    { text: ")." },
  ],
  windows: [
    {
      text: "Paste this into Windows PowerShell opened with Run as administrator, not PowerShell 7.",
    },
  ],
};

/** Where the settings that bundles need are. */
export const AgentDistributionSettings = "/settings?section=agent-distribution";

/** The settings that a bundle can need, by their labels in Settings. */
const SettingLabels: Record<string, string> = {
  releaseFilesUrl: "Release files URL",
  agentImageRepository: "Agent image repository",
  hubAddress: "Hub address",
};

/** Why a hub that tried couldn't get its release, as the end of a sentence. */
const ReleaseFailures: Record<Schemas["ReleaseReason"], string> = {
  developmentBuild: "this hub is a development build",
  notConfigured: "the release files URL has no value",
  notFound: "the release files URL has no such file",
  unreachable: "the release files couldn't be reached",
  redirectRefused: "the release files redirected to a server that isn't allowed",
  tooLarge: "a release file is larger than the hub accepts",
  signature: "its signature doesn't match the keys built into the hub",
  versionMismatch: "the release files are of another version than the hub",
  parse: "its manifest isn't valid",
};

/** What the hub made for a token: its bundle, which holds the token, or why there is none. */
export type BundleOrProblem =
  { bundle: string; problem?: never } | { bundle?: never; problem: BundleProblem };

/**
 * A token's bundle that the page showed, as it keeps it in memory: the bundle,
 * or why there is none, and what it was made for. Nothing else keeps it.
 */
export type ShownBundle = BundleOrProblem & {
  kind: "shown";
  platform: Platform;
  /** Unix milliseconds. */
  tokenExpiresAt: number;
  /** The port in the bundle: the machine's when the token was issued. */
  port: number;
  /** Whether a token was issued before it, whose bundle stops working with this one. */
  replacesEarlier: boolean;
  /** Whether the banner is still to take the focus for it. */
  wantsFocus: boolean;
};

/** What is left of a bundle once a newer token was issued elsewhere: that it won't work. */
export interface SupersededBundle {
  kind: "superseded";
}

/** What is left of a bundle whose token ran out or was refused before an agent used it. */
export interface EndedBundle {
  kind: "ended";
  tokenState: "expired" | "rejected";
  /** Unix milliseconds: which token it was. */
  tokenExpiresAt: number;
}

/** What the page keeps about the token that it showed a bundle of. */
export type KeptBundle = ShownBundle | SupersededBundle | EndedBundle;

/**
 * The one place that bundles are kept, by machine ID: the page's memory, never
 * the query cache, the address, the history or storage. The host's page drops
 * its machine's once it's left (`provideTokenIssue`).
 */
const keptBundles = shallowReactive(new Map<string, KeptBundle>());

/**
 * Keeps a new token's bundle, or why there is none, for the machine's page to
 * show once, which takes the focus to it. `port` and `platform` are what it was
 * issued for. It replaces what was kept for the machine. Only a page that is
 * still open calls it, with the hub's answer to its own request: Add host
 * (`replacesEarlier` false) and `provideTokenIssue` (true).
 */
export function keepBundle(
  issued: IssuedBundle,
  port: number,
  platform: Platform,
  replacesEarlier: boolean,
): void {
  const made: BundleOrProblem =
    issued.bundle === undefined ? { problem: issued.bundleProblem } : { bundle: issued.bundle };
  keptBundles.set(issued.machineId, {
    ...made,
    kind: "shown",
    platform,
    tokenExpiresAt: issued.tokenExpiresAt,
    port,
    replacesEarlier,
    wantsFocus: true,
  });
}

/**
 * What the page keeps for the machine, if anything: reactive, so a computed
 * that reads it follows `keepBundle`, `followMachine` and `dropKeptBundle`.
 * `provideTokenIssue` gives it to the panels of the machine's page.
 */
export function keptBundleOf(machineId: string): KeptBundle | undefined {
  return keptBundles.get(machineId);
}

/**
 * Forgets all that is kept for the machine, bundle and all. The machine's page
 * calls it as it's left (`provideTokenIssue`), so nothing outlives the page.
 */
export function dropKeptBundle(machineId: string): void {
  keptBundles.delete(machineId);
}

/**
 * Forgets all that is kept for any machine, as a session ends: a bundle that
 * Add host has just kept has no page yet that would drop it.
 */
export function dropKeptBundles(): void {
  keptBundles.clear();
}

/**
 * Follows what the hub says of the machine's token, for what is kept for it.
 * A token that was used leaves nothing; one that expired or was refused leaves
 * only that, for the banner to say with Issue new token. A newer token than the
 * bundle's, issued in another tab, leaves only that the bundle won't work, and
 * what is left goes once that one is of no use either. An answer from before
 * the bundle's token was issued says nothing about it. `machine` is the API's.
 */
export function followMachine(machineId: string, machine: unknown): void {
  const kept = keptBundles.get(machineId);
  const hubExpiry = asFiniteNumber(resolvePointer(machine, "/tokenExpiresAt"));
  if (kept === undefined || hubExpiry === undefined) return;
  const tokenState = resolvePointer(machine, "/tokenState");
  if (kept.kind === "superseded") {
    if (tokenState !== "usable") keptBundles.delete(machineId);
    return;
  }
  if (hubExpiry > kept.tokenExpiresAt) {
    if (kept.kind === "shown") keptBundles.set(machineId, { kind: "superseded" });
    else keptBundles.delete(machineId);
    return;
  }
  if (hubExpiry < kept.tokenExpiresAt) return;
  if (tokenState === "used") keptBundles.delete(machineId);
  else if (kept.kind === "shown" && (tokenState === "expired" || tokenState === "rejected"))
    keptBundles.set(machineId, { kind: "ended", tokenState, tokenExpiresAt: kept.tokenExpiresAt });
}

/** Whether a bundle shows for the machine, which leaving the page loses. */
export function isBundleShown(machine: unknown, kept: KeptBundle | undefined): boolean {
  return (
    kept?.kind === "shown" &&
    kept.bundle !== undefined &&
    asFiniteNumber(resolvePointer(machine, "/port")) === kept.port
  );
}

/** The enrollment banner of a host's page, as `enrollmentBannerOf` decides it. */
export interface EnrollmentBanner {
  /**
   * Which of its forms it is. When it changes while the banner has the focus,
   * the focus goes to its button.
   */
  form: string;
  /** The one line of it that a screen reader says, when it changes. */
  statusLine: string;
  severity: "informational" | "warning" | "down";
  message?: string;
  detail?: string;
  /** The bundle to copy, with what to do with it. */
  bundle?: { text: string; instructions: InstructionPart[] };
  /** The labels of the settings that the bundle needs, which have no value. */
  missingSettings: string[];
  /** When the token expires, in Unix milliseconds, where the time left counts. */
  tokenExpiresAt?: number;
  offersNewToken: boolean;
}

/** The labels of settings, by their names in the API: a name that this page doesn't know is said as it is. */
function settingLabels(names: string[]): string[] {
  const labels: string[] = [];
  for (const name of names)
    labels.push(Object.hasOwn(SettingLabels, name) ? (SettingLabels[name] ?? name) : name);
  return labels;
}

function listOf(labels: string[]): string {
  if (labels.length < 2) return labels.join("");
  return `${labels.slice(0, -1).join(", ")} and ${labels.at(-1) ?? ""}`;
}

/** Why the hub couldn't get its release, as the end of a sentence, by the API's code; undefined for one of a newer hub. */
export function releaseFailureOf(reason: string): string | undefined {
  return Object.hasOwn(ReleaseFailures, reason)
    ? ReleaseFailures[reason as Schemas["ReleaseReason"]]
    : undefined;
}

/**
 * The banner for a token whose bundle the hub couldn't make: a warning, by its
 * cause. Without a bundle to use the token with, its time left doesn't count.
 */
function problemBanner(problem: BundleProblem): EnrollmentBanner {
  const banner: EnrollmentBanner = {
    form: `problem ${problem.code}`,
    statusLine: "No install bundle",
    severity: "warning",
    missingSettings: [],
    offersNewToken: true,
  };
  const { code, releaseReason } = problem;
  if (code === "settingMissing") {
    banner.missingSettings = settingLabels(problem.missingSettings);
    const count = banner.missingSettings.length;
    banner.message = `The bundle needs ${listOf(banner.missingSettings)}, which ${count === 1 ? "has" : "have"} no value.`;
    banner.detail = "Set it in Settings, then issue a new token here.";
  } else if (code === "noVerifiedRelease" && releaseReason === undefined) {
    banner.message = "The hub is still fetching its release, which the bundle installs.";
    banner.detail = "Try again in a moment.";
  } else if (code === "noVerifiedRelease" && releaseReason === "developmentBuild") {
    banner.message =
      "This hub is a development build, so it has no release to install the agent from.";
    banner.offersNewToken = false;
  } else if (code === "noVerifiedRelease") {
    const failure = releaseFailureOf(releaseReason ?? "");
    banner.message =
      failure === undefined
        ? "The hub couldn't get its release, which the bundle installs."
        : `The hub couldn't get its release, which the bundle installs: ${failure}.`;
    banner.detail = "Once that's fixed, issue a new token.";
  } else if (code === "artifactMissing") {
    banner.message = "The hub's release has no agent for this platform.";
    banner.detail = "Pick another platform in Settings and issue a new token there.";
    banner.offersNewToken = false;
  } else banner.message = problem.detail ?? "The hub couldn't make the install bundle.";

  return banner;
}

function shownBanner(kept: ShownBundle, machine: unknown): EnrollmentBanner {
  const port = asFiniteNumber(resolvePointer(machine, "/port"));
  if (port !== undefined && port !== kept.port) {
    return {
      form: "wrong port",
      statusLine: "This bundle won't work",
      severity: "warning",
      message: `The bundle has port ${String(kept.port)}, but the hub now connects to port ${String(port)}.`,
      detail: "Issue a new token for a bundle with the new port.",
      missingSettings: [],
      offersNewToken: true,
    };
  }
  if (kept.bundle === undefined) return problemBanner(kept.problem);
  return {
    form: "bundle",
    statusLine: "Waiting for the agent",
    severity: "informational",
    detail: kept.replacesEarlier
      ? "This is a new token: the bundle shown before won't work any more."
      : undefined,
    bundle: { text: kept.bundle, instructions: Instructions[kept.platform] },
    missingSettings: [],
    tokenExpiresAt: kept.tokenExpiresAt,
    offersNewToken: false,
  };
}

/** The hub's reason for each condition of the machine, by its code: one pass over them. */
function conditionReasons(machine: unknown): Map<string, string | undefined> {
  const reasons = new Map<string, string | undefined>();
  const conditions = resolvePointer(machine, "/conditions");
  for (const condition of Array.isArray(conditions) ? (conditions as unknown[]) : []) {
    const code = asText(resolvePointer(condition, "/code"));
    if (code !== undefined) reasons.set(code, asText(resolvePointer(condition, "/reason")));
  }
  return reasons;
}

/**
 * "Token expired" or "Token rejected", with Issue new token: from what the page
 * kept, or the hub's condition. Down, except on a host whose agent still runs.
 */
function endedBanner(
  tokenState: EndedBundle["tokenState"],
  machine: unknown,
  reasons: Map<string, string | undefined>,
): EnrollmentBanner {
  const severity = resolvePointer(machine, "/state") === "up" ? "warning" : "down";
  if (tokenState === "expired") {
    return {
      form: "expired",
      statusLine: "Token expired",
      severity,
      message: reasons.get("tokenExpired") ?? "The token expired before an agent used it.",
      detail: "Issue a new token for a new bundle.",
      missingSettings: [],
      offersNewToken: true,
    };
  }
  return {
    form: "rejected",
    statusLine: "Token rejected",
    severity,
    message: reasons.get("tokenRejected") ?? "The enrollment was refused.",
    detail: "Issue a new token and install the agent again with its bundle.",
    missingSettings: [],
    offersNewToken: true,
  };
}

/**
 * The enrollment banner of a host, or none: the bundle kept for it while that
 * is of use, else what the hub says of its token. It's grey while nothing is
 * wrong, and offers a new token where that's the fix. `machine` is the API's;
 * the texts hold no agent data.
 */
export function enrollmentBannerOf(
  machine: unknown,
  kept: KeptBundle | undefined,
): EnrollmentBanner | undefined {
  if (kept?.kind === "shown") return shownBanner(kept, machine);
  if (kept?.kind === "superseded") {
    return {
      form: "superseded",
      statusLine: "This bundle won't work",
      severity: "warning",
      message:
        "A newer token was issued, in another tab or window, so the bundle shown here won't work.",
      detail: "Use the newer one, or issue a new token here.",
      missingSettings: [],
      offersNewToken: true,
    };
  }
  const reasons = conditionReasons(machine);
  if (kept?.kind === "ended") return endedBanner(kept.tokenState, machine, reasons);
  if (reasons.has("tokenExpired")) return endedBanner("expired", machine, reasons);
  if (reasons.has("tokenRejected")) return endedBanner("rejected", machine, reasons);
  if (reasons.has("enrolled")) {
    return {
      form: "enrolled",
      statusLine: "Agent enrolled",
      severity: "informational",
      message: "The token was used, and the agent hasn't answered yet.",
      detail:
        "If it doesn't answer soon, the enrollment was interrupted: issue a new token and install the agent again.",
      missingSettings: [],
      offersNewToken: true,
    };
  }
  if (reasons.has("waitingForAgent")) {
    return {
      form: "waiting",
      statusLine: "Waiting for the agent",
      severity: "informational",
      message: "The bundle was shown once, when the token was issued.",
      detail: "If you don't have it any more, issue a new token for a new bundle.",
      missingSettings: [],
      tokenExpiresAt: asFiniteNumber(resolvePointer(machine, "/tokenExpiresAt")),
      offersNewToken: true,
    };
  }
  return undefined;
}

const MinuteMilliseconds = 60_000;

/** How long the token has left, in whole minutes, by this computer's clock. At zero it waits for the hub. */
export function timeLeftText(tokenExpiresAt: number, now: number): string {
  const millisecondsLeft = tokenExpiresAt - now;
  if (millisecondsLeft <= 0) return "The token is about to expire.";
  const minutes = Math.round(millisecondsLeft / MinuteMilliseconds);
  if (minutes < 1) return "Less than a minute left before the token expires.";
  return minutes === 1
    ? "About 1 minute left before the token expires."
    : `About ${String(minutes)} minutes left before the token expires.`;
}
