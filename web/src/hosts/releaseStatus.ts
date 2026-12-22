import { resolvePointer } from "../screens/pointer";
import { asMoment, asText } from "../screens/values";
import { releaseFailureOf } from "./enrollment";

/** Whether the hub has its release, as Settings says it. */
export interface ReleaseSummary {
  /** The version that the hub runs, which is also that of its release. */
  version?: string;
  /** The state, in words. */
  state: string;
  /** When the release was fetched, in Unix milliseconds, once it's verified. */
  fetchedAt?: number;
  /** What the state means, or what to do. */
  explanation?: string;
  /** Why the hub can't get its release, for a banner. */
  failure?: { message: string; detail: string };
}

const RetryExplanation = "The hub keeps trying, about every hour.";

function failureOf(reason: string): ReleaseSummary["failure"] {
  const cause = releaseFailureOf(reason);
  const message =
    cause === undefined
      ? "The hub couldn't get its release."
      : `The hub couldn't get its release: ${cause}.`;
  if (reason !== "redirectRefused") {
    return {
      message,
      detail: `${RetryExplanation} Saving a changed release files URL tries at once.`,
    };
  }
  return {
    message,
    detail: `The hub's log names the server. If it's the right one and uses HTTPS, add it to Redirect servers. ${RetryExplanation} Saving a changed list tries at once, as a changed release files URL does.`,
  };
}

/** The hub's release status (the API's `ReleaseStatus`) in words. */
export function releaseSummaryOf(release: unknown): ReleaseSummary {
  const version = asText(resolvePointer(release, "/version"));
  const status = resolvePointer(release, "/status");
  const reason = asText(resolvePointer(release, "/reason"));
  if (status === "verified") {
    return {
      version,
      state: "Verified",
      fetchedAt: asMoment(resolvePointer(release, "/fetchedAt")),
      explanation:
        "The hub doesn't fetch its release again until it runs another version, so a release files URL or a list of redirect servers that was changed since isn't checked.",
    };
  }
  if (status === "failed")
    return { version, state: "Not verified", failure: failureOf(reason ?? "") };
  if (status !== "none") return { version, state: "Unknown" };
  if (reason === "notConfigured") {
    return {
      version,
      state: "Not set up",
      explanation:
        "The hub needs a release files URL to get the files that agents are installed from.",
    };
  }
  if (reason === "developmentBuild") {
    return {
      version,
      state: "None",
      explanation:
        "This hub is a development build, so it has no release to install or update agents from.",
    };
  }
  return { version, state: "Fetching the hub's release…" };
}
