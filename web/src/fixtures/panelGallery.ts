import type { Screen } from "../api/screen.gen";
import { PanelLoadError, type ScreenDataSources } from "../screens/dataSources";
import type { MetricsSeries } from "../screens/metrics";
import { exampleMachine, notUp } from "./exampleMachines";
import { exampleOverview } from "./exampleOverview";
import { fixtureEnd, syntheticPoints } from "./metricSeries";
import declaration from "./screens/panel-gallery.json";

// Data for the panel gallery's panels (screens/panel-gallery.json), by panel ID. Made up: names, addresses and versions are examples.

// The declaration gives each panel bound to an operation its own ID as this
// parameter: the panels of a screen that ask the same share one request, and the
// gallery's each show something else.
const PanelParameter = "panel";

const apiData = new Map<string, unknown>([
  [
    "problem-banner",
    {
      message: "The release files URL isn't set, so install bundles can't be made.",
      severity: "critical",
    },
  ],
  ["fleet-summary", { total: 7, down: 1, critical: 1, warning: 2, memory: 0.62 }],
  ["cpu-now", { cpu: 0.42 }],
  ["var-disk", { ratio: 0.93, state: "critical", reason: "/var 93% full" }],
  ["agent-version", { version: "v0.3.0" }],
  [
    "hosts",
    [
      {
        id: "nas",
        name: "nas",
        state: "healthy",
        address: "10.0.0.5",
        cpu: 0.12,
        uptime: 1_814_400,
      },
      {
        id: "docker1",
        name: "docker1",
        state: "down",
        reason: "No heartbeat for 12 minutes",
        address: "10.0.0.11",
      },
      {
        id: "pihole",
        name: "pihole",
        state: "warning",
        reason: "Clock 4 minutes behind the hub",
        address: "10.0.0.2",
        cpu: 0.03,
        uptime: 86_400,
      },
      {
        id: "backup",
        name: "backup",
        state: "off",
        reason: "Paused since 3 March",
        address: "10.0.0.8",
      },
    ],
  ],
  [
    "bundle",
    {
      bundle:
        "ELOHIM-BUNDLE-1\nhub: https://hub.example.test:7474\ntoken: example-token-not-real\nexpires: 2026-12-01T12:15:00Z",
    },
  ],
  [
    "host-tiles",
    [
      exampleMachine({
        id: "example-05",
        displayName: "docker1",
        ...notUp("down", {
          code: "down",
          severity: "down",
          reason: "The agent doesn't answer the hub.",
        }),
      }),
      exampleMachine({
        id: "example-03",
        displayName: "nas",
        platform: "docker",
        icon: "nas",
        agent: {
          version: "v0.2.1",
          os: "linux",
          osVersion: "12",
          osId: "debian",
          architecture: "amd64",
          hostname: "nas",
          hardwareModel: "TrueNAS Mini",
          cpuCoreCount: 4,
        },
        meters: {
          cpu: { value: 0.18, state: "healthy" },
          memory: { value: 0.62, state: "healthy" },
          disk: { value: 0.93, state: "critical", name: "/mnt/tank" },
          temperature: { value: 48, state: "healthy", name: "drivetemp sda" },
        },
        update: { state: "available", targetVersion: "v0.3.0" },
      }),
      exampleMachine({
        id: "example-01",
        displayName: "pihole",
        icon: "raspberryPi",
        agent: {
          version: "v0.3.0",
          os: "linux",
          osVersion: "13",
          osId: "debian",
          architecture: "arm64",
          hostname: "pihole",
          hardwareModel: "Raspberry Pi 4",
          cpuCoreCount: 4,
        },
        totalMemoryBytes: 4 * 1024 ** 3,
      }),
    ],
  ],
  ["overview", exampleOverview],
  ["empty-example", []],
]);

function series(
  name: string,
  labels: Record<string, string>,
  points: MetricsSeries["points"],
): MetricsSeries {
  return { name, labels, points };
}

const StepMilliseconds = 30_000;
const PointCount = 120;

const metricsData = new Map<string, MetricsSeries[]>([
  [
    "uptime",
    [
      series(
        "core.uptime_seconds",
        {},
        syntheticPoints({
          count: PointCount,
          stepMilliseconds: StepMilliseconds,
          base: 1_209_600,
          swing: 0,
          spread: 0,
          seed: 1,
        }),
      ),
    ],
  ],
  [
    "cpu",
    [
      series(
        "core.cpu_usage_ratio",
        {},
        syntheticPoints({
          count: PointCount,
          stepMilliseconds: StepMilliseconds,
          base: 0.25,
          swing: 0.1,
          spread: 0.2,
          ceiling: 1,
          spikes: new Map([[80, 0.94]]),
          seed: 2,
        }),
      ),
    ],
  ],
  [
    "network",
    [
      series(
        "core.network_receive_bytes_per_second",
        {},
        syntheticPoints({
          count: PointCount,
          stepMilliseconds: StepMilliseconds,
          base: 2_400_000,
          swing: 900_000,
          spread: 1_200_000,
          seed: 3,
        }),
      ),
      series(
        "core.network_transmit_bytes_per_second",
        {},
        syntheticPoints({
          count: PointCount,
          stepMilliseconds: StepMilliseconds,
          base: 700_000,
          swing: 300_000,
          spread: 500_000,
          seed: 4,
        }),
      ),
    ],
  ],
  [
    "memory",
    [
      series(
        "core.memory_used_bytes",
        {},
        syntheticPoints({
          count: PointCount,
          stepMilliseconds: StepMilliseconds,
          base: 9e9,
          swing: 1e9,
          spread: 6e8,
          seed: 5,
        }),
      ),
      series(
        "core.memory_cached_bytes",
        {},
        syntheticPoints({
          count: PointCount,
          stepMilliseconds: StepMilliseconds,
          base: 5e9,
          swing: 4e8,
          spread: 2e8,
          seed: 6,
        }),
      ),
      series(
        "core.memory_free_bytes",
        {},
        syntheticPoints({
          count: PointCount,
          stepMilliseconds: StepMilliseconds,
          base: 2e9,
          swing: 6e8,
          spread: 3e8,
          seed: 7,
        }),
      ),
    ],
  ],
  ["disks", diskSeries()],
  ["temperatures", temperatureSeries()],
]);

