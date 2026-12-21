import type { ResultField } from "../api/screen.gen";
import type { CapabilityAnswer } from "./dataSources";
import { resolvePointer } from "./pointer";
import { formatValue } from "./values";

// What a form shows of a capability's answer (docs/specs/m1/settings-screens.md,
// "The result of a capability form" and "Results"). The result is the module's:
// any JSON up to 256 KiB, which needn't be what the form declares.

/** The most characters of one value that a form shows; a module can answer with 256 KiB of one string. */
export const ShownValueCharacters = 2000;

/** One declared value of a result, as the form shows it. */
export interface ShownResultValue {
  label: string;
  text: string;
  /** Whether `text` is only the start of the value, which was longer than `ShownValueCharacters`. */
  isCut: boolean;
}

function textOf(field: ResultField, value: unknown): string {
  for (const { value: named, name } of field.valueNames ?? []) if (named === value) return name;
  if (typeof value === "string") return value;
  if (typeof value === "number" && field.unit !== undefined) return formatValue(value, field.unit);
  // A number or boolean as it is, and anything else as its JSON: never as markup.
  return JSON.stringify(value);
}

/** Cuts a text after `ShownValueCharacters` code points, never inside one. */
function cut(text: string): { text: string; isCut: boolean } {
  if (text.length <= ShownValueCharacters) return { text, isCut: false };
  const codePoints = Array.from(text);
  if (codePoints.length <= ShownValueCharacters) return { text, isCut: false };
  return { text: codePoints.slice(0, ShownValueCharacters).join(""), isCut: true };
}

/**
 * The declared values of a result, in the declared order, each in words where
 * the declaration has words for it and in its unit where it has one. A value
 * that is absent, null or empty text is left out.
 */
export function shownResultValues(
  fields: readonly ResultField[],
  result: unknown,
): ShownResultValue[] {
  const shown: ShownResultValue[] = [];
  for (const field of fields) {
    const value = resolvePointer(result, field.pointer);
    if (value === undefined || value === null || value === "") continue;
    shown.push({ label: field.label, ...cut(textOf(field, value)) });
  }
  return shown;
}

// Past this size the JSON of a result isn't indented: 256 KiB of it is long
// enough already.
const IndentedJsonBytes = 16 * 1024;

const encoder = new TextEncoder();

/** The size of a result as its JSON, in bytes. */
function jsonBytes(result: unknown): number {
  return encoder.encode(JSON.stringify(result)).length;
}

/** A result as JSON for a form that declares none of its values: indented, unless it's long. */
export function resultJson(result: unknown): string {
  const compact = JSON.stringify(result);
  return encoder.encode(compact).length > IndentedJsonBytes
    ? compact
    : JSON.stringify(result, undefined, 2);
}

/** How long a run took: whole milliseconds under a second ("23 ms"), else seconds ("1.2 s"). */
export function formatRunDuration(milliseconds: number): string {
  if (milliseconds < 1000) return `${Math.round(milliseconds).toFixed(0)} ms`;
  return `${(milliseconds / 1000).toFixed(1)} s`;
}

/** What every run that was answered says: "Answered in 23 ms, 16 KiB", the size that of the result's JSON. */
export function answerSummary({ result, durationMilliseconds }: CapabilityAnswer): string {
  const size = formatValue(jsonBytes(result), "bytes");
  return `Answered in ${formatRunDuration(durationMilliseconds)}, ${size}`;
}
