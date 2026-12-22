import { afterEach, describe, expect, it } from "vitest";

import type { components } from "../api/openapi.gen";
import { exampleFleet, exampleMachine } from "../fixtures/exampleMachines";
import { fixtureEnd } from "../fixtures/metricSeries";
import { checkedIssuedBundle, type IssuedBundle, PanelLoadError } from "../screens/dataSources";
import {
  dropKeptBundle,
  enrollmentBannerOf,
  followMachine,
  Instructions,
  isBundleShown,
  keepBundle,
  keptBundleOf,
  timeLeftText,
} from "./enrollment";

// Spec m1/host-screens AC-11 and AC-12 (task h): the enrollment banner, and the
// bundle that the page keeps for it.

const MachineId = "abcdefghijklmnopqrstuvwxyz";
const Expiry = fixtureEnd + 900_000;
const Bundle = "services:\n  agent:\n    environment:\n      ELOHIM_AGENT_TOKEN: example\n";

const waiting = exampleFleet[4] ?? exampleMachine();
/** The host that waits for the agent with the bundle's token. */
const WaitingForBundle = { ...waiting, tokenExpiresAt: Expiry, tokenState: "usable" };

const Issued: IssuedBundle = { machineId: MachineId, tokenExpiresAt: Expiry, bundle: Bundle };

afterEach(() => {
  dropKeptBundle(MachineId);
});

type Condition = components["schemas"]["MachineCondition"];

function condition(code: Condition["code"], severity: Condition["severity"]): Condition {
  return { code, severity, reason: `The hub on ${code}.` };
}

describe("the bundle kept for a host", () => {
  it("is kept for the host it was issued for, and taken away again", () => {
    keepBundle(Issued, 7475, "docker", false);
    expect(keptBundleOf(MachineId)).toMatchObject({ kind: "shown", bundle: Bundle, port: 7475 });
    expect(keptBundleOf("another")).toBeUndefined();
    dropKeptBundle(MachineId);
    expect(keptBundleOf(MachineId)).toBeUndefined();
  });

  it("is dropped once its token was used", () => {
    keepBundle(Issued, 7475, "docker", false);
    followMachine(MachineId, { ...WaitingForBundle, tokenState: "usable" });
    expect(keptBundleOf(MachineId)?.kind).toBe("shown");
    followMachine(MachineId, { ...WaitingForBundle, tokenState: "used" });
    expect(keptBundleOf(MachineId)).toBeUndefined();
  });

  // Review of task h: the banner then says so, with Issue new token, on any host.
  it.each(["expired", "rejected"] as const)(
    "becomes only that its token %s, until a newer token comes",
    (tokenState) => {
      keepBundle(Issued, 7475, "docker", false);
      followMachine(MachineId, { ...WaitingForBundle, tokenState });
      expect(keptBundleOf(MachineId)).toEqual({
        kind: "ended",
        tokenState,
        tokenExpiresAt: Expiry,
      });
      followMachine(MachineId, { ...WaitingForBundle, tokenState });
      expect(keptBundleOf(MachineId)?.kind).toBe("ended");
      followMachine(MachineId, {
        ...WaitingForBundle,
        tokenExpiresAt: Expiry + 60_000,
        tokenState: "usable",
      });
      expect(keptBundleOf(MachineId)).toBeUndefined();
    },
  );

  it("stays for an answer from before its token, which says nothing about it", () => {
    keepBundle(Issued, 7475, "docker", true);
    followMachine(MachineId, {
      ...WaitingForBundle,
      tokenExpiresAt: Expiry - 60_000,
      tokenState: "expired",
    });
    expect(keptBundleOf(MachineId)?.kind).toBe("shown");
  });

  it("becomes only that it won't work, once another tab issued a newer token", () => {
    keepBundle(Issued, 7475, "docker", false);
    followMachine(MachineId, { ...WaitingForBundle, tokenExpiresAt: Expiry + 60_000 });
    expect(keptBundleOf(MachineId)).toEqual({ kind: "superseded" });
    expect(enrollmentBannerOf(WaitingForBundle, keptBundleOf(MachineId))).toMatchObject({
      statusLine: "This bundle won't work",
      severity: "warning",
      offersNewToken: true,
    });
    // Which goes too, once that token is of no use either.
    followMachine(MachineId, {
      ...WaitingForBundle,
      tokenExpiresAt: Expiry + 60_000,
      tokenState: "used",
    });
    expect(keptBundleOf(MachineId)).toBeUndefined();
  });

  it("is shown, for the question before leaving, only with the port in it", () => {
    keepBundle(Issued, 7475, "docker", false);
    const kept = keptBundleOf(MachineId);
    expect(isBundleShown(WaitingForBundle, kept)).toBe(true);
    expect(isBundleShown({ ...WaitingForBundle, port: 7500 }, kept)).toBe(false);
    keepBundle(
      {
        ...Issued,
        bundle: undefined,
        bundleProblem: { code: "settingMissing", missingSettings: [] },
      },
      7475,
      "docker",
      false,
    );
    expect(isBundleShown(WaitingForBundle, keptBundleOf(MachineId))).toBe(false);
  });
});

