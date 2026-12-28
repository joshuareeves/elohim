import type { components } from "../api/openapi.gen";
import { fixtureEnd } from "./metricSeries";

type Machine = components["schemas"]["Machine"];
type Condition = components["schemas"]["MachineCondition"];

export const Gibibyte = 1024 ** 3;

// The machines are from the moment at which every fixture series ends (fixtureEnd).

const HealthyMachine: Machine = {
  id: "example-01",
  displayName: "aspen",
  address: "192.0.2.21",
  port: 7475,
  platform: "linux",
  chipColor: "aqua",
  icon: "linuxServer",
  guessedIcon: "linuxServer",
  state: "up",
  health: "healthy",
  conditions: [],
  tokenExpiresAt: fixtureEnd - 86_400_000,
  tokenState: "used",
  isAwaitedSinceRestore: false,
  lastSeenAt: fixtureEnd - 12_000,
  clockOffsetMilliseconds: 4,
  clockSkewed: false,
  agent: {
    version: "v0.3.0",
    os: "linux",
    osVersion: "13",
    osId: "debian",
    architecture: "amd64",
    hostname: "aspen",
    hardwareModel: "Intel NUC12",
    cpuModel: "Intel Core i5-1240P",
    cpuCoreCount: 16,
  },
  rejectedBatches: [],
  droppedSamples: [],
  meters: {
    cpu: { value: 0.12, state: "healthy" },
    memory: { value: 0.48, state: "healthy" },
    disk: { value: 0.61, state: "healthy", name: "/" },
    temperature: { value: 47, state: "healthy", name: "coretemp Package id 0" },
  },
  uptimeSeconds: 1_814_400,
  totalMemoryBytes: 32 * Gibibyte,
  metricsUnavailable: false,
};

/** A machine as the API lists it, healthy and complete unless `changes` say otherwise. */
export function exampleMachine(changes: Partial<Machine> = {}): Machine {
  return { ...HealthyMachine, ...changes };
}

/** What a machine has that isn't up, for `cause`: no current values. */
export function notUp(health: Machine["health"], cause: Condition): Partial<Machine> {
  return {
    state: "down",
    health,
    healthCause: cause,
    conditions: [cause],
    meters: {},
    uptimeSeconds: undefined,
  };
}

/** Why a machine whose agent doesn't answer is down. */
export const NoAnswer: Condition = {
  code: "down",
  severity: "down",
  reason: "The agent doesn't answer the hub.",
};
const NoMetrics: Condition = {
  code: "noMetrics",
  severity: "critical",
  reason: "The agent is connected, but no metrics arrive from it.",
  since: fixtureEnd - 600_000,
};
const SkewedClock: Condition = {
  code: "clockSkewed",
  severity: "warning",
  reason: "The host's clock is too far off the hub's.",
};
const FailedUpdate: Condition = {
  code: "updateFailed",
  severity: "warning",
  reason: "The last update of the agent failed.",
  since: fixtureEnd - 3_600_000,
};
const FullDisk: Condition = {
  code: "diskHigh",
  severity: "critical",
  reason: "/var 93% full",
};
const HotSensor: Condition = {
  code: "temperatureHigh",
  severity: "critical",
  reason: "nct6791 a-sensor-with-an-unusually-long… at 96 °C",
};
const Waiting: Condition = {
  code: "waitingForAgent",
  severity: "informational",
  reason: "The hub waits for an agent to enroll with the token.",
};
const Enrolled: Condition = {
  code: "enrolled",
  severity: "informational",
  reason: "The hub issued the agent's certificate and waits for its first answer.",
};
const Updating: Condition = {
  code: "updating",
  severity: "informational",
  reason: "The agent is being updated.",
  since: fixtureEnd - 60_000,
};
const UpdateAvailable: Condition = {
  code: "updateAvailable",
  severity: "informational",
  reason: "The hub can update the agent to its own release.",
};

/** What a machine has before its agent was ever heard from. */
export const NeverConnected: Partial<Machine> = {
  agent: undefined,
  lastSeenAt: undefined,
  clockOffsetMilliseconds: undefined,
  totalMemoryBytes: undefined,
};

/** The zone of the example fleet that faces the internet, as the API's zone. */
export const ExposedZone = {
  id: "exampledmzzoneaaaaaaaaaaaa",
  name: "DMZ",
  exposed: true,
  machineCount: 1,
};

/** The zone of the example fleet that doesn't, as the API's zone. */
export const PlainZone = {
  id: "examplelabzoneaaaaaaaaaaaa",
  name: "Lab",
  exposed: false,
  machineCount: 1,
};

/**
 * A fleet with a machine in every state that Hosts shows, in the order the API
 * lists them: by name. aspen is in the exposed zone and cedar in the plain one.
 */