function diskSeries(): MetricsSeries[] {
  const mounts: [string, number][] = [
    ["/", 4.1e11],
    ["/var", 8.6e11],
    ["/home", 6.2e11],
    ["/srv", 3.3e11],
    ["/backup", 7.4e11],
    ["/boot", 2e8],
    ["/tmp", 1.1e9],
  ];
  const all: MetricsSeries[] = [];
  for (const [mountIndex, [mountpoint, base]] of mounts.entries()) {
    const points = syntheticPoints({
      count: PointCount,
      stepMilliseconds: StepMilliseconds,
      base,
      swing: base * 0.04,
      spread: base * 0.02,
      seed: 10 + mountIndex,
    });
    all.push(series("core.disk_used_bytes", { mountpoint }, points));
  }
  return all;
}

function temperatureSeries(): MetricsSeries[] {
  // Sensor, typical temperature, high, critical.
  const sensors: [string, number, number, number][] = [
    ["coretemp_package_id_0", 58, 80, 100],
    ["coretemp_core_0", 55, 80, 100],
    ["coretemp_core_1", 61, 80, 100],
    ["nvme_composite", 42, 70, 85],
    ["iwlwifi_1", 47, 90, 105],
    ["acpitz", 38, 95, 105],
  ];
  const all: MetricsSeries[] = [];
  for (const [sensorIndex, [sensor, base, high, critical]] of sensors.entries()) {
    const labels = { sensor };
    const points = syntheticPoints({
      count: PointCount,
      stepMilliseconds: StepMilliseconds,
      base,
      swing: 4,
      spread: 3,
      // One core spikes past its high mark, which the band keeps.
      spikes: sensorIndex === 2 ? new Map([[70, 83]]) : undefined,
      seed: 20 + sensorIndex,
    });
    all.push(series("core.temperature_celsius", labels, points));
    all.push(series("core.temperature_high_celsius", labels, [[fixtureEnd, high, high, high]]));
    all.push(
      series("core.temperature_critical_celsius", labels, [
        [fixtureEnd, critical, critical, critical],
      ]),
    );
  }
  return all;
}

// Never settles until the query is cancelled, for the loading state.
function pending(signal: AbortSignal): Promise<never> {
  return new Promise((_, reject) => {
    signal.addEventListener("abort", () => {
      reject(new Error("The fixture's query was cancelled."));
    });
  });
}

/**
 * Data sources for the panel gallery page: its declaration is a fixture too, and
 * each panel's data is made up, by panel ID, so every panel type shows. Three panels show the other states: one never loads,
 * one fails, one is empty.
 */
export const panelGallerySources: ScreenDataSources = {
  fetchScreen: () => Promise.resolve(declaration as Screen),
  fetchOperation(request, signal) {
    const panelId = request.parameters[PanelParameter] ?? "";
    if (panelId === "loading-example") return pending(signal);
    return Promise.resolve(apiData.get(panelId));
  },
  fetchMetrics(query, signal) {
    if (query.panelId === "failing-example")
      return Promise.reject(new PanelLoadError("The hub didn't answer within 10 s."));
    if (query.panelId === "loading-example") return pending(signal);
    return Promise.resolve({
      pointIntervalMilliseconds: StepMilliseconds,
      series: metricsData.get(query.panelId) ?? [],
    });
  },
  runCapability: () => Promise.reject(new PanelLoadError("The gallery runs no capabilities.")),
  requestMachineUpdate: () => Promise.reject(new PanelLoadError("The gallery updates no agents.")),
  saveOperation: () => Promise.reject(new PanelLoadError("The gallery stores nothing.")),
  saveMachineModule: () => Promise.reject(new PanelLoadError("The gallery changes no modules.")),
  registerMachine: () => Promise.reject(new PanelLoadError("The gallery adds no hosts.")),
  issueMachineToken: () => Promise.reject(new PanelLoadError("The gallery issues no tokens.")),
  createZone: () => Promise.reject(new PanelLoadError("The gallery makes no zones.")),
  deleteZone: () => Promise.reject(new PanelLoadError("The gallery deletes no zones.")),
  createBackup: () => Promise.reject(new PanelLoadError("The gallery makes no backups.")),
  deleteReplacedData: () => Promise.reject(new PanelLoadError("The gallery restores nothing.")),
  dismissRestoreNotice: () => Promise.reject(new PanelLoadError("The gallery restores nothing.")),
};
