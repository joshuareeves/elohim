import { describe, expect, it } from "vitest";

import { type SensorGroupName, SensorGroupNames, sensorGroupOf } from "./sensorGroups";

// What the agent's collector makes of real machines' files: the names it gives their sensors.
const collectorFixtures = import.meta.glob<string>(
  "../../../../internal/agent/collector/testdata/*/expected.txt",
  { query: "?raw", import: "default", eager: true },
);

function fixtureSensors(): string[] {
  const sensors = new Set<string>();
  for (const expected of Object.values(collectorFixtures)) {
    for (const match of expected.matchAll(/^core\.temperature_celsius\{sensor="([^"]+)"\}/gm))
      sensors.add(match[1] ?? "");
  }

  return [...sensors].sort();
}

const ExpectedGroups: [SensorGroupName, string[]][] = [
  [
    "CPU",
    [
      "coretemp_core_0",
      "coretemp_core_1",
      "coretemp_core_2",
      "coretemp_core_3",
      "coretemp_package_id_0",
      "cpu_thermal",
      "k10temp_tccd1",
      "k10temp_tccd3",
      "k10temp_tccd5",
      "k10temp_tccd7",
      "k10temp_tctl",
    ],
  ],
  [
    "Storage",
    [
      "drivetemp",
      "drivetemp_2",
      "nvme_composite",
      "nvme_composite_2",
      "nvme_sensor_1",
      "nvme_sensor_1_2",
      "nvme_sensor_2",
      "nvme_sensor_2_2",
    ],
  ],
  ["Network", ["i350bb_loc1", "iwlwifi_1"]],
  [
    "Board",
    [
      "acpitz_temp2",
      "nct6791_auxtin2",
      "nct6791_cputin",
      "nct6791_peci_agent_0",
      "nct6791_systin",
      "pch_skylake",
    ],
  ],
];

// m1/host-screens AC-10: the sensor groups' one table, against the names that the collector gives.
describe("sensorGroupOf", () => {
  it("knows the group of every sensor in the collector's fixtures", () => {
    const groups = new Map<SensorGroupName, string[]>();
    for (const name of SensorGroupNames) groups.set(name, []);
    for (const sensor of fixtureSensors()) groups.get(sensorGroupOf(sensor))?.push(sensor);
    expect([...groups]).toEqual(ExpectedGroups);
  });

  it.each([
    ["zenpower_tdie", "CPU"],
    ["x86_pkg_temp", "CPU"],
    ["cpu_thermal_2", "CPU"],
    ["cpu0_thermal", "CPU"],
    ["cpu_big_thermal", "CPU"],
    // The chip is at the start of the name, and is all of its first part.
    ["acpitz_coretemp", "Board"],
    ["nvmedia_1", "Board"],
    ["gpu_thermal", "Board"],
    ["cpu_fan_inlet", "Board"],
    ["", "Board"],
    ["constructor", "Board"],
  ])("puts %j with %s", (sensor, group) => {
    expect(sensorGroupOf(sensor)).toBe(group);
  });
});
