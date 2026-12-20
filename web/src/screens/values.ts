import type { Unit } from "../api/screen.gen";
import { type HealthState, type ProblemState } from "../components/shared/healthState";
import { HealthStates } from "../lists/listModel";

// Panel data comes from the API, and much of it from agents (ARCHITECTURE §5):
// every field a panel shows goes through one of these guards first, so a
// value of the wrong type reads as absent instead of breaking the panel.

const KnownStates = new Set<string>(HealthStates);
const ProblemStates = new Set<string>(["down", "critical", "warning"]);

/** A field as display text: strings as they are, finite numbers in digits; anything else is absent. */
export function asText(value: unknown): string | undefined {
  if (typeof value === "string") return value;
  if (typeof value === "number" && Number.isFinite(value)) return String(value);
  return undefined;
}

/** A field as a number, if it is a finite one. */
export function asFiniteNumber(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

/** A field as a health state, if it names one exactly ("down", "healthy"...). */
export function asHealthState(value: unknown): HealthState | undefined {
  return typeof value === "string" && KnownStates.has(value) ? (value as HealthState) : undefined;
}

/** A field as a problem state (down, critical or warning), if it names one exactly. */
export function asProblemState(value: unknown): ProblemState | undefined {
  return typeof value === "string" && ProblemStates.has(value)
    ? (value as ProblemState)
    : undefined;
}

const numberFormat = new Intl.NumberFormat("en-US", { maximumFractionDigits: 2 });
const BinaryUnits = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];

function formatBytes(bytes: number): string {
  let scaled = bytes;
  let unitIndex = 0;
  while (scaled >= 1024 && unitIndex < BinaryUnits.length - 1) {
    scaled /= 1024;
    unitIndex += 1;
  }
  const digits = unitIndex === 0 || scaled >= 10 ? 0 : 1;
  return `${scaled.toFixed(digits)} ${BinaryUnits[unitIndex] ?? ""}`;
}

function formatDuration(seconds: number): string {
  if (seconds < 60) return `${Math.floor(seconds).toFixed(0)} s`;
  if (seconds < 3600) return `${Math.floor(seconds / 60).toFixed(0)} min`;
  if (seconds < 86400) return `${Math.floor(seconds / 3600).toFixed(0)} h`;
  const days = Math.floor(seconds / 86400);
  return days === 1 ? "1 day" : `${days.toFixed(0)} days`;
}

function formatMagnitude(magnitude: number, unit: Unit): string {
  switch (unit) {
    case "ratio": {
      const percent = magnitude * 100;
      return `${percent.toFixed(percent < 10 && percent !== 0 ? 1 : 0)}%`;
    }
    case "bytes":
      return formatBytes(magnitude);
    case "bytesPerSecond":
      return `${formatBytes(magnitude)}/s`;
    case "celsius":
      return `${magnitude.toFixed(0)} °C`;
    case "seconds":
      return formatDuration(magnitude);
    case "number":
      return numberFormat.format(magnitude);
  }
}

/**
 * A number as the UI shows it in `unit` ("93%", "1.5 GiB", "12 days"). Use
 * it for every value a panel shows, so the same quantity reads the same on
 * every screen. Negative values keep their sign; charts mirroring a pair
 * pass the magnitude instead.
 */
export function formatValue(value: number, unit: Unit): string {
  const formatted = formatMagnitude(Math.abs(value), unit);
  return value < 0 ? `−${formatted}` : formatted;
}

/**
 * A step of a value axis in `unit`: as `formatValue`, but "5 GiB" for 5.0
 * GiB, since the steps of `valueAxis` are round.
 */
export function formatAxisValue(value: number, unit: Unit): string {
  return formatValue(value, unit).replace(".0 ", " ");
}

/**
 * The unit a metric series is in, from its name's suffix (the metrics naming
 * convention of docs/specs/m1/metrics-collection.md): `_ratio`, `_bytes`,
 * `_bytes_per_second`, `_celsius`, `_seconds`; anything else is a plain number.
 */
export function unitOfSeries(seriesName: string): Unit {
  if (seriesName.endsWith("_ratio")) return "ratio";
  if (seriesName.endsWith("_bytes_per_second")) return "bytesPerSecond";
  if (seriesName.endsWith("_bytes")) return "bytes";
  if (seriesName.endsWith("_celsius")) return "celsius";
  if (seriesName.endsWith("_seconds")) return "seconds";
  return "number";
}
