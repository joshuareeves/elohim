import { describe, expect, it } from "vitest";

import type { Panel } from "../api/screen.gen";
import { resolveBinding } from "./bindings";

function panelBoundTo(binding: Panel["binding"]): Panel {
  return { id: "panel", type: "stat", binding, layout: { span: 4 } };
}

// AC-8: a binding resolves against the page's route before it's fetched.
describe("resolveBinding", () => {
  it("fills API parameters from the route and from fixed values, and keeps the pointer", () => {
    const resolved = resolveBinding(
      panelBoundTo({
        kind: "api",
        operation: "getScreen",
        parameters: { id: { route: "screenId" }, verbose: { value: "yes" } },
        pointer: "/title",
      }),
      { screenId: "overview" },
    );
    expect(resolved).toEqual({
      kind: "api",
      request: {
        operation: "getScreen",
        parameters: { id: "overview", verbose: "yes" },
      },
      pointer: "/title",
    });
  });

  // m1/host-screens AC-9 (settled: live updates).
  it("gives an API binding's refetch interval in milliseconds", () => {
    const resolved = resolveBinding(
      panelBoundTo({ kind: "api", operation: "getVersion", refetchIntervalSeconds: 15 }),
      {},
    );
    expect(resolved).toMatchObject({ kind: "api", refetchIntervalMilliseconds: 15_000 });
  });

  it("takes a metrics binding's machine from the route, with the default range", () => {
    const resolved = resolveBinding(
      panelBoundTo({
        kind: "metrics",
        machine: { route: "machineId" },
        series: ["core.cpu_usage_ratio"],
        labels: { cpu: "total" },
      }),
      { machineId: "nas" },
    );
    expect(resolved).toEqual({
      kind: "metrics",
      machineId: "nas",
      series: ["core.cpu_usage_ratio"],
      labels: { cpu: "total" },
      range: "1h",
    });
  });

  // m1/settings-screens AC-2: a module's events are read from the API's list of them.
  it("fetches a module's events of the route's machine", () => {
    const binding: Panel["binding"] = {
      kind: "moduleEvents",
      module: "diagnostics",
      machine: { route: "machineId" },
    };
    const route = { machineId: "nas" };
    expect(resolveBinding(panelBoundTo(binding), route)).toEqual({
      kind: "api",
      request: { operation: "listModuleEvents", parameters: { id: "nas", module: "diagnostics" } },
      pointer: "/events",
    });
    expect(resolveBinding(panelBoundTo({ ...binding, event: "test" }), route)).toMatchObject({
      request: { parameters: { id: "nas", module: "diagnostics", event: "test" } },
    });
    expect(resolveBinding(panelBoundTo(binding), {})).toMatchObject({ kind: "unresolved" });
  });

  it("says which route parameter is missing instead of fetching", () => {
    const binding: Panel["binding"] = {
      kind: "capability",
      module: "diagnostics",
      capability: "echo",
      machine: { route: "machineId" },
    };
    // "." and ".." would climb the hub's paths once in a request path.
    for (const route of [
      {},
      { machineId: "" },
      { machineId: ["a", "b"] },
      { machineId: "." },
      { machineId: ".." },
    ]) {
      expect(resolveBinding(panelBoundTo(binding), route)).toEqual({
        kind: "unresolved",
        reason: "This page's address has no machineId, which the panel needs.",
      });
    }
  });

  it("doesn't put a route's dot segments into an API path", () => {
    const resolved = resolveBinding(
      panelBoundTo({
        kind: "api",
        operation: "getScreen",
        parameters: { id: { route: "screenId" } },
      }),
      { screenId: ".." },
    );
    expect(resolved).toEqual({
      kind: "unresolved",
      reason: "This page's address has no screenId, which the panel needs.",
    });
  });

  it("resolves a panel without a binding to none", () => {
    expect(resolveBinding(panelBoundTo(undefined), {})).toEqual({ kind: "none" });
  });
});