describe("the enrollment banner", () => {
  it("shows the bundle with what to do on its platform, in grey, with the time left", () => {
    for (const platform of ["docker", "linux", "windows"] as const) {
      keepBundle(Issued, 7475, platform, false);
      expect(enrollmentBannerOf(WaitingForBundle, keptBundleOf(MachineId))).toMatchObject({
        statusLine: "Waiting for the agent",
        severity: "informational",
        bundle: { text: Bundle, instructions: Instructions[platform] },
        tokenExpiresAt: Expiry,
        offersNewToken: false,
      });
    }
  });

  it("says what to do in the ruling's words", () => {
    const sentence = (platform: keyof typeof Instructions) =>
      Instructions[platform].map(({ text }) => text).join("");
    expect(sentence("docker")).toBe(
      "Save this as compose.yaml on the host and run docker compose up -d in its folder. On TrueNAS, paste it as a custom app's YAML.",
    );
    expect(sentence("linux")).toBe("Paste this into a root shell on the host (sudo -i).");
    expect(sentence("windows")).toBe(
      "Paste this into Windows PowerShell opened with Run as administrator, not PowerShell 7.",
    );
  });

  it("says of a new token's bundle that the one before won't work", () => {
    keepBundle(Issued, 7475, "docker", true);
    expect(enrollmentBannerOf(WaitingForBundle, keptBundleOf(MachineId))?.detail).toBe(
      "This is a new token: the bundle shown before won't work any more.",
    );
  });

  it("marks a bundle with the old port as wrong, with Issue new token, and not once it's back", () => {
    keepBundle(Issued, 7475, "docker", false);
    const kept = keptBundleOf(MachineId);
    expect(enrollmentBannerOf({ ...WaitingForBundle, port: 7500 }, kept)).toMatchObject({
      statusLine: "This bundle won't work",
      severity: "warning",
      message: "The bundle has port 7475, but the hub now connects to port 7500.",
      offersNewToken: true,
    });
    expect(enrollmentBannerOf({ ...WaitingForBundle, port: 7500 }, kept)?.bundle).toBeUndefined();
    expect(enrollmentBannerOf(WaitingForBundle, kept)?.bundle?.text).toBe(Bundle);
  });

  it.each([
    [
      "a missing setting, by its label",
      { code: "settingMissing", missingSettings: ["releaseFilesUrl"] },
      "The bundle needs Release files URL, which has no value.",
      true,
    ],
    [
      "missing settings, and one that this page doesn't know",
      { code: "settingMissing", missingSettings: ["releaseFilesUrl", "hubAddress", "newSetting"] },
      "The bundle needs Release files URL, Hub address and newSetting, which have no value.",
      true,
    ],
    [
      "a release still being fetched",
      { code: "noVerifiedRelease", missingSettings: [] },
      "The hub is still fetching its release, which the bundle installs.",
      true,
    ],
    [
      "a release that failed",
      { code: "noVerifiedRelease", missingSettings: [], releaseReason: "signature" },
      "The hub couldn't get its release, which the bundle installs: its signature doesn't match the keys built into the hub.",
      true,
    ],
    [
      "a development build",
      { code: "noVerifiedRelease", missingSettings: [], releaseReason: "developmentBuild" },
      "This hub is a development build, so it has no release to install the agent from.",
      false,
    ],
    [
      "a platform that the release has no agent for",
      { code: "artifactMissing", missingSettings: [] },
      "The hub's release has no agent for this platform.",
      false,
    ],
    [
      "a cause that a newer hub has",
      { code: "onFire", missingSettings: [], detail: "The hub is on fire." },
      "The hub is on fire.",
      true,
    ],
  ])("is a warning without a bundle for %s", (_, bundleProblem, message, offersNewToken) => {
    keepBundle({ ...Issued, bundle: undefined, bundleProblem }, 7475, "docker", false);
    const banner = enrollmentBannerOf(WaitingForBundle, keptBundleOf(MachineId));
    expect(banner).toMatchObject({
      statusLine: "No install bundle",
      severity: "warning",
      message,
      offersNewToken,
    });
    expect(banner?.bundle).toBeUndefined();
    // Review of task h: no time left, without a bundle to use the token with.
    expect(banner?.tokenExpiresAt).toBeUndefined();
  });

  it("names the missing settings, which it links to", () => {
    const bundleProblem = { code: "settingMissing", missingSettings: ["agentImageRepository"] };
    keepBundle({ ...Issued, bundle: undefined, bundleProblem }, 7475, "docker", false);
    expect(enrollmentBannerOf(WaitingForBundle, keptBundleOf(MachineId))?.missingSettings).toEqual([
      "Agent image repository",
    ]);
  });

  it.each([
    ["tokenExpired", "down", "Token expired", "down"],
    ["tokenRejected", "down", "Token rejected", "down"],
    ["enrolled", "informational", "Agent enrolled", "informational"],
    ["waitingForAgent", "informational", "Waiting for the agent", "informational"],
  ] as const)(
    "follows the hub's %s without a bundle, with Issue new token",
    (code, severity, statusLine, bannerSeverity) => {
      const machine = { ...waiting, conditions: [condition(code, severity)] };
      expect(enrollmentBannerOf(machine, undefined)).toMatchObject({
        statusLine,
        severity: bannerSeverity,
        offersNewToken: true,
      });
    },
  );

  it("says after a reload that the bundle was shown once", () => {
    expect(enrollmentBannerOf(waiting, undefined)).toMatchObject({
      message: "The bundle was shown once, when the token was issued.",
      tokenExpiresAt: waiting.tokenExpiresAt,
    });
  });

  it("says of an interrupted enrollment that the token was used and the agent hasn't answered", () => {
    const machine = { ...waiting, conditions: [condition("enrolled", "informational")] };
    expect(enrollmentBannerOf(machine, undefined)?.message).toBe(
      "The token was used, and the agent hasn't answered yet.",
    );
  });

  // Review of task h: a token that runs out while its bundle shows, on an enrolled host.
  it.each([
    ["expired", "up", "Token expired", "warning", "The token expired before an agent used it."],
    ["expired", "down", "Token expired", "down", "The token expired before an agent used it."],
    ["rejected", "up", "Token rejected", "warning", "The enrollment was refused."],
    ["rejected", "down", "Token rejected", "down", "The enrollment was refused."],
  ] as const)(
    "says its token %s on a host that's %s, with Issue new token",
    (tokenState, state, statusLine, severity, message) => {
      const enrolled = exampleMachine({ state, tokenExpiresAt: Expiry, tokenState });
      const banner = enrollmentBannerOf(enrolled, {
        kind: "ended",
        tokenState,
        tokenExpiresAt: Expiry,
      });
      expect(banner).toMatchObject({ statusLine, severity, message, offersNewToken: true });
      expect(banner?.bundle).toBeUndefined();
    },
  );

  it("says the hub's reason for a token that ran out, where it has one", () => {
    const machine = { ...waiting, conditions: [condition("tokenExpired", "down")] };
    const ended = { kind: "ended", tokenState: "expired", tokenExpiresAt: Expiry } as const;
    expect(enrollmentBannerOf(machine, ended)?.message).toBe("The hub on tokenExpired.");
  });

  it("shows beside a host that's down with a new token", () => {
    const machine = exampleMachine({
      state: "down",
      health: "down",
      conditions: [condition("down", "down"), condition("waitingForAgent", "informational")],
    });
    expect(enrollmentBannerOf(machine, undefined)?.statusLine).toBe("Waiting for the agent");
  });

  it("is none for a host that's up, without a bundle", () => {
    expect(enrollmentBannerOf(exampleMachine(), undefined)).toBeUndefined();
    expect(enrollmentBannerOf(exampleMachine({ tokenState: "usable" }), undefined)).toBeUndefined();
  });
});

