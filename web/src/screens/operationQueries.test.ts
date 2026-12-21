import { describe, expect, it } from "vitest";

import { isOperationKeyOf, operationKey } from "./operationQueries";

describe("isOperationKeyOf", () => {
  it("is true for an operation's key on any screen, with any parameters", () => {
    expect(
      isOperationKeyOf(
        operationKey("zone", { operation: "listZones", parameters: {} }),
        "listZones",
      ),
    ).toBe(true);
    expect(
      isOperationKeyOf(
        operationKey("host", { operation: "listZones", parameters: { id: "example" } }),
        "listZones",
      ),
    ).toBe(true);
  });

  it("is false for another operation, and for a key that isn't an operation's", () => {
    expect(
      isOperationKeyOf(operationKey("zone", { operation: "getZone", parameters: {} }), "listZones"),
    ).toBe(false);
    expect(isOperationKeyOf(["screen", "zone", "listZones"], "listZones")).toBe(false);
  });
});
