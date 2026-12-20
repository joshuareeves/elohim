import { describe, expect, it } from "vitest";

import {
  readMetricSamples,
  readModuleEvent,
  readServerMessage,
  readTopic,
  topicKey,
} from "./liveMessages";

// AC-13: the hub's messages are read against api/live.schema.json's shapes;
// anything else is dropped rather than trusted.
describe("readTopic", () => {
  it("copies a topic of each kind, and only its own fields", () => {
    expect(readTopic({ kind: "machineState", machineId: "nas", extra: 1 })).toEqual({
      kind: "machineState",
      machineId: "nas",
    });
    expect(
      readTopic({ kind: "metricSamples", machineId: "nas", series: "core.cpu_usage_ratio" }),
    ).toEqual({ kind: "metricSamples", machineId: "nas", series: "core.cpu_usage_ratio" });
  });

  // m1/host-screens AC-4 (settled: live updates).
  it("reads the fleet's topic, the one without a machine", () => {
    expect(readTopic({ kind: "fleet", extra: 1 })).toEqual({ kind: "fleet" });
    expect(topicKey({ kind: "fleet" })).toBe("fleet");
  });

  it("refuses what the hub wouldn't serve", () => {
    expect(readTopic({ kind: "machineState", machineId: "../nas" })).toBeUndefined();
    expect(readTopic({ kind: "machineState", machineId: "" })).toBeUndefined();
    expect(readTopic({ kind: "metricSamples", machineId: "nas" })).toBeUndefined();
    expect(readTopic({ kind: "metricSamples", machineId: "nas", series: "cpu" })).toBeUndefined();
    expect(readTopic({ kind: "alerts", machineId: "nas" })).toBeUndefined();
    expect(readTopic(["machineState", "nas"])).toBeUndefined();
  });
});

describe("readServerMessage", () => {
  const topic = { kind: "machineState", machineId: "nas" };

  it("reads acknowledgments, refusals and events", () => {
    expect(readServerMessage(JSON.stringify({ type: "subscribed", topic }))).toEqual({
      type: "subscribed",
      topic,
    });
    expect(
      readServerMessage(JSON.stringify({ type: "refused", topic: { kind: 1 }, reason: "No." })),
    ).toEqual({ type: "refused", reason: "No." });
    expect(readServerMessage(JSON.stringify({ type: "event", topic, data: {} }))).toEqual({
      type: "event",
      topic,
      data: {},
    });
  });

  it("drops anything else", () => {
    expect(readServerMessage("{")).toBeUndefined();
    expect(readServerMessage("[]")).toBeUndefined();
    expect(readServerMessage(JSON.stringify({ type: "event", topic, data: [] }))).toBeUndefined();
    expect(readServerMessage(JSON.stringify({ type: "hello", topic }))).toBeUndefined();
    expect(readServerMessage(JSON.stringify({ type: "refused", topic }))).toBeUndefined();
  });
});

describe("readMetricSamples", () => {
  it("copies well-formed samples, with labels that can't touch a prototype", () => {
    // Parsed, as the hub's message is, so __proto__ is a label of its own.
    const data = JSON.parse(
      '{"samples": [{"labels": {"__proto__": "x", "sensor": "Core 0"}, "time": 1000, "value": 51.5}]}',
    ) as Record<string, unknown>;
    const labels = readMetricSamples(data)?.[0]?.labels;
    expect(readMetricSamples(data)?.[0]?.value).toBe(51.5);
    expect(labels?.sensor).toBe("Core 0");
    expect(labels?.["__proto__"]).toBe("x");
    expect(Object.getPrototypeOf(labels)).toBeNull();
  });

  it("drops the whole batch when any part isn't the schema's shape", () => {
    const good = { labels: {}, time: 1000, value: 1 };
    for (const bad of [
      { labels: {}, time: 1000.5, value: 1 },
      { labels: {}, time: 1000, value: Number.NaN },
      { labels: { sensor: 1 }, time: 1000, value: 1 },
      { labels: {}, time: "1000", value: 1 },
      // Label names are bounded like the metrics store's.
      { labels: { Sensor: "Core 0" }, time: 1000, value: 1 },
      { labels: { "sensor name": "Core 0" }, time: 1000, value: 1 },
      { labels: { ["s".repeat(65)]: "Core 0" }, time: 1000, value: 1 },
      { labels: { "": "Core 0" }, time: 1000, value: 1 },
    ])
      expect(readMetricSamples({ samples: [good, bad] })).toBeUndefined();

    expect(readMetricSamples({ samples: new Array(257).fill(good) })).toBeUndefined();
    expect(readMetricSamples({})).toBeUndefined();
  });
});

describe("readModuleEvent", () => {
  it("reads which module and event, if both are valid names", () => {
    expect(readModuleEvent({ module: "backup", event: "snapshot_taken", time: 1 })).toEqual({
      module: "backup",
      event: "snapshot_taken",
    });
    expect(readModuleEvent({ module: "Backup", event: "snapshot_taken" })).toBeUndefined();
    expect(readModuleEvent({ module: "backup" })).toBeUndefined();
  });
});
