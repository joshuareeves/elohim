import { describe, expect, it } from "vitest";

import { resolvePointer } from "./pointer";

const ExampleDocument = {
  version: "v0.3.0",
  machines: [{ id: "nas", "a/b": 1, "m~n": 2 }],
  nested: { empty: "" },
};

// AC-8: panels pick fields of their data with JSON pointers (RFC 6901).
describe("resolvePointer", () => {
  it("picks fields and array items", () => {
    expect(resolvePointer(ExampleDocument, "")).toBe(ExampleDocument);
    expect(resolvePointer(ExampleDocument, "/version")).toBe("v0.3.0");
    expect(resolvePointer(ExampleDocument, "/machines/0/id")).toBe("nas");
    expect(resolvePointer(ExampleDocument, "/nested/empty")).toBe("");
  });

  it("unescapes ~1 and ~0 in that order", () => {
    expect(resolvePointer(ExampleDocument, "/machines/0/a~1b")).toBe(1);
    expect(resolvePointer(ExampleDocument, "/machines/0/m~0n")).toBe(2);
    expect(resolvePointer({ "~1": "tilde one" }, "/~01")).toBe("tilde one");
  });

  it("reads anything missing as absent instead of throwing", () => {
    expect(resolvePointer(ExampleDocument, "/missing/deeper")).toBeUndefined();
    expect(resolvePointer(ExampleDocument, "/machines/1")).toBeUndefined();
    expect(resolvePointer(ExampleDocument, "/version/length")).toBeUndefined();
    expect(resolvePointer(null, "/version")).toBeUndefined();
    expect(resolvePointer(ExampleDocument, "version")).toBeUndefined();
  });

  it("takes only plain decimal array indexes", () => {
    expect(resolvePointer(ExampleDocument, "/machines/00")).toBeUndefined();
    expect(resolvePointer(ExampleDocument, "/machines/-")).toBeUndefined();
    expect(resolvePointer(ExampleDocument, "/machines/length")).toBeUndefined();
  });

  // Data comes from the API: a pointer must not reach inherited properties.
  it("follows only the data's own properties", () => {
    expect(resolvePointer({}, "/__proto__")).toBeUndefined();
    expect(resolvePointer({}, "/constructor")).toBeUndefined();
    expect(resolvePointer({ list: [] }, "/list/constructor")).toBeUndefined();
  });
});
