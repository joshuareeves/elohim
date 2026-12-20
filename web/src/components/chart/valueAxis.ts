import { scaleLinear } from "d3-scale";

import type { Unit } from "../../api/screen.gen";

/** A chart's value axis: where it ends, and its steps, from the lowest up. */
export interface ValueAxis {
  domain: [lowest: number, highest: number];
  ticks: number[];
}

/**
 * Round steps within each binary unit. 512 stands for half the next unit: up
 * to `MaximumByteSteps` of any of them, every step is round in the unit it's
 * shown in (512 KiB, 1 MiB, 1.5 MiB).
 */
const ByteStepMultiples = [1, 2, 5, 10, 20, 50, 100, 200, 512];
const MaximumByteSteps = 5;
/** From bytes to pebibytes, as `formatValue` shows them. */
const BinaryUnitCount = 6;

function byteAxis(lowest: number, highest: number): ValueAxis | undefined {
  for (let unitIndex = 0; unitIndex < BinaryUnitCount; unitIndex += 1) {
    for (const multiple of ByteStepMultiples) {
      const step = multiple * 1024 ** unitIndex;
      const firstStep = Math.floor(lowest / step);
      const lastStep = Math.ceil(highest / step);
      if (lastStep - firstStep > MaximumByteSteps) continue;
      const ticks: number[] = [];
      for (let stepIndex = firstStep; stepIndex <= lastStep; stepIndex += 1)
        ticks.push(stepIndex * step);

      return { domain: [firstStep * step, lastStep * step], ticks };
    }
  }
  return undefined;
}

/** Digits of an extent that count. What parts add up to can be off in the last ones, and 100.00000000000001% would need a step past 100%. */
const ExtentPrecision = 12;

/**
 * The value axis that holds an extent (`valueExtent`), ending on a step at
 * both ends, with about four steps. They're round in the unit shown: for
 * bytes in binary units (5, 10, 15 GiB), where decimal steps would read
 * 4.7, 9.3, 14 GiB.
 */
export function valueAxis(extent: [lowest: number, highest: number], unit: Unit): ValueAxis {
  const lowest = Number(extent[0].toPrecision(ExtentPrecision));
  const highest = Number(extent[1].toPrecision(ExtentPrecision));
  const isInBytes = unit === "bytes" || unit === "bytesPerSecond";
  // No byte axis fits what's beyond any real amount (agents send the values).
  const binaryAxis = isInBytes ? byteAxis(lowest, highest) : undefined;
  if (binaryAxis !== undefined) return binaryAxis;
  const scale = scaleLinear().domain([lowest, highest]).nice(4);
  const [first = lowest, last = highest] = scale.domain();
  return { domain: [first, last], ticks: scale.ticks(4) };
}
