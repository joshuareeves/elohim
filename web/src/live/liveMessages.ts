import type { MetricSample, ModuleEventData, Topic } from "../api/live.gen";

// The hub's messages are API input (security.md): each is read field by
// field against api/live.schema.json's shapes, and anything else is dropped.

const MachineIdPattern = /^[A-Za-z0-9_-]{1,64}$/;
const SeriesPattern = /^[a-z][a-z0-9_]{0,31}\.[a-z_][a-z0-9_]{0,127}$/;
const ModuleIdPattern = /^[a-z][a-z0-9_]{0,31}$/;
const EventNamePattern = /^[a-z][a-z0-9_]{0,63}$/;
// Bounds from the schema's MetricSamplesData.
const MaximumSamples = 256;
const MaximumLabels = 64;
const MaximumLabelLength = 256;
// A label name, as the metrics store accepts it (MetricSample.labels).
export const LabelNamePattern = /^[a-z_][a-z0-9_]{0,63}$/;

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/**
 * A topic's identity as a string, for maps and sets: two topics are the same
 * when their kind, machine and series are.
 */
export function topicKey(topic: Topic): string {
  if (topic.kind === "fleet") return topic.kind;
  return topic.kind === "metricSamples"
    ? `${topic.kind}/${topic.machineId}/${topic.series}`
    : `${topic.kind}/${topic.machineId}`;
}

/**
 * Reads a value as a Topic the hub serves (api/live.schema.json), copying
 * only its own fields; undefined for anything else. Use it on topics from
 * the hub, and on topics built from a declaration before subscribing, so the
 * hub is never asked for one it would refuse.
 */
export function readTopic(value: unknown): Topic | undefined {
  if (!isRecord(value)) return undefined;
  const { kind, machineId, series } = value;
  // The one topic without a machine.
  if (kind === "fleet") return { kind };
  if (typeof machineId !== "string" || !MachineIdPattern.test(machineId)) return undefined;
  switch (kind) {
    case "machineState":
    case "moduleEvents":
      return { kind, machineId };
    case "metricSamples":
      return typeof series === "string" && SeriesPattern.test(series)
        ? { kind, machineId, series }
        : undefined;
    default:
      return undefined;
  }
}

/** A message from the hub, as the live client reads it. */
export type ServerMessage =
  | { type: "subscribed" | "unsubscribed"; topic: Topic }
  | { type: "refused"; reason: string }
  | { type: "event"; topic: Topic; data: Record<string, unknown> };

/**
 * Reads one text message from the hub; undefined when it isn't JSON or not
 * a ServerMessage of api/live.schema.json. A refusal's topic isn't kept: it
 * may be what the client sent rather than a Topic.
 */
export function readServerMessage(text: string): ServerMessage | undefined {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    // Not JSON: the caller drops it like any other unreadable message.
    return undefined;
  }
  if (!isRecord(parsed)) return undefined;
  const { type, topic, reason, data } = parsed;
  if (type === "refused") return typeof reason === "string" ? { type, reason } : undefined;
  const readTopicValue = readTopic(topic);
  if (readTopicValue === undefined) return undefined;
  switch (type) {
    case "subscribed":
    case "unsubscribed":
      return { type, topic: readTopicValue };
    case "event":
      return isRecord(data) ? { type, topic: readTopicValue, data } : undefined;
    default:
      return undefined;
  }
}

function readLabels(value: unknown): Record<string, string> | undefined {
  if (!isRecord(value)) return undefined;
  const entries = Object.entries(value);
  if (entries.length > MaximumLabels) return undefined;
  // Without a prototype, a label named __proto__ is only ever a label.
  const labels = Object.create(null) as Record<string, string>;
  for (const [name, labelValue] of entries) {
    if (!LabelNamePattern.test(name)) return undefined;
    if (typeof labelValue !== "string" || labelValue.length > MaximumLabelLength) return undefined;
    labels[name] = labelValue;
  }
  return labels;
}

/**
 * Reads a metricSamples event's data (MetricSamplesData) as its samples,
 * copied; undefined if any part of it isn't the schema's shape, so a panel
 * never draws part of a broken batch.
 */
export function readMetricSamples(data: Record<string, unknown>): MetricSample[] | undefined {
  const { samples } = data;
  if (!Array.isArray(samples) || samples.length > MaximumSamples) return undefined;
  const samplesRead: MetricSample[] = [];
  for (const sample of samples as unknown[]) {
    if (!isRecord(sample)) return undefined;
    const { time, value } = sample;
    const labels = readLabels(sample.labels);
    if (!Number.isSafeInteger(time) || typeof value !== "number" || !Number.isFinite(value))
      return undefined;
    if (labels === undefined) return undefined;
    samplesRead.push({ labels, time: time as number, value });
  }
  return samplesRead;
}

/** Reads which module and event a moduleEvents event's data (ModuleEventData) is; undefined if it doesn't say. */
export function readModuleEvent(
  data: Record<string, unknown>,
): Pick<ModuleEventData, "module" | "event"> | undefined {
  const { module, event } = data;
  if (typeof module !== "string" || !ModuleIdPattern.test(module)) return undefined;
  if (typeof event !== "string" || !EventNamePattern.test(event)) return undefined;
  return { module, event };
}
