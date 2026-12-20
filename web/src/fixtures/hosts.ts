import type { components } from "../api/openapi.gen";
import {
  type MetricsHistory,
  type MetricsPoint,
  SampleIntervalMilliseconds,
} from "../screens/metrics";
import { exampleMachine, Gibibyte } from "./exampleMachines";
import { fixtureEnd, syntheticPoints } from "./metricSeries";

type Machine = components["schemas"]["Machine"];
type Condition = components["schemas"]["MachineCondition"];

/** The made-up hosts: a server with 32 threads and much of everything, a Raspberry Pi with one sensor, and a Windows PC without what Windows doesn't have. */
export type FixtureHost = "server" | "raspberryPi" | "windows";

/** A series a fixture host sends: its typical level, and how its values move around it. */
interface FixtureSeries {
  name: string;
  labels: Record<string, string>;
  level: number;
  /** How far it moves, as a part of its level. */
  movement: number;
  ceiling?: number;
  /** When its last point was, if that isn't now. */
  end?: number;
}

const MinuteMilliseconds = 60_000;

interface HostShape {
  cores: number;
  cpu: number;
  /** The CPU's time by state, as the host's system names them. */
  states: [state: string, ratio: number][];
  load?: [oneMinute: number, fiveMinutes: number, fifteenMinutes: number];
  /** In bytes; cached is missing on Windows. */
  memory: { used: number; cached?: number; total: number };
  swap: { used: number; total: number };
  /** Used and total bytes, and when a disk that isn't there any more was last seen. */
  mounts: [mount: string, used: number, total: number, lastSeen?: number][];
  devices: [device: string, read: number, write: number][];
  /** Those that are physical count in the totals. */
  interfaces: [name: string, receive: number, transmit: number, isPhysical: boolean][];
  sensors: [sensor: string, celsius: number, high?: number, critical?: number][];
}

