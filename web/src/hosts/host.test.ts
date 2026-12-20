import { describe, expect, it } from "vitest";

import { exampleMachine, NeverConnected, notUp } from "../fixtures/exampleMachines";
import { hostIdentity, readHost, updateText } from "./host";
import { hostRow } from "./hostRows";

// m1/host-screens AC-5, with the rulings "Both screens" and "Hosts (f1)".

describe("a host's state", () => {
  it("is the hub's health, with the reason of the condition that health comes from", () => {
    const clock = {
      code: "clockSkewed",
      severity: "warning",
      reason: "The host's clock is too far off the hub's.",
    } as const;
    const update = {
      code: "updateAvailable",
      severity: "informational",
      reason: "The hub can update the agent to its own release.",
    } as const;
    const host = readHost(
      exampleMachine({ health: "warning", healthCause: clock, conditions: [clock, update] }),
    );
    expect([host.state, host.stateWord, host.reason]).toEqual(["warning", "Warning", clock.reason]);
    // A healthy host has conditions too, and none is why.
    const healthy = readHost(exampleMachine({ conditions: [update] }));
    expect([healthy.state, healthy.reason]).toEqual(["healthy", undefined]);
  });

  it("has a reason whose temperature doesn't wrap away from its unit", () => {
    const hot = { code: "temperatureHigh", severity: "critical", reason: "nvme at 96 °C" } as const;
    const host = readHost(exampleMachine({ health: "critical", healthCause: hot }));
    expect(host.reason).toBe("nvme at 96\u00a0°C");
  });

  it.each([
    ["waitingForAgent", "Waiting for agent"],
    ["enrolled", "Enrolled"],
    ["updating", "Updating"],
    ["updateAvailable", "In progress"],
  ] as const)("has the words of %s while informational", (code, words) => {
    const cause = { code, severity: "informational", reason: "Because." } as const;
    const host = readHost(exampleMachine(notUp("informational", cause)));
    expect([host.state, host.stateWord]).toEqual(["informational", words]);
  });

  it.each(["off", "resting", "toString", undefined, 3])(
    "is a warning that says so for a health it doesn't know: %s",
    (health) => {
      const host = readHost({ ...exampleMachine(), health });
      expect([host.state, host.stateWord]).toEqual(["warning", "Unknown state"]);
      expect(host.reason).toContain("Reload the page.");
    },
  );
});

describe("a host's hardware line", () => {
  // Non-breaking spaces keep a number and its unit together.
  it("has the model, CPU, cores and memory, as far as they're known", () => {
    const agent = exampleMachine().agent;
    expect(readHost(exampleMachine()).hardware).toBe(
      "Intel NUC12 · Intel Core i5-1240P · 16\u00a0cores · 32\u00a0GiB",
    );
    const sparse = exampleMachine({
      agent: agent && { ...agent, hardwareModel: undefined, cpuModel: undefined, cpuCoreCount: 1 },
      totalMemoryBytes: undefined,
    });
    expect(readHost(sparse).hardware).toBe("1\u00a0core");
  });

  it("is absent without a report, as the OS and the agent's version are", () => {
    const host = readHost(exampleMachine(NeverConnected));
    expect([host.hardware, host.os, host.agentVersion, host.lastSeenAt]).toEqual([
      undefined,
      undefined,
      undefined,
      undefined,
    ]);
  });
});

it("names the distribution, or the system where there's none", () => {
  const agent = exampleMachine().agent;
  if (agent === undefined) throw new Error("the example machine has a report");
  const osOf = (changes: Partial<typeof agent>) =>
    readHost(exampleMachine({ agent: { ...agent, ...changes } })).os;
  expect(osOf({})).toBe("Debian 13");
  expect(osOf({ osVersion: undefined })).toBe("Debian");
  expect(osOf({ os: "windows", osId: undefined, osVersion: "10.0.26100" })).toBe(
    "Windows 10.0.26100",
  );
});

it("says the kind of machine in an icon and in words, and has neither word nor guess for another", () => {
  expect(readHost(exampleMachine({ icon: "raspberryPi" })).kind).toEqual({
    icon: "raspberry-pi",
    name: "Raspberry Pi",
  });
  expect(readHost(exampleMachine({ icon: "linuxServer" })).kind.name).toBe("Linux server");
  expect(readHost(exampleMachine({ icon: "windows" })).kind.name).toBe("Windows");
  expect(readHost(exampleMachine({ icon: "nas" })).kind.name).toBe("NAS");
  expect(readHost({ ...exampleMachine(), icon: "constructor" }).kind).toEqual({ icon: "host" });
});

describe("a host's update", () => {
  const updating = {
    code: "updating",
    severity: "informational",
    reason: "The agent is being updated.",
  } as const;

  function textOf(changes: Parameters<typeof exampleMachine>[0]): string | undefined {
    const { update } = readHost(exampleMachine(changes));
    return update && updateText(update);
  }

  it("is one that is available or goes on, and not one that failed", () => {
    expect(textOf({})).toBeUndefined();
    expect(textOf({ update: { state: "available", targetVersion: "v0.3.0" } })).toBe(
      "Update available",
    );
    expect(textOf({ update: { state: "updating", targetVersion: "v0.3.0" } })).toBe(
      "Updating to v0.3.0",
    );
    expect(textOf({ update: { state: "failed", targetVersion: "v0.3.0" } })).toBeUndefined();
  });

  it("goes on by its condition alone, while the hub hasn't verified its release", () => {
    expect(textOf({ conditions: [updating] })).toBe("Updating");
  });
});

describe("a host's meters", () => {
  it("are absent where a value isn't current or can't be read, never zero or healthy", () => {
    const host = readHost({
      ...exampleMachine(),
      meters: {
        cpu: { value: "0.5", state: "healthy" },
        memory: { value: 0.5, state: "melting" },
        disk: { value: 0.5 },
      },
    });
    expect([host.cpu, host.memory, host.disk, host.temperature]).toEqual([
      undefined,
      undefined,
      undefined,
      undefined,
    ]);
  });
});

describe("the link to a host's page", () => {
  // A value from the API can't add path segments, a query or another origin.
  it.each([
    ["a1b2", "/hosts/a1b2"],
    ["../settings?x", "/hosts/..%2Fsettings%3Fx"],
    ["//evil.example", "/hosts/%2F%2Fevil.example"],
    ["...", "/hosts/..."],
  ])("has the ID %s percent-encoded", (id, link) => {
    expect(readHost(exampleMachine({ id })).link).toBe(link);
  });

  // "/hosts/.." would be "/".
  it.each([[undefined], [""], ["."], [".."]])("isn't there for the ID %j", (id) => {
    expect(hostIdentity({ id, displayName: "aspen" })).toEqual({
      id,
      name: "aspen",
      link: undefined,
    });
  });
});

it("has no ID where the hub gives none, for its row to be keyed by its place", () => {
  const machine = { ...exampleMachine(), id: undefined };
  expect(readHost(machine).id).toBeUndefined();
  expect(hostRow(readHost(machine), 3).id).toBe("host-3");
  expect(hostRow(readHost(exampleMachine()), 3).id).toBe("example-01");
});

it("reads anything at all as a host, and knows nothing of it", () => {
  for (const machine of [null, "nas", 3, [], { agent: "x", meters: 7, conditions: {} }]) {
    const host = readHost(machine);
    expect([host.name, host.state, host.platform, host.link]).toEqual([
      "Unnamed",
      "warning",
      "unknown",
      undefined,
    ]);
  }
});
