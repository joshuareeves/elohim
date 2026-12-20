import { DefaultRange, type MetricsRange } from "./metrics";

/** The ranges a range picker offers, shortest first, each with its button's label. */
export const PickableRanges: { range: MetricsRange; label: string }[] = [
  { range: "1h", label: "1 h" },
  { range: "6h", label: "6 h" },
  { range: "24h", label: "24 h" },
  { range: "7d", label: "7 d" },
  { range: "30d", label: "30 d" },
];

/**
 * The only range that live samples are appended to: its points are samples
 * themselves. The points of the others are merged, so samples would be a tail
 * that changes its shape with every refetch.
 */
export const LiveRange: MetricsRange = "1h";

/**
 * The range that what a panel shows as the state now comes from, whatever
 * range is picked: a point of 30 days is an average over more than 2 hours.
 */
export const CurrentStateRange: MetricsRange = "1h";

/**
 * How long after each answer a panel bound to metrics asks again: every minute
 * where that's the only way to new points, and every 5 minutes where they come
 * live, for what an agent sent later (docs/specs/m1/host-screens.md).
 */
export const RefetchMilliseconds: Record<MetricsRange, number> = {
  "1h": 300_000,
  "6h": 60_000,
  "24h": 60_000,
  "7d": 60_000,
  "30d": 60_000,
};

function storageKey(screenId: string): string {
  return `elohim.range.${screenId}`;
}

/**
 * The range last picked on this screen in this browser (M1 has no per-user
 * storage yet). Stored text is untrusted: anything but a range that can be
 * picked is ignored, for the default.
 */
export function loadPickedRange(screenId: string): MetricsRange {
  let stored: string | null;
  try {
    stored = localStorage.getItem(storageKey(screenId));
  } catch {
    // Storage is blocked: the page works without it.
    return DefaultRange;
  }
  for (const { range } of PickableRanges) if (range === stored) return range;
  return DefaultRange;
}

/** Remembers the range picked on this screen, for every host it shows. Storage can be full or blocked; the choice then lasts for the page only. */
export function savePickedRange(screenId: string, range: MetricsRange): void {
  try {
    localStorage.setItem(storageKey(screenId), range);
  } catch {
    // Remembering is a convenience: losing it must not break the screen.
  }
}
