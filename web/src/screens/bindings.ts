import type { MachineSource, OperationParameters, Panel, ParameterSource } from "../api/screen.gen";
import type { CapabilityRequest, OperationRequest } from "./dataSources";
import { DefaultRange, type MetricsRange } from "./metrics";

/** The page's route parameters, as Vue Router gives them. */
export type RouteParameters = Record<string, string | string[] | undefined>;

/**
 * What a panel's binding resolved to on this page: a request to make on load,
 * an action to run on demand, nothing, or the reason it can't be resolved
 * (a route parameter the page doesn't have).
 */
export type ResolvedBinding =
  | { kind: "none" }
  | {
      kind: "api";
      request: OperationRequest;
      pointer: string;
      /** How long after each answer to fetch again; not by itself when absent. */
      refetchIntervalMilliseconds?: number;
    }
  | {
      kind: "metrics";
      machineId: string;
      series: string[];
      labels: Record<string, string>;
      range: MetricsRange;
    }
  | { kind: "capability"; request: Omit<CapabilityRequest, "input"> }
  | { kind: "unresolved"; reason: string };

/** A source's value, or the route parameter it needs that the page lacks. */
export type SourceValue = { value: string } | { missing: string };

/**
 * Route values that would climb the hub's paths once a request puts them in
 * a path ("/api/v1/screens/.." is "/api/v1/"): read as missing.
 */
const PathSegmentsThatMove = new Set([".", ".."]);

/**
 * Resolves where a parameter or machine comes from against the page's route:
 * a fixed value, or the route parameter it names. A route parameter that's
 * missing, empty, "." or ".." comes back as `missing`, naming it.
 */
export function resolveSource(
  source: ParameterSource | MachineSource,
  route: RouteParameters,
): SourceValue {
  if ("value" in source) return { value: source.value };
  const value = route[source.route];
  if (typeof value !== "string" || value === "" || PathSegmentsThatMove.has(value))
    return { missing: source.route };

  return { value };
}

/**
 * Resolves an operation's parameters against the page's route, or names the
 * first route parameter they need that the page lacks.
 */
export function resolveParameters(
  sources: OperationParameters,
  route: RouteParameters,
): { parameters: Record<string, string> } | { missing: string } {
  const parameters: Record<string, string> = {};
  for (const [name, source] of Object.entries(sources)) {
    const resolved = resolveSource(source, route);
    if ("missing" in resolved) return resolved;
    parameters[name] = resolved.value;
  }
  return { parameters };
}

function unresolvedFor(name: string): ResolvedBinding {
  return {
    kind: "unresolved",
    reason: `This page's address has no ${name}, which the panel needs.`,
  };
}

/**
 * Resolves a panel's binding against the page's route: parameters and
 * machines named by route parameter take the route's value. A panel with no
 * binding resolves to none; one needing a route parameter the page lacks
 * (or whose value is "." or "..") resolves to the reason, which the panel
 * shows as its error. `pickedRange` is the one of the section's range picker,
 * if it has one, which decides the range of every metrics binding.
 */
export function resolveBinding(
  panel: Panel,
  route: RouteParameters,
  pickedRange?: MetricsRange,
): ResolvedBinding {
  const binding = panel.binding;
  if (binding === undefined) return { kind: "none" };
  switch (binding.kind) {
    case "api": {
      const resolved = resolveParameters(binding.parameters ?? {}, route);
      if ("missing" in resolved) return unresolvedFor(resolved.missing);
      return {
        kind: "api",
        request: { operation: binding.operation, parameters: resolved.parameters },
        pointer: binding.pointer ?? "",
        refetchIntervalMilliseconds:
          binding.refetchIntervalSeconds === undefined
            ? undefined
            : binding.refetchIntervalSeconds * 1000,
      };
    }
    case "metrics": {
      const machine = resolveSource(binding.machine, route);
      if ("missing" in machine) return unresolvedFor(machine.missing);
      return {
        kind: "metrics",
        machineId: machine.value,
        series: [...binding.series],
        labels: { ...binding.labels },
        range: pickedRange ?? binding.range ?? DefaultRange,
      };
    }
    case "capability": {
      const machine = resolveSource(binding.machine, route);
      if ("missing" in machine) return unresolvedFor(machine.missing);
      return {
        kind: "capability",
        request: {
          panelId: panel.id,
          module: binding.module,
          capability: binding.capability,
          machineId: machine.value,
        },
      };
    }
    case "moduleEvents": {
      const machine = resolveSource(binding.machine, route);
      if ("missing" in machine) return unresolvedFor(machine.missing);
      const parameters: Record<string, string> = { id: machine.value, module: binding.module };
      if (binding.event !== undefined) parameters.event = binding.event;
      return {
        kind: "api",
        request: { operation: "listModuleEvents", parameters },
        pointer: "/events",
      };
    }
  }
}