const HostShapes: Record<FixtureHost, HostShape> = {
  server: {
    cores: 32,
    cpu: 0.34,
    states: [
      ["idle", 0.66],
      ["iowait", 0.04],
      ["irq", 0.002],
      ["nice", 0.006],
      ["softirq", 0.012],
      ["steal", 0.001],
      ["system", 0.07],
      ["user", 0.21],
    ],
    load: [9.4, 7.8, 6.1],
    memory: { used: 79.2 * Gibibyte, cached: 34 * Gibibyte, total: 125.6 * Gibibyte },
    swap: { used: 0.6 * Gibibyte, total: 8 * Gibibyte },
    mounts: [
      ["/var", 111.8 * Gibibyte, 120 * Gibibyte],
      ["/", 42 * Gibibyte, 94 * Gibibyte],
      ["/boot/efi", 0.006 * Gibibyte, 0.5 * Gibibyte],
      ["/srv/media", 9_050 * Gibibyte, 11_000 * Gibibyte],
      [
        "/srv/backups/machines/server1/snapshots/weekly/verified-copies-of-the-media-library",
        1_900 * Gibibyte,
        3_600 * Gibibyte,
      ],
      ["/mnt/usb backup", 570 * Gibibyte, 870 * Gibibyte, fixtureEnd - 25 * MinuteMilliseconds],
    ],
    devices: [
      ["nvme0n1", 5_200_000, 9_400_000],
      ["nvme1n1", 4_100_000, 3_300_000],
      ["sda", 2_600_000, 900_000],
      ["sdb", 1_900_000, 800_000],
    ],
    interfaces: [
      ["bond0", 11_000_000, 4_200_000, false],
      ["eno1", 6_300_000, 2_400_000, true],
      ["eno2", 4_700_000, 1_800_000, true],
      ["bond0.20", 3_100_000, 1_300_000, false],
      ["bond0.30", 2_000_000, 600_000, false],
      ["enp65s0f0np0", 900_000, 300_000, true],
      ["enp65s0f1np1", 200_000, 90_000, true],
    ],
    sensors: [
      ["k10temp_tctl", 71],
      ["k10temp_tccd1", 64],
      ["k10temp_tccd3", 66],
      ["k10temp_tccd5", 61],
      ["k10temp_tccd7", 59],
      ["nvme_composite", 52, 82, 85],
      ["nvme_composite_2", 47, 82, 85],
      ["drivetemp", 38, 60, 70],
      ["drivetemp_2", 40, 60, 70],
      // High above critical: the wrong way around.
      ["i350bb_loc1", 56, 120, 110],
      ["nct6791_systin", 33],
      ["nct6791_cputin", 44, 80],
    ],
  },
  raspberryPi: {
    cores: 4,
    cpu: 0.06,
    states: [
      ["idle", 0.94],
      ["iowait", 0.003],
      ["softirq", 0.004],
      ["system", 0.018],
      ["user", 0.035],
    ],
    load: [0.21, 0.14, 0.09],
    memory: { used: 0.49 * Gibibyte, cached: 1.23 * Gibibyte, total: 3.7 * Gibibyte },
    swap: { used: 0, total: 0 },
    mounts: [
      ["/", 5.9 * Gibibyte, 27.5 * Gibibyte],
      ["/boot/firmware", 0.08 * Gibibyte, 0.5 * Gibibyte],
    ],
    devices: [["mmcblk0", 21_000, 54_000]],
    interfaces: [
      ["eth0", 13_000, 4_000, true],
      ["wlan0", 0, 0, true],
    ],
    sensors: [["cpu_thermal", 48, undefined, 90]],
  },
  windows: {
    cores: 12,
    cpu: 0.18,
    states: [
      ["dpc", 0.004],
      ["idle", 0.82],
      ["interrupt", 0.003],
      ["privileged", 0.05],
      ["user", 0.12],
    ],
    memory: { used: 29.4 * Gibibyte, total: 31.8 * Gibibyte },
    swap: { used: 1.1 * Gibibyte, total: 4.8 * Gibibyte },
    mounts: [
      ["C:\\", 404.5 * Gibibyte, 475 * Gibibyte],
      ["D:\\", 1_210 * Gibibyte, 1_863 * Gibibyte],
    ],
    devices: [
      ["PhysicalDrive0", 420_000, 830_000],
      ["PhysicalDrive1", 60_000, 12_000],
    ],
    interfaces: [["Ethernet", 310_000, 45_000, true]],
    sensors: [],
  },
};

function series(
  name: string,
  labels: Record<string, string>,
  level: number,
  movement: number,
  extra: Pick<FixtureSeries, "ceiling" | "end"> = {},
): FixtureSeries {
  return { name: `core.${name}`, labels, level, movement, ...extra };
}

