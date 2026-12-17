import type { MetricsPoint } from "../screens/metrics";

/** The end of every fixture series: a fixed moment, so screenshots don't change with the clock. */
export const fixtureEnd = Date.UTC(2026, 11, 1, 12, 0, 0);

/** The shape of a made-up series. */
export interface SyntheticShape {
  /** Points, ending at `fixtureEnd`. */
  count: number;
  stepMilliseconds: number;
  /** The level the series wanders around. */
  base: number;
  /** How far a slow wave takes it from the base. */
  swing: number;
  /** How wide each bucket's min/max band is, at most. */
  spread: number;
  /** Bucket indexes whose maximum jumps to a value: short spikes the band keeps. */
  spikes?: Map<number, number>;
  /** Clamps every value to at most this (1 for ratios). */
  ceiling?: number;
  seed: number;
}

// A small seeded generator (mulberry32), so a fixture is the same on every run.
function randomSequence(seed: number): () => number {
  let state = seed;
  return () => {
    state = (state + 0x6d2b79f5) | 0;
    let mixed = Math.imul(state ^ (state >>> 15), 1 | state);
    mixed = (mixed + Math.imul(mixed ^ (mixed >>> 7), 61 | mixed)) ^ mixed;
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4294967296;
  };
}

/**
 * A made-up metrics history in the store's shape ([time, avg, min, max]),
 * the same on every run: a slow wave around a base, noise inside each
 * bucket's band, and optional spikes in the maximum only, as bucket merging
 * keeps them. For fixture pages and tests; never for real screens.
 */
export function syntheticPoints(shape: SyntheticShape): MetricsPoint[] {
  const random = randomSequence(shape.seed);
  const ceiling = shape.ceiling ?? Infinity;
  const clamp = (value: number) => Math.min(ceiling, Math.max(0, value));
  const points: MetricsPoint[] = [];
  for (let pointIndex = 0; pointIndex < shape.count; pointIndex += 1) {
    const time = fixtureEnd - (shape.count - 1 - pointIndex) * shape.stepMilliseconds;
    const average = clamp(
      shape.base +
        shape.swing * Math.sin((pointIndex / shape.count) * Math.PI * 3) +
        shape.spread * (random() - 0.5),
    );
    const minimum = clamp(average - shape.spread * random());
    const maximum = clamp(
      Math.max(average + shape.spread * random(), shape.spikes?.get(pointIndex) ?? 0),
    );
    points.push([time, average, minimum, maximum]);
  }
  return points;
}
