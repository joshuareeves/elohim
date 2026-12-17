import { describe, expect, it } from "vitest";

import {
  asFiniteNumber,
  asHealthState,
  asProblemState,
  asText,
  formatValue,
  unitOfSeries,
} from "./values";

describe("field guards", () => {
  it("read values of the wrong type as absent", () => {
    expect(asText("nas")).toBe("nas");
    expect(asText(42)).toBe("42");
    expect(asText(Number.NaN)).toBeUndefined();
    expect(asText({ toString: () => "x" })).toBeUndefined();
    expect(asFiniteNumber(0.5)).toBe(0.5);
    expect(asFiniteNumber("0.5")).toBeUndefined();
    expect(asFiniteNumber(Infinity)).toBeUndefined();
    expect(asHealthState("off")).toBe("off");
    expect(asHealthState("Down")).toBeUndefined();
    expect(asHealthState("toString")).toBeUndefined();
    expect(asProblemState("warning")).toBe("warning");
    expect(asProblemState("healthy")).toBeUndefined();
  });
});

describe("formatValue", () => {
  it("shows each unit the same way everywhere", () => {
    expect(formatValue(0.934, "ratio")).toBe("93%");
    expect(formatValue(0.042, "ratio")).toBe("4.2%");
    expect(formatValue(0, "ratio")).toBe("0%");
    expect(formatValue(512, "bytes")).toBe("512 B");
    expect(formatValue(1.5 * 1024 ** 3, "bytes")).toBe("1.5 GiB");
    expect(formatValue(300 * 1024, "bytesPerSecond")).toBe("300 KiB/s");
    expect(formatValue(47.6, "celsius")).toBe("48 °C");
    expect(formatValue(42, "seconds")).toBe("42 s");
    expect(formatValue(90, "seconds")).toBe("1 min");
    expect(formatValue(7200, "seconds")).toBe("2 h");
    expect(formatValue(86_400, "seconds")).toBe("1 day");
    expect(formatValue(1_209_600, "seconds")).toBe("14 days");
    expect(formatValue(1234.5678, "number")).toBe("1,234.57");
    expect(formatValue(-0.5, "ratio")).toBe("−50%");
  });

  it("takes a metric's unit from its name's suffix", () => {
    expect(unitOfSeries("core.cpu_usage_ratio")).toBe("ratio");
    expect(unitOfSeries("core.network_receive_bytes_per_second")).toBe("bytesPerSecond");
    expect(unitOfSeries("core.memory_used_bytes")).toBe("bytes");
    expect(unitOfSeries("core.temperature_celsius")).toBe("celsius");
    expect(unitOfSeries("core.uptime_seconds")).toBe("seconds");
    expect(unitOfSeries("core.load_average")).toBe("number");
  });
});