function seriesOf(shape: HostShape): FixtureSeries[] {
  const all = [series("cpu_usage_ratio", {}, shape.cpu, 0.35, { ceiling: 1 })];
  for (const [state, ratio] of shape.states)
    all.push(series("cpu_time_ratio", { state }, ratio, 0.2, { ceiling: 1 }));
  for (let core = 0; core < shape.cores; core += 1) {
    const level = core % 7 === 3 ? Math.min(0.9, shape.cpu * 2 - core * 0.01) : shape.cpu * 0.7;
    all.push(series("cpu_core_usage_ratio", { core: String(core) }, level, 0.4, { ceiling: 1 }));
  }
  for (const [windowIndex, window] of ["1m", "5m", "15m"].entries()) {
    const load = shape.load?.[windowIndex];
    if (load !== undefined)
      all.push(series("load_average", { window }, load, 0.25 / (windowIndex + 1)));
  }
  all.push(
    series("memory_used_bytes", {}, shape.memory.used, 0.03, { ceiling: shape.memory.total }),
  );
  if (shape.memory.cached !== undefined)
    all.push(series("memory_cached_bytes", {}, shape.memory.cached, 0.05));
  all.push(series("memory_total_bytes", {}, shape.memory.total, 0));
  all.push(series("swap_used_bytes", {}, shape.swap.used, 0.02));
  all.push(series("swap_total_bytes", {}, shape.swap.total, 0));
  for (const [mount, used, total, lastSeen] of shape.mounts) {
    all.push(series("disk_used_bytes", { mount }, used, 0.004, { end: lastSeen }));
    all.push(series("disk_total_bytes", { mount }, total, 0, { end: lastSeen }));
  }
  let [totalRead, totalWrite, totalReceive, totalTransmit] = [0, 0, 0, 0];
  for (const [device, read, write] of shape.devices) {
    totalRead += read;
    totalWrite += write;
    all.push(series("disk_read_bytes_per_second", { device }, read, 0.5));
    all.push(series("disk_write_bytes_per_second", { device }, write, 0.5));
  }
  for (const [name, receive, transmit, isPhysical] of shape.interfaces) {
    if (isPhysical) {
      totalReceive += receive;
      totalTransmit += transmit;
    }
    all.push(series("network_receive_bytes_per_second", { interface: name }, receive, 0.4));
    all.push(series("network_transmit_bytes_per_second", { interface: name }, transmit, 0.4));
  }
  all.push(series("disk_read_total_bytes_per_second", {}, totalRead, 0.5));
  all.push(series("disk_write_total_bytes_per_second", {}, totalWrite, 0.5));
  all.push(series("network_receive_total_bytes_per_second", {}, totalReceive, 0.4));
  all.push(series("network_transmit_total_bytes_per_second", {}, totalTransmit, 0.4));
  for (const [sensor, celsius, high, critical] of shape.sensors) {
    all.push(series("temperature_celsius", { sensor }, celsius, 0.06));
    if (high !== undefined) all.push(series("temperature_high_celsius", { sensor }, high, 0));
    if (critical !== undefined)
      all.push(series("temperature_critical_celsius", { sensor }, critical, 0));
  }
  return all;
}

/** What a metrics query asks for, as the hub's operation takes it. */
export interface FixtureQuery {
  /** With its namespace. */
  name: string;
  from: number;
  to: number;
  points: number;
}

// Free memory is what the other parts leave, at every moment.
function freeMemory(host: FixtureHost, query: FixtureQuery): MetricsPoint[] {
  const answers: MetricsPoint[][] = [];
  for (const part of ["used", "cached"]) {
    const history = hostHistory(host, { ...query, name: `core.memory_${part}_bytes` });
    answers.push(history.series[0]?.points ?? []);
  }
  const [used = [], cached = []] = answers;
  const points: MetricsPoint[] = [];
  for (const [pointIndex, [time, average]] of used.entries()) {
    const free = HostShapes[host].memory.total - average - (cached[pointIndex]?.[1] ?? 0);
    points.push([time, free, free, free]);
  }
  return points;
}

/**
 * A fixture host's answer to a metrics query, in the hub's shape and the same
 * on every run. Its data ends at `fixtureEnd`, so set the clock there, and on
 * the values that `fixtureMachines` has as the current ones.
 */
export function hostHistory(host: FixtureHost, query: FixtureQuery): MetricsHistory {
  const span = query.to - query.from;
  const pointIntervalMilliseconds = Math.max(SampleIntervalMilliseconds, span / query.points);
  if (query.name === "core.memory_free_bytes") {
    const free = { name: query.name, labels: {}, points: freeMemory(host, query) };
    return { pointIntervalMilliseconds, series: [free] };
  }

  const answered: MetricsHistory["series"] = [];
  for (const [seriesIndex, shape] of seriesOf(HostShapes[host]).entries()) {
    if (shape.name !== query.name) continue;
    const points: MetricsPoint[] = [];
    const generated = syntheticPoints({
      count: Math.floor(span / pointIntervalMilliseconds),
      stepMilliseconds: pointIntervalMilliseconds,
      base: shape.level,
      swing: (shape.level * shape.movement) / 2,
      spread: shape.level * shape.movement,
      ceiling: shape.ceiling,
      seed: 1000 + seriesIndex,
    });
    const isMerged = pointIntervalMilliseconds > SampleIntervalMilliseconds;
    for (const [time, average, minimum, maximum] of generated) {
      if (time < query.from || time > (shape.end ?? query.to)) continue;
      // It ends on the current value, which the page shows beside it.
      const value = time === fixtureEnd ? shape.level : average;
      points.push(
        isMerged
          ? [time, value, Math.min(value, minimum), Math.max(value, maximum)]
          : [time, value, value, value],
      );
    }

    if (points.length > 0) answered.push({ name: shape.name, labels: shape.labels, points });
  }
  return { pointIntervalMilliseconds, series: answered };
}

