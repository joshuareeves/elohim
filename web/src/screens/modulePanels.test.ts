import { describe, expect, it } from "vitest";

import { moduleIdOf, moduleOfSection, moduleOriginNote } from "./modulePanels";

// m1/settings-screens, settled before building task c: a module's IDs begin
// with its own and "--", which no core ID has.
describe("the module of a served ID", () => {
  it("is what comes before the first --, if that can be a module's ID", () => {
    expect(moduleIdOf("diagnostics--echo")).toBe("diagnostics");
    expect(moduleIdOf("diagnostics--a--b")).toBe("diagnostics");
    expect(moduleIdOf("current-values")).toBeUndefined();
    expect(moduleIdOf("Settings--x")).toBeUndefined();
    expect(moduleIdOf("--x")).toBeUndefined();
    expect(moduleIdOf(`${"a".repeat(33)}--x`)).toBeUndefined();
  });

  it("is that of a section only for a module's own", () => {
    expect(moduleOfSection("diagnostics--section")).toBe("diagnostics");
    expect(moduleOfSection("diagnostics--echo")).toBeUndefined();
    expect(moduleOfSection("overview")).toBeUndefined();
    expect(moduleOfSection(["diagnostics--section"])).toBeUndefined();
    expect(moduleOfSection(undefined)).toBeUndefined();
  });

  it("is named in what its panels say of whose they are", () => {
    expect(moduleOriginNote("settings")).toBe(
      "From the module settings of this host's agent, not from Elohim itself.",
    );
  });
});