describe("the time left on a token", () => {
  it.each([
    [900_000, "About 15 minutes left before the token expires."],
    [12 * 60_000 + 20_000, "About 12 minutes left before the token expires."],
    [80_000, "About 1 minute left before the token expires."],
    [20_000, "Less than a minute left before the token expires."],
    // At zero by this computer's clock, the page waits for the hub.
    [0, "The token is about to expire."],
    [-60_000, "The token is about to expire."],
  ])("is in whole minutes with %d ms left", (left, text) => {
    expect(timeLeftText(fixtureEnd + left, fixtureEnd)).toBe(text);
  });
});

describe("what the page reads of a new token", () => {
  const credentials = {
    machineId: MachineId,
    pin: `sha256:${"0".repeat(64)}`,
    token: "f".repeat(64),
    tokenExpiresAt: Expiry,
    bundle: Bundle,
  };

  it("drops the token and the pin, keeping the bundle", () => {
    const read = checkedIssuedBundle(credentials);
    expect(read).toEqual({ machineId: MachineId, tokenExpiresAt: Expiry, bundle: Bundle });
    expect(JSON.stringify(read)).not.toContain(credentials.token);
    expect(JSON.stringify(read)).not.toContain(credentials.pin);
  });

  it("refuses an answer it can't use, without anything of it in the error", () => {
    for (const answer of [
      { ...credentials, machineId: "../../settings" },
      { ...credentials, tokenExpiresAt: "soon" },
      { ...credentials, bundle: undefined, bundleProblem: { detail: "No code." } },
      undefined,
    ]) {
      let failure: unknown;
      try {
        checkedIssuedBundle(answer);
      } catch (checkError) {
        failure = checkError;
      }
      expect(failure).toBeInstanceOf(PanelLoadError);
      expect(String(failure)).not.toContain(credentials.token);
    }
  });
});