const FullDisk: Condition = { code: "diskHigh", severity: "critical", reason: "/var 93% full" };
const FullMemory: Condition = {
  code: "memoryHigh",
  severity: "warning",
  reason: "Memory 92% used",
};

/** The fixture hosts as `getMachine` answers them, by ID. */
export const fixtureMachines: Record<FixtureHost, Machine> = {
  server: exampleMachine({
    agent: {
      version: "v0.3.0",
      os: "linux",
      osVersion: "13",
      osId: "debian",
      architecture: "amd64",
      hostname: "server1",
      hardwareModel: "Example Rack Server R2",
      cpuModel: "AMD EPYC 7302P 16-Core Processor",
      cpuCoreCount: 32,
    },
    id: "server",
    displayName: "server1",
    address: "server1.example",
    chipColor: "violet",
    icon: "linuxServer",
    health: "critical",
    healthCause: FullDisk,
    conditions: [
      FullDisk,
      { code: "diskHigh", severity: "warning", reason: "/srv/media 82% full" },
    ],
    uptimeSeconds: 4_060_800,
    totalMemoryBytes: 125.6 * Gibibyte,
    meters: {
      cpu: { value: 0.34, state: "healthy" },
      memory: { value: 0.63, state: "healthy" },
      disk: { value: 0.93, state: "critical", name: "/var" },
      temperature: { value: 71, state: "healthy", name: "k10temp_tctl" },
    },
  }),
  raspberryPi: exampleMachine({
    agent: {
      version: "v0.3.0",
      os: "linux",
      osVersion: "13",
      osId: "raspbian",
      architecture: "arm64",
      hostname: "pi1",
      hardwareModel: "Raspberry Pi 4 Model B Rev 1.4",
      cpuCoreCount: 4,
    },
    id: "raspberryPi",
    displayName: "pi1",
    address: "pi1.example",
    chipColor: "pink",
    icon: "raspberryPi",
    guessedIcon: "raspberryPi",
    uptimeSeconds: 86_415,
    totalMemoryBytes: 3.7 * Gibibyte,
    meters: {
      cpu: { value: 0.06, state: "healthy" },
      memory: { value: 0.13, state: "healthy" },
      disk: { value: 0.21, state: "healthy", name: "/" },
      temperature: { value: 48, state: "healthy", name: "cpu_thermal" },
    },
  }),
  windows: exampleMachine({
    platform: "windows",
    agent: {
      version: "v0.3.0",
      os: "windows",
      osVersion: "10.0.26100",
      architecture: "amd64",
      hostname: "DESKTOP1",
      hardwareModel: "Example Desktop Tower",
      cpuModel: "AMD Ryzen 5 5600X 6-Core Processor",
      cpuCoreCount: 12,
    },
    id: "windows",
    displayName: "desktop1",
    address: "desktop1.example",
    chipColor: "teal",
    icon: "windows",
    guessedIcon: "windows",
    health: "warning",
    healthCause: FullMemory,
    conditions: [FullMemory, { code: "diskHigh", severity: "warning", reason: "C:\\ 85% full" }],
    uptimeSeconds: 26_000,
    totalMemoryBytes: 31.8 * Gibibyte,
    meters: {
      cpu: { value: 0.18, state: "healthy" },
      memory: { value: 0.92, state: "warning" },
      disk: { value: 0.85, state: "warning", name: "C:\\" },
    },
  }),
};
