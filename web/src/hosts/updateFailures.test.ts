import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

import { updateFailureText, UpdateFailureTexts } from "./updateFailures";

// Spec m1/host-screens, AC-8: the reasons of a failed update. The table's type
// is the API's list of codes, so a new one fails the type check.
describe("why an update failed", () => {
  it("has whole sentences for every code", () => {
    for (const text of Object.values(UpdateFailureTexts)) expect(text).toMatch(/^[A-Z].+\.$/);
  });

  // The page and the table there say the same: what one knows, the other does too.
  it("has every code that docs/updating-agents.md explains", () => {
    const guide = readFileSync("../docs/updating-agents.md", "utf8");
    const explained: string[] = [];
    for (const [, cell = ""] of guide.matchAll(/^\| (`.+?) \|/gm)) {
      for (const [, code = ""] of cell.matchAll(/`(\w+)`/g))
        if (code !== "failureReason") explained.push(code);
    }

    expect(explained.length).toBeGreaterThan(20);
    expect(Object.keys(UpdateFailureTexts)).toEqual(expect.arrayContaining(explained));
  });

  it("reads a code of a newer hub as one that isn't known, and none as nothing", () => {
    expect(updateFailureText("codeOfALaterHub")).toBe(UpdateFailureTexts.other);
    expect(updateFailureText("toString")).toBe(UpdateFailureTexts.other);
    expect(updateFailureText(undefined)).toBeUndefined();
  });
});