export const exampleFleet: Machine[] = [
  { ...HealthyMachine, zoneId: ExposedZone.id, zone: { name: "DMZ", exposed: true } },
  {
    ...HealthyMachine,
    id: "example-02",
    displayName: "birch",
    address: "192.0.2.22",
    platform: "docker",
    ...notUp("down", NoAnswer),
    lastSeenAt: fixtureEnd - 7_500_000,
  },
  {
    ...HealthyMachine,
    id: "example-03",
    displayName: "cedar",
    zoneId: PlainZone.id,
    zone: { name: "Lab", exposed: false },
    address: "cedar.example.test",
    platform: "docker",
    icon: "nas",
    iconOverride: "nas",
    agent: {
      version: "v0.3.0",
      os: "linux",
      osVersion: "12",
      osId: "debian",
      architecture: "amd64",
      hostname: "cedar",
      hardwareModel: "Example Storage Server X8",
      cpuModel: "AMD EPYC 3151 4-Core Processor",
      cpuCoreCount: 8,
    },
    health: "critical",
    healthCause: FullDisk,
    conditions: [
      FullDisk,
      { code: "memoryHigh", severity: "warning", reason: "Memory 91% used" },
      { code: "temperatureHigh", severity: "warning", reason: "drivetemp sdb at 71 °C" },
      {
        code: "moreMetersHigh",
        severity: "warning",
        reason: "4 more meters past their thresholds",
      },
    ],
    meters: {
      cpu: { value: 0.07, state: "healthy" },
      memory: { value: 0.91, state: "warning" },
      disk: { value: 0.934, state: "critical", name: "/var" },
      temperature: { value: 71, state: "warning", name: "drivetemp sdb" },
    },
  },
  {
    ...HealthyMachine,
    id: "example-04",
    displayName: "dogwood",
    address: "192.0.2.24",
    platform: "windows",
    icon: "windows",
    guessedIcon: "windows",
    agent: {
      version: "v0.2.1",
      os: "windows",
      osVersion: "10.0.26100",
      architecture: "amd64",
      hostname: "DOGWOOD",
      hardwareModel: "Example Workstation",
      cpuModel: "AMD Ryzen 9 5950X 16-Core Processor",
      cpuCoreCount: 32,
    },
    conditions: [UpdateAvailable],
    meters: {
      cpu: { value: 0.34, state: "healthy" },
      memory: { value: 0.57, state: "healthy" },
      disk: { value: 0.44, state: "healthy", name: "C:" },
    },
    update: { state: "available", targetVersion: "v0.3.0" },
  },
  {
    ...HealthyMachine,
    id: "example-05",
    displayName: "elder",
    address: "2001:db8::25",
    icon: "raspberryPi",
    iconOverride: "raspberryPi",
    ...notUp("informational", Waiting),
    ...NeverConnected,
    state: "awaitingEnrollment",
    tokenExpiresAt: fixtureEnd + 720_000,
    tokenState: "usable",
  },
  {
    ...HealthyMachine,
    id: "example-06",
    displayName: "fir",
    address: "192.0.2.26",
    health: "critical",
    healthCause: NoMetrics,
    conditions: [NoMetrics],
    meters: {},
    uptimeSeconds: undefined,
  },
  {
    ...HealthyMachine,
    id: "example-07",
    displayName: "ginkgo",
    address: "192.0.2.27",
    icon: "raspberryPi",
    guessedIcon: "raspberryPi",
    agent: {
      version: "v0.2.1",
      os: "linux",
      osVersion: "13",
      osId: "raspbian",
      architecture: "arm64",
      hostname: "ginkgo",
      hardwareModel: "Raspberry Pi 4 Model B Rev 1.5",
      cpuCoreCount: 4,
    },
    ...notUp("informational", Updating),
    update: {
      state: "updating",
      targetVersion: "v0.3.0",
      startedAt: fixtureEnd - 60_000,
    },
    totalMemoryBytes: 4 * Gibibyte,
  },
  {
    ...HealthyMachine,
    id: "example-08",
    displayName: "hawthorn",
    address: "192.0.2.28",
    health: "warning",
    healthCause: SkewedClock,
    conditions: [SkewedClock],
  },
  {
    ...HealthyMachine,
    id: "example-09",
    displayName: "ironwood",
    address: "192.0.2.29",
    health: "warning",
    healthCause: FailedUpdate,
    conditions: [FailedUpdate],
    update: {
      state: "failed",
      targetVersion: "v0.3.0",
      startedAt: fixtureEnd - 3_700_000,
      failureReason: "timeout",
    },
  },
  {
    ...HealthyMachine,
    id: "example-10",
    displayName: "juniper-with-a-name-of-as-many-characters-as-the-hub-allows-here",
    address: "a-rather-long-host-name-that-goes-on.and-on.and-on.example.test",
    platform: undefined,
    agent: {
      version: "v0.3.0",
      os: "linux",
      osVersion: "2026.11.0-development-snapshot-with-a-very-long-version-name",
      osId: "exampleos",
      architecture: "amd64",
      hostname: "juniper",
      hardwareModel:
        "Example Manufacturing Company Incorporated Rackmount Storage Server Model 4200-XL-Extended",
      cpuModel: "Example CPU With A Remarkably Long Marketing Name Gold 6542Y @ 2.90GHz",
      cpuCoreCount: 1,
    },
    health: "critical",
    healthCause: HotSensor,
    conditions: [
      HotSensor,
      {
        code: "diskHigh",
        severity: "warning",
        reason: "/srv/containers/volumes/a-volume-with-a… 84% full",
      },
      Updating,
    ],
    meters: {
      cpu: { value: 0.99, state: "healthy" },
      memory: { value: 0.31, state: "healthy" },
      disk: {
        value: 0.84,
        state: "warning",
        name: "/srv/containers/volumes/a-volume-with-a-long-name/_data",
      },
      temperature: {
        value: 96,
        state: "critical",
        name: "nct6791 a-sensor-with-an-unusually-long-label",
      },
    },
    update: {
      state: "updating",
      targetVersion: "v0.3.0",
      startedAt: fixtureEnd - 60_000,
    },
  },
  {
    ...HealthyMachine,
    id: "example-11",
    displayName: "katsura",
    address: "192.0.2.31",
    ...notUp("informational", Enrolled),
    ...NeverConnected,
  },
];
