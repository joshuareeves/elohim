import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

import { updateFailureText, UpdateFailureTexts } from "./updateFailures";

// Spec m1/host-screens, AC-8: the reasons of a failed update. The table's type
// is the API's list of codes, so a new one fails the type check.
describe("why an update failed", () => {
  it("has whole sentences for every code", () => {
    for (const text of Object.values(UpdateFailureTexts)) expect(text).toMatch(/^[A-Z].+\.$/);
  });

  // m2/accounts-and-sessions AC-18: the table there goes by a few words in
  // quotes of what the page says, which lead to one reason each.
  it("has the words by which docs/updating-agents.md explains a reason, in one text each", () => {
    const guide = readFileSync("../docs/updating-agents.md", "utf8");
    const table = /^\| What the page says \|.*\n\|[-|]+\n((?:\|.*\n)+)/m.exec(guide)?.[1] ?? "";
    const explainedReasons: string[] = [];
    for (const row of table.trimEnd().split("\n")) {
      const cell = row.split(" | ")[0] ?? "";
      expect(cell).toMatch(/^\| "[^"]+"(, "[^"]+")*$/);
      for (const [, words = ""] of cell.matchAll(/"([^"]+)"/g)) {
        const reasons: string[] = [];
        for (const [reason, text] of Object.entries(UpdateFailureTexts))
          if (text.includes(words)) reasons.push(reason);
        expect(reasons, `the reasons whose text has "${words}"`).toHaveLength(1);
        explainedReasons.push(...reasons);
      }
    }

    expect(explainedReasons.length).toBeGreaterThan(20);
    expect(new Set(explainedReasons).size).toBe(explainedReasons.length);
    expect(explainedReasons).toContain("redirectRefused");
  });

  it("names the field in Settings for a refused redirect", () => {
    expect(UpdateFailureTexts.redirectRefused).toContain(
      "If it's the right one and uses HTTPS, add it to Redirect servers in Settings → Agent distribution",
    );
  });

  it("reads a code of a newer hub as one that isn't known, and none as nothing", () => {
    expect(updateFailureText("codeOfALaterHub")).toBe(UpdateFailureTexts.other);
    expect(updateFailureText("toString")).toBe(UpdateFailureTexts.other);
    expect(updateFailureText(undefined)).toBeUndefined();
  });
});
