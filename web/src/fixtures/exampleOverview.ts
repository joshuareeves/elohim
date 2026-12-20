import type { components } from "../api/openapi.gen";
import { exampleFleet } from "./exampleMachines";

type Overview = components["schemas"]["Overview"];
type MachineReference = components["schemas"]["MachineReference"];
type Problem = components["schemas"]["MachineProblem"];
type ChipColor = components["schemas"]["ChipColor"];

// The hosts of exampleFleet that the overview points at, each with a chip of its own.
const ChipColors: Record<string, ChipColor> = {
  birch: "violet",
  cedar: "pink",
  fir: "teal",
  hawthorn: "orchid",
  ironwood: "mint",
  juniper: "magenta",
};

/** The reference to the host of `exampleFleet` whose name begins with `name`. */
function referenceTo(name: string): MachineReference {
  for (const { id, displayName } of exampleFleet) {
    if (displayName.startsWith(name))
      return { id, displayName, chipColor: ChipColors[name] ?? "aqua" };
  }

  throw new Error(`the example fleet has no host ${name}`);
}

function problem(
  name: string,
  severity: "down" | "critical" | "warning",
  code: Problem["condition"]["code"],
  reason: string,
): Problem {
  return { machine: referenceTo(name), condition: { code, severity, reason } };
}

/** The overview of `exampleFleet`, as the hub would sum it up: with problems of every severity. */
export const exampleOverview: Overview = {
  counts: { total: 11, down: 1, critical: 3, warning: 4, informational: 3, healthy: 2 },
  needsAttention: [
    problem("birch", "down", "down", "The agent doesn't answer the hub."),
    problem("cedar", "critical", "diskHigh", "/var 93% full"),
    problem(
      "fir",
      "critical",
      "noMetrics",
      "The agent is connected, but no metrics arrive from it.",
    ),
    problem(
      "juniper",
      "critical",
      "temperatureHigh",
      "nct6791 a-sensor-with-an-unusually-long… at 96 °C",
    ),
    problem("cedar", "warning", "memoryHigh", "Memory 91% used"),
    problem("cedar", "warning", "temperatureHigh", "drivetemp sdb at 71 °C"),
    problem("cedar", "warning", "moreMetersHigh", "4 more meters past their thresholds"),
    problem("hawthorn", "warning", "clockSkewed", "The host's clock is too far off the hub's."),
    problem("ironwood", "warning", "updateFailed", "The last update of the agent failed."),
    problem("juniper", "warning", "diskHigh", "/srv/containers/volumes/a-volume-with-a… 84% full"),
  ],
  hotSpots: {
    cpu: { machine: referenceTo("juniper"), meter: { value: 0.99, state: "healthy" } },
    disk: {
      machine: referenceTo("cedar"),
      meter: { value: 0.934, state: "critical", name: "/var" },
    },
    temperature: {
      machine: referenceTo("juniper"),
      meter: {
        value: 96,
        state: "critical",
        name: "nct6791 a-sensor-with-an-unusually-long-label",
      },
    },
  },
  metricsUnavailable: false,
};

/** The overview of a hub without hosts. */
export const EmptyOverview: Overview = {
  counts: { total: 0, down: 0, critical: 0, warning: 0, informational: 0, healthy: 0 },
  needsAttention: [],
  hotSpots: {},
  metricsUnavailable: false,
};
