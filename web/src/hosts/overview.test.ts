import { describe, expect, it } from "vitest";

import { exampleOverview } from "../fixtures/exampleOverview";
import { readOverview } from "./overview";

// m1/host-screens AC 6: what the Overview makes of the hub's answer, also of
// one that isn't as it should be. Nothing is left out without a word.

const Machine = { id: "example-01", displayName: "aspen", chipColor: "aqua" };

function withProblems(...needsAttention: unknown[]) {
  return readOverview({ ...exampleOverview, needsAttention })?.problems;
}

describe("the problems", () => {
  it("have keys of their own, also where a host has the same condition twice", () => {
    const fullDisk = (reason: string) => ({
      machine: Machine,
      condition: { code: "diskHigh", severity: "critical", reason },
    });
    // Names are cut in the reason, so two disks can have the same one.
    const problems = withProblems(fullDisk("/a… full"), fullDisk("/a… full")) ?? [];
    expect(new Set(problems.map((problem) => problem.key)).size).toBe(2);
    // The percentage changes from one refetch to the next.
    const later = withProblems(fullDisk("/a 91% full"), fullDisk("/a 92% full")) ?? [];
    expect(later.map((problem) => problem.key)).toEqual(problems.map((problem) => problem.key));
  });

  it("are kept when their severity, reason or host can't be read", () => {
    expect(withProblems({ machine: Machine, condition: { severity: "dire" } }, "nonsense")).toEqual(
      [
        expect.objectContaining({
          severity: "warning",
          reason: "This page can't read the reason that the hub gives.",
          host: { name: "aspen", link: "/hosts/example-01", color: Machine.chipColor },
        }),
        expect.objectContaining({
          severity: "warning",
          host: { name: "Unnamed", link: undefined, color: undefined },
        }),
      ],
    );
  });

  it("have temperatures that don't wrap away from their unit", () => {
    const reason = "drivetemp sdb at 71 °C";
    const [problem] =
      withProblems({ machine: Machine, condition: { severity: "warning", reason } }) ?? [];
    expect(problem?.reason).toBe("drivetemp sdb at 71\u00a0°C");
  });
});

describe("a hot spot", () => {
  it("that is there but can't be read is never one without data", () => {
    const cpu = { machine: Machine, meter: { value: 0.5, state: "fine" } };
    const overview = readOverview({ ...exampleOverview, hotSpots: { cpu } });
    expect(overview?.hotSpots).toEqual({
      cpu: "unreadable",
      disk: "noData",
      temperature: "noData",
    });
  });
});

describe("an overview", () => {
  it.each(["total", "down", "critical", "warning", "informational", "healthy"])(
    "that lacks the count %s can't be read",
    (countName) => {
      const counts = { ...exampleOverview.counts, [countName]: undefined };
      expect(readOverview({ ...exampleOverview, counts })).toBeUndefined();
    },
  );
});
