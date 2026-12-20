import { describe, expect, it } from "vitest";

import type { Unit } from "../../api/screen.gen";
import { formatAxisValue } from "../../screens/values";
import { valueAxis } from "./valueAxis";

const Kibibyte = 1024;
const Mebibyte = 1024 ** 2;
const Gibibyte = 1024 ** 3;

function labels(lowest: number, highest: number, unit: Unit): string[] {
  const texts: string[] = [];
  for (const tick of valueAxis([lowest, highest], unit).ticks)
    texts.push(formatAxisValue(tick, unit));
  return texts;
}

// m1/host-screens AC-9: a byte axis has steps that are round in the unit shown.
describe("valueAxis", () => {
  it.each([
    [17 * Gibibyte, ["0 B", "5 GiB", "10 GiB", "15 GiB", "20 GiB"]],
    [1.2 * Mebibyte, ["0 B", "512 KiB", "1 MiB", "1.5 MiB"]],
    [900 * Kibibyte, ["0 B", "200 KiB", "400 KiB", "600 KiB", "800 KiB", "1000 KiB"]],
    [3, ["0 B", "1 B", "2 B", "3 B"]],
  ])("steps to %d bytes in round binary amounts", (highest, wanted) => {
    expect(labels(0, highest, "bytes")).toEqual(wanted);
  });

  it("steps from zero both ways for a mirrored pair, and ends on a step", () => {
    const { domain, ticks } = valueAxis([-0.7 * Mebibyte, 1.1 * Mebibyte], "bytesPerSecond");
    expect(domain).toEqual([-1 * Mebibyte, 1.5 * Mebibyte]);
    expect(ticks).toContain(0);
    expect(ticks).toHaveLength(6);
  });

  it("has at most five steps, each shown exactly, for any amount", () => {
    for (let highest = 1; highest < 600 * 1024 ** 5; highest *= 1.37) {
      const { domain, ticks } = valueAxis([0, highest], "bytes");
      expect(domain[1]).toBeGreaterThanOrEqual(highest);
      expect(ticks.length).toBeLessThanOrEqual(6);
      for (const tick of ticks) {
        const [amount, unit] = formatAxisValue(tick, "bytes").split(" ");
        const power = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"].indexOf(unit ?? "");
        expect(Number(amount) * 1024 ** power).toBe(tick);
      }
    }
  });

  // Values come from agents, and sums of them can be infinite.
  it("ends for an amount no unit fits", () => {
    expect(valueAxis([0, Number.MAX_VALUE], "bytes").ticks.length).toBeGreaterThan(0);
    expect(() => valueAxis([0, Infinity], "bytes")).not.toThrow();
  });

  // m1/host-screens AC-9: parts add up to the whole but for a rounding error.
  it("doesn't take a step past 100% for a rounding error", () => {
    expect(labels(0, 1.0000000000000002, "ratio").at(-1)).toBe("100%");
    expect(labels(0, 1.001, "ratio").at(-1)).toBe("120%");
  });

  it("steps other units in decimal", () => {
    expect(labels(0, 0.94, "ratio")).toEqual(["0%", "20%", "40%", "60%", "80%", "100%"]);
  });
});
