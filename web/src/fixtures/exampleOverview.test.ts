import { describe, expect, it } from "vitest";

import { exampleFleet } from "./exampleMachines";
import { exampleOverview } from "./exampleOverview";

// m1/host-screens AC 6, "The Overview (b)": a host counts under the severity of
// each of its problems, and else by its health. The hub's tests have the rule;
// these keep the two fixtures to it, since what the screens' tests say of
// counts and links rests on them.

describe("the example overview", () => {
  it("counts the hosts of the example fleet, those in progress and healthy by their health", () => {
    const { counts } = exampleOverview;
    expect(counts.total).toBe(exampleFleet.length);
    const counted = { informational: 0, healthy: 0 };
    for (const { health } of exampleFleet)
      if (health === "informational" || health === "healthy") counted[health] += 1;

    expect(counts).toMatchObject(counted);
  });

  it.each(["down", "critical", "warning"] as const)(
    "counts as many hosts as %s as have a row of it",
    (severity) => {
      const hosts = new Set<string>();
      for (const { machine, condition } of exampleOverview.needsAttention)
        if (condition.severity === severity) hosts.add(machine.id);

      expect(exampleOverview.counts[severity]).toBe(hosts.size);
    },
  );

  it("has each problem of the fleet as a row, worst first", () => {
    const rows: string[] = [];
    for (const severity of ["down", "critical", "warning"]) {
      for (const { id, conditions } of exampleFleet) {
        for (const condition of conditions)
          if (condition.severity === severity) rows.push(`${id} ${severity} ${condition.reason}`);
      }
    }

    expect(
      exampleOverview.needsAttention.map(
        ({ machine, condition }) => `${machine.id} ${condition.severity} ${condition.reason}`,
      ),
    ).toEqual(rows);
  });
});

describe("a host of the example fleet", () => {
  it.each(exampleFleet.map((machine) => [machine.displayName, machine] as const))(
    "has the health that the hub gives it: %s",
    (_, { state, health, healthCause, conditions }) => {
      const [worst] = conditions;
      const isHealthy =
        state === "up" && (worst === undefined || worst.severity === "informational");
      expect(healthCause).toEqual(isHealthy ? undefined : worst);
      expect(health).toBe(isHealthy ? "healthy" : worst?.severity);
    },
  );
});
