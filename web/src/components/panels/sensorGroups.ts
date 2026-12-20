/** The groups of temperature sensors, in the order they're shown. */
export const SensorGroupNames = ["CPU", "Storage", "Network", "Board"] as const;
export type SensorGroupName = (typeof SensorGroupNames)[number];

/**
 * The chips of each group, by the name that the kernel gives them: the one
 * table behind the grouped temperatures. A sensor's name starts with its
 * chip's (docs/specs/m1/metrics-collection.md). What no line has is on the
 * board, also a board chip's own reading of the CPU (nct6791_cputin), which the
 * CPU's sensors have better.
 */
const ChipPatterns: [SensorGroupName, RegExp][] = [
  // cpu…_thermal: the processor's zone on Arm boards, such as cpu_thermal on a Raspberry Pi.
  ["CPU", /^(?:coretemp|k10temp|zenpower|x86_pkg_temp|cpu[a-z0-9_]*_thermal)(?:_|$)/],
  ["Storage", /^(?:nvme|drivetemp)(?:_|$)/],
  ["Network", /^(?:iwlwifi|i350bb)(?:_|$)/],
];

/** The group a sensor belongs to, by its name, which is agent data. */
export function sensorGroupOf(sensor: string): SensorGroupName {
  for (const [group, chips] of ChipPatterns) if (chips.test(sensor)) return group;

  return "Board";
}
