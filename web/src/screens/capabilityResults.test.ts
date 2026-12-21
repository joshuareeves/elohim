import { describe, expect, it } from "vitest";

import {
  answerSummary,
  formatRunDuration,
  resultJson,
  ShownValueCharacters,
  shownResultValues,
} from "./capabilityResults";

// m1/settings-screens, settled before building task c, "The result of a
// capability form", and before f and g, "Results". A module's result is any
// JSON up to 256 KiB, and needn't be what its form declares.
describe("the declared values of a result", () => {
  it("are in the declared order, in words where declared, in their unit, the empty ones left out", () => {
    const shown = shownResultValues(
      [
        { label: "Result", pointer: "/succeeded", valueNames: [{ value: false, name: "Failed" }] },
        { label: "Size", pointer: "/bytes", unit: "bytes" },
        { label: "Count", pointer: "/count" },
        { label: "Missing", pointer: "/missing" },
        { label: "Null", pointer: "/nothing" },
        { label: "Empty", pointer: "/empty" },
        { label: "Flag", pointer: "/flag" },
      ],
      { succeeded: false, bytes: 2048, count: 1024.5, nothing: null, empty: "", flag: true },
    );
    expect(shown).toEqual([
      { label: "Result", text: "Failed", isCut: false },
      { label: "Size", text: "2.0 KiB", isCut: false },
      { label: "Count", text: "1024.5", isCut: false },
      { label: "Flag", text: "true", isCut: false },
    ]);
  });

  // Hostile: a value that isn't what was declared shows as text, never as markup.
  it("show what isn't text or a number as its JSON", () => {
    const shown = shownResultValues(
      [
        { label: "Object", pointer: "/object" },
        { label: "Markup", pointer: "/markup", unit: "bytes" },
      ],
      { object: { "<b>": [1] }, markup: "<img src=x onerror=alert(1)>" },
    );
    expect(shown.map(({ text }) => text)).toEqual(['{"<b>":[1]}', "<img src=x onerror=alert(1)>"]);
  });

  // Hostile: 256 KiB in one string.
  it("are cut after so many characters, never inside one", () => {
    const long = `${"a".repeat(ShownValueCharacters - 1)}😀😀`;
    const [shown] = shownResultValues([{ label: "Long", pointer: "/long" }], { long });
    expect(shown?.isCut).toBe(true);
    expect(Array.from(shown?.text ?? "")).toHaveLength(ShownValueCharacters);
    expect(shown?.text.endsWith("😀")).toBe(true);
    const [fits] = shownResultValues([{ label: "Fits", pointer: "/fits" }], {
      fits: "😀".repeat(ShownValueCharacters),
    });
    expect(fits?.isCut).toBe(false);
  });
});

describe("a result shown as JSON", () => {
  it("is indented, unless it's long", () => {
    expect(resultJson({ count: 1 })).toBe('{\n  "count": 1\n}');
    expect(resultJson("<b>")).toBe('"<b>"');
    const long = { payload: "x".repeat(17 * 1024) };
    expect(resultJson(long)).toBe(JSON.stringify(long));
  });
});

describe("how long a run took", () => {
  it("is in whole milliseconds under a second, else in seconds", () => {
    expect(formatRunDuration(0)).toBe("0 ms");
    expect(formatRunDuration(23)).toBe("23 ms");
    expect(formatRunDuration(999)).toBe("999 ms");
    expect(formatRunDuration(1000)).toBe("1.0 s");
    expect(formatRunDuration(30_000)).toBe("30.0 s");
  });

  it("goes with the size of the result's JSON as the page counts it, in UTF-8", () => {
    expect(answerSummary({ result: { text: "é" }, durationMilliseconds: 23 })).toBe(
      "Answered in 23 ms, 13 B",
    );
    expect(answerSummary({ result: "x".repeat(16 * 1024 - 2), durationMilliseconds: 5 })).toBe(
      "Answered in 5 ms, 16 KiB",
    );
  });
});
