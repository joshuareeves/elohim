import { describe, expect, it } from "vitest";

import type { Threshold } from "../api/screen.gen";
import { stateOf } from "./meterThresholds";

const Marks: Threshold[] = [
  { value: 0.8, severity: "warning" },
  { value: 0.9, severity: "critical" },
];

// m1/host-screens AC-9: as on the hub, a value that reaches a mark is past it.
describe("stateOf", () => {
  it.each([
    [0, "healthy"],
    [0.799999, "healthy"],
    [0.8, "warning"],
    [0.800001, "warning"],
    [0.899999, "warning"],
    [0.9, "critical"],
    [0.900001, "critical"],
    [1, "critical"],
  ] as const)("is at %d: %s", (value, state) => {
    expect(stateOf(value, Marks)).toBe(state);
    expect(stateOf(value, [...Marks].reverse())).toBe(state);
  });

  it("is critical where both marks are the same", () => {
    const sameMarks: Threshold[] = [
      { value: 0.9, severity: "warning" },
      { value: 0.9, severity: "critical" },
    ];
    expect(stateOf(0.9, sameMarks)).toBe("critical");
    expect(stateOf(0.89, sameMarks)).toBe("healthy");
  });

  it("is healthy without marks", () => {
    expect(stateOf(1, [])).toBe("healthy");
  });
});
