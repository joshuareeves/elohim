import { describe, expect, it } from "vitest";

import {
  asFiniteNumber,
  asHealthState,
  asMoment,
  asProblemState,
  asText,
  formatMeterRatio,
  formatMeterTemperature,
  formatMoment,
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
    expect(asMoment(8.64e15)).toBe(8.64e15);
    expect(asMoment(8.64e15 + 1)).toBeUndefined();
    expect(asMoment("0")).toBeUndefined();
    expect(asHealthState("off")).toBe("off");
    expect(asHealthState("informational")).toBe("informational");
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

  it("shows a moment with its day, in 24-hour time", () => {
    expect(formatMoment(Date.UTC(2026, 11, 1, 14, 5))).toBe("1 Dec 2026, 14:05");
  });

  it("rounds a meter's percentage down, without losing one to the arithmetic", () => {
    const shown: string[] = [];
    for (const ratio of [0, 0.004, 0.07, 0.29, 0.57, 0.899, 0.8999999, 0.9, 1])
      shown.push(formatMeterRatio(ratio));
    expect(shown).toEqual(["0%", "0%", "7%", "29%", "57%", "89%", "89%", "90%", "100%"]);
  });

  it("keeps a meter's percentage within 0 and 100, however far off its ratio is", () => {
    expect([-1e15, -0.1, 1.5, 1e15].map(formatMeterRatio)).toEqual(["0%", "0%", "100%", "100%"]);
  });

  it("rounds a meter's temperature down", () => {
    expect([79.6, 80, -0.5].map(formatMeterTemperature)).toEqual(["79 °C", "80 °C", "−1 °C"]);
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
