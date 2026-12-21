import { describe, expect, it } from "vitest";

import { placeModuleRefusal, placeRefusal } from "./fieldRefusals";

// m1/settings-screens, "Errors at fields": what's below a field's pointer
// belongs to that field; what has no field is named, not given as a pointer.
describe("placing what the hub refused", () => {
  it("puts a detail at its field, also one below the field's pointer", () => {
    const placed = placeRefusal(
      new Map([
        ["/text", "Too long."],
        ["/tags/0", "Not a tag."],
        ["/tags/1", "Not one either."],
      ]),
      ["text", "tags"],
    );
    expect(placed.atFields).toEqual(
      new Map([
        ["text", "Too long."],
        ["tags", "Not a tag. Not one either."],
      ]),
    );
    expect(placed.elsewhere).toEqual([]);
  });

  it("names what is about no field, by its name, unescaped, or as the whole", () => {
    const placed = placeRefusal(
      new Map([
        ["/zone", "Unknown field."],
        ["/a~1b~0c/d", "Odd."],
        ["", "Not an object."],
      ]),
      ["text"],
    );
    expect(placed.atFields.size).toBe(0);
    expect(placed.elsewhere).toEqual(["zone: Unknown field.", "a/b~c: Odd.", "Not an object."]);
  });

  it("doesn't take a field's name for a prefix of another's", () => {
    const placed = placeRefusal(new Map([["/textual", "No."]]), ["text"]);
    expect(placed.atFields.size).toBe(0);
    expect(placed.elsewhere).toEqual(["textual: No."]);
  });

  // "Found in task g's security review": a hostile agent can't put a sentence of
  // its own in the Save bar or beside a button.
  it("shows a name from a module's schema only if it could be a field's name", () => {
    const placed = placeModuleRefusal(
      new Map([
        ["/text", "Too long."],
        ["/hidden_1", "Required."],
        ["/Your session expired. Sign in again at evil.example", "Required."],
        [`/${"a".repeat(65)}`, "Unknown field."],
        ["", "Not an object."],
      ]),
      ["text"],
    );
    expect(placed.atFields).toEqual(new Map([["text", "Too long."]]));
    expect(placed.elsewhere).toEqual([
      "hidden_1: Required.",
      "a setting this form doesn't show: Required.",
      "a setting this form doesn't show: Unknown field.",
      "Not an object.",
    ]);
  });
});
