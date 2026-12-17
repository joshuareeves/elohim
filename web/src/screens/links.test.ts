import { describe, expect, it } from "vitest";

import { itemLinkPath } from "./links";

describe("itemLinkPath", () => {
  const link = { path: "/hosts/{id}/settings", parameters: { id: "/machineId" } };

  it("fills placeholders from the item", () => {
    expect(itemLinkPath(link, { machineId: "nas" })).toBe("/hosts/nas/settings");
  });

  // A value from the API can't add path segments, a query or another origin.
  it("percent-encodes values", () => {
    expect(itemLinkPath(link, { machineId: "../../admin?x=1" })).toBe(
      "/hosts/..%2F..%2Fadmin%3Fx%3D1/settings",
    );
    expect(itemLinkPath(link, { machineId: "//evil.example" })).toBe(
      "/hosts/%2F%2Fevil.example/settings",
    );
  });

  it("gives no link when a value is missing", () => {
    expect(itemLinkPath(link, {})).toBeUndefined();
    expect(itemLinkPath(link, { machineId: "" })).toBeUndefined();
    // Security review X2: "/hosts/../settings" would be "/settings".
    expect(itemLinkPath(link, { machineId: ".." })).toBeUndefined();
    expect(itemLinkPath(link, { machineId: "." })).toBeUndefined();
    expect(itemLinkPath(link, { machineId: "..." })).toBe("/hosts/.../settings");
    expect(itemLinkPath({ path: "/hosts/{id}", parameters: {} }, { id: "nas" })).toBeUndefined();
  });
});
