import { describe, expect, it } from "vitest";

import { fittedLabel, labelWidth } from "./labelText";

// m1/host-screens AC-9: names come from agents, and labels have only the room beside the plot.
describe("fittedLabel", () => {
  const name = "abcdefghijklmnopqrstuvwxyz";

  it("leaves a label that fits as it is", () => {
    const whole = `High 60 °C (${name})`;
    expect(fittedLabel({ before: "High 60 °C (", name, after: ")" }, labelWidth(whole))).toBe(
      whole,
    );
  });

  it("keeps as much of the name as fits, at every width", () => {
    // Without its last character only, the name with "…" is as wide as the whole.
    for (let count = 1; count < name.length - 1; count += 1) {
      const fitted = `${name.slice(0, count)}… 80%`;
      const width = labelWidth(fitted);
      expect(fittedLabel({ name, after: " 80%" }, width)).toBe(fitted);
      // Not enough for one more character.
      expect(fittedLabel({ name, after: " 80%" }, width + labelWidth("a") - 1)).toBe(fitted);
    }
  });

  it("keeps one character and what's around the name where nothing fits", () => {
    expect(fittedLabel({ before: "High (", name, after: ")" }, 0)).toBe("High (a…)");
  });

  it("cuts a name that is far too long between whole characters", () => {
    const family = "👨‍👩‍👧";
    const fitted = fittedLabel({ name: family.repeat(1000) }, labelWidth(`${family}${family}…`));
    expect(fitted).toBe(`${family}${family}…`);
  });
});
