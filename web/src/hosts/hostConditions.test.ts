import { describe, expect, it } from "vitest";

import type { components } from "../api/openapi.gen";
import { exampleMachine } from "../fixtures/exampleMachines";
import { fixtureEnd } from "../fixtures/metricSeries";
import { readHost } from "./host";
import { readBanners, reasonBesideState } from "./hostConditions";

// Spec m1/host-screens, AC-8 and "Banners": one for each condition about the
// connection at warning or worse, and none for meters and updates. Those about
// the token are the enrollment banner's (AC-12, task h).

type Schemas = components["schemas"];
type ConditionCode = Schemas["MachineConditionCode"];

/**
 * Each condition of the API, with the severity the hub gives it, and whether
 * it has a banner. A new code in the contract fails the type check until it's here.
 */
const Expected: Record<ConditionCode, [Schemas["MachineConditionSeverity"], "banner" | "none"]> = {
  down: ["down", "banner"],
  certificateRejected: ["down", "banner"],
  certificateNewerThanRestore: ["down", "banner"],
  certificateOfOtherMachine: ["down", "banner"],
  tokenExpired: ["down", "none"],
  tokenRejected: ["down", "none"],
  incompatible: ["critical", "banner"],
  certificateExpired: ["critical", "banner"],
  noMetrics: ["critical", "banner"],
  clockSkewed: ["warning", "banner"],
  metricsDropped: ["warning", "banner"],
  updateFailed: ["warning", "banner"],
  memoryHigh: ["critical", "none"],
  diskHigh: ["critical", "none"],
  temperatureHigh: ["warning", "none"],
  moreMetersHigh: ["warning", "none"],
  waitingForAgent: ["informational", "none"],
  enrolled: ["informational", "none"],
  updating: ["informational", "none"],
  updateAvailable: ["informational", "none"],
};

/** A machine whose one condition, and the cause of its health, is this. */
function machineWith(code: string, severity: string, since?: number) {
  const condition = { code, severity, reason: `The hub on ${code}.`, since };
  return { ...exampleMachine(), health: severity, healthCause: condition, conditions: [condition] };
}

describe("the banners of a host", () => {
  it.each(Object.entries(Expected))("for %s", (code, [severity, place]) => {
    const banners = readBanners(machineWith(code, severity));
    if (place === "none") expect(banners).toEqual([]);
    else expect(banners).toMatchObject([{ code, severity }]);
    if (place === "banner") expect(banners[0]?.message).toContain(`The hub on ${code}.`);
  });

  it("are in the hub's order", () => {
    const machine = exampleMachine({
      conditions: [
        { code: "diskHigh", severity: "critical", reason: "/var 93% full" },
        { code: "clockSkewed", severity: "warning", reason: "Clock." },
        { code: "metricsDropped", severity: "warning", reason: "Dropped." },
        { code: "updateFailed", severity: "warning", reason: "Failed." },
      ],
    });
    const codes = readBanners(machine).map(({ code }) => code);
    expect(codes).toEqual(["clockSkewed", "metricsDropped", "updateFailed"]);
  });

  it("say since when, where the hub knows, and when a host that's down was last seen", () => {
    const since = fixtureEnd - 600_000;
    expect(readBanners(machineWith("noMetrics", "critical", since))[0]?.message).toBe(
      "The hub on noMetrics. Since 1 Dec 2026, 11:50.",
    );
    expect(readBanners(machineWith("clockSkewed", "warning"))[0]?.message).toBe(
      "The hub on clockSkewed.",
    );
    const down = { ...machineWith("down", "down"), lastSeenAt: since };
    expect(readBanners(down)[0]?.message).toBe("The hub on down. Last seen 1 Dec 2026, 11:50.");
    // Only for that condition: an agent whose certificate is refused does answer.
    const rejected = { ...machineWith("certificateRejected", "down"), lastSeenAt: since };
    expect(readBanners(rejected)[0]?.message).toBe("The hub on certificateRejected.");
    const neverSeen = { ...machineWith("down", "down"), lastSeenAt: undefined };
    expect(readBanners(neverSeen)[0]?.message).toBe("The hub on down.");
  });

  it.each(["certificateRejected", "incompatible"])("say that a reinstall fixes %s", (code) => {
    expect(readBanners(machineWith(code, "down"))[0]?.detail).toContain(
      "issue a new token in Settings",
    );
  });

  // m2/backup AC 14: a host's page says why its agent is refused after a restore, and what to do.
  it("say what to do about a certificate from after the restore, or of another host", () => {
    expect(readBanners(machineWith("certificateNewerThanRestore", "down"))[0]?.detail).toBe(
      "The agent got it after the time that the hub was restored to, so the hub refuses it. Issue a new token in Settings and run the new command on the host.",
    );
    const other = readBanners(machineWith("certificateOfOtherMachine", "down"))[0]?.detail;
    expect(other).toBe("To fix this, check the address and the port in Settings.");
  });

  it("say it for a host that's down only after a failed update", () => {
    const down = machineWith("down", "down");
    expect(readBanners(down)[0]?.detail).toBeUndefined();
    const update = { state: "failed", targetVersion: "v0.3.0", failureReason: "timeout" };
    const detail = readBanners({ ...down, update })[0]?.detail;
    expect(detail).toContain("issue a new token in Settings");
    // That the update failed is its own banner's to say.
    expect(detail).not.toMatch(/update|failed/);
  });

  it("have what a newer hub reports, unless it's informational", () => {
    expect(readBanners(machineWith("onFire", "critical"))).toMatchObject([
      { code: "onFire", severity: "critical", message: "The hub on onFire." },
    ]);
    expect(readBanners(machineWith("onFire", "apocalyptic"))).toMatchObject([
      { severity: "warning" },
    ]);
    expect(readBanners(machineWith("resting", "informational"))).toEqual([]);
    expect(readBanners(machineWith("toString", "warning"))).toHaveLength(1);
  });

  it("can be told apart when a newer hub repeats a code, or leaves it out", () => {
    const repeated = { code: "onFire", severity: "critical", reason: "Fire." };
    const nameless = { severity: "warning", reason: "Something." };
    const conditions = [repeated, repeated, nameless, nameless];
    const keys = readBanners({ conditions }).map(({ key }) => key);
    expect(new Set(keys).size).toBe(4);
  });

  it("are none for a machine that has no list of conditions", () => {
    for (const machine of [undefined, {}, { conditions: "down" }, { conditions: null }])
      expect(readBanners(machine)).toEqual([]);
  });
});

describe("the reason beside the state", () => {
  const meters = new Set<string>(["memoryHigh", "diskHigh", "temperatureHigh", "moreMetersHigh"]);

  it.each(Object.entries(Expected))("for %s", (code, [severity]) => {
    const machine = machineWith(code, severity);
    expect(reasonBesideState(machine, readHost(machine))).toBe(
      meters.has(code) ? `The hub on ${code}.` : undefined,
    );
  });

  it("says that this page doesn't know the state", () => {
    const machine = { ...machineWith("down", "down"), health: "apocalyptic" };
    expect(reasonBesideState(machine, readHost(machine))).toContain("Reload the page.");
  });
});
