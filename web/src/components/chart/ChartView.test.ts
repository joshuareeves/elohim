import { mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { Threshold } from "../../api/screen.gen";
import { stubResizeObserver } from "../../testing/screenTesting";
import { type ChartLine, type ChartSeries, prepareChart } from "./chartModel";
import ChartView from "./ChartView.vue";

let wrapper: VueWrapper | undefined;

beforeEach(() => {
  stubResizeObserver();
});

afterEach(() => {
  wrapper?.unmount();
  wrapper = undefined;
  vi.unstubAllGlobals();
});

const start = Date.UTC(2026, 11, 1, 11);

function series(key: string, averages: number[]): ChartSeries {
  const points: ChartSeries["points"] = [];
  for (const [pointIndex, average] of averages.entries())
    points.push([start + pointIndex * 60_000, average, average * 0.5, average * 1.5]);

  return { key, name: key, points };
}

function draw(lines: ChartLine[], thresholds: Threshold[] = []) {
  wrapper = mount(ChartView, {
    props: { lines, unit: "ratio", thresholds, label: "CPU over the last hour" },
    attachTo: document.body,
  });
  return wrapper;
}

// AC-11: the chart follows the style guide's chart rules.
describe("ChartView", () => {
  it("draws each average over its min/max band, the band behind and visible", () => {
    const chart = draw(prepareChart([series("cpu", [0.2, 0.4, 0.3])], "single"));
    const group = chart.get('[data-series="cpu"]');
    const paths = group.findAll("path");
    expect(paths[0]?.attributes("data-band")).toBeDefined();
    expect(paths[1]?.attributes("data-line")).toBeDefined();
    const band = group.get("[data-band]");
    expect(band.attributes("d")).toMatch(/^M.+Z$/);
    expect(Number(band.attributes("fill-opacity"))).toBeGreaterThanOrEqual(0.25);
    // One series is light grey, from the tokens.
    expect(band.classes()).toContain("fill-text-2");
    expect(group.get("[data-line]").classes()).toContain("stroke-text-2");
  });

  // Spec review S1: the third shade used to be border-strong, whose band vanished on a card.
  it("draws every part of a whole, band included, in a grey that stays visible", () => {
    const chart = draw(
      prepareChart(
        [series("used", [0.5]), series("cached", [0.3]), series("free", [0.1])],
        "partsOfWhole",
      ),
    );
    const bands: string[] = [];
    for (const band of chart.findAll("[data-band]")) {
      bands.push(band.classes().join(" "));
      expect(Number(band.attributes("fill-opacity"))).toBeGreaterThanOrEqual(0.25);
    }
    expect(bands).toEqual(["fill-text", "fill-text-2", "fill-text-secondary"]);
  });

  it("colors hosts by identity and categories by the dusty palette", () => {
    const hosts = prepareChart(
      [
        { ...series("nas", [0.2]), identity: "pink" },
        { ...series("pihole", [0.1]), identity: "teal" },
      ],
      "hosts",
    );
    const chart = draw(hosts);
    expect(chart.get('[data-series="nas"] [data-line]').classes()).toContain(
      "stroke-identity-pink",
    );
    expect(chart.get('[data-series="pihole"] [data-band]').classes()).toContain(
      "fill-identity-teal",
    );
  });

  it("mirrors the second of a pair below a zero axis", () => {
    const chart = draw(
      prepareChart([series("read", [0.5, 0.5]), series("write", [0.5, 0.5])], "pair"),
    );
    const zero = chart.get('[data-axis="zero"]');
    const axisY = Number(zero.attributes("y1"));
    const endY = (key: string) => {
      const transform =
        chart.get(`[data-margin-label="line-${key}"]`).attributes("transform") ?? "";
      return Number(/,([-\d.]+)\)/.exec(transform)?.[1]);
    };
    expect(endY("read")).toBeLessThan(axisY);
    expect(endY("write")).toBeGreaterThan(axisY);
    // Tick labels say amounts, not negative numbers.
    expect(chart.text()).not.toMatch(/−\d/);
  });

  it("dashes thresholds in their status color, labelled, and marks the breaching peak", () => {
    const chart = draw(prepareChart([series("cpu", [0.2, 0.6, 0.3])], "single"), [
      { value: 0.8, severity: "warning", label: "Busy" },
      { value: 0.95, severity: "critical" },
    ]);
    const lines = chart.findAll("[data-threshold] line");
    expect(lines).toHaveLength(2);
    expect(lines[0]?.attributes("stroke-dasharray")).toBe("4 4");
    expect(lines[0]?.classes()).toContain("stroke-warning");
    expect(lines[1]?.classes()).toContain("stroke-critical");
    expect(chart.get('[data-margin-label="threshold-warning-0.8"]').text()).toBe("Busy 80%");
    expect(chart.get('[data-margin-label="threshold-critical-0.95"]').text()).toBe("Critical 95%");
    // The peak's maximum (0.9) passed the lowest threshold: it carries its value.
    expect(chart.get("[data-peak]").text()).toBe("90%");
  });

  it("cuts a long threshold name to fit the margin, never its value", () => {
    const chart = draw(prepareChart([series("cpu", [0.2])], "single"), [
      { value: 0.8, severity: "warning", label: "Sustained heavy load" },
    ]);
    expect(chart.get('[data-margin-label="threshold-warning-0.8"]').text()).toBe(
      "Sustained h… 80%",
    );
  });

  // Spec review S8: the axis and the readout read times the same way.
  it("labels the time axis in the readout's 24-hour format", async () => {
    const points: ChartSeries["points"] = [];
    for (let minute = 0; minute <= 120; minute += 1)
      points.push([start + minute * 60_000, 0.5, 0.4, 0.6]);
    const chart = draw(prepareChart([{ key: "cpu", name: "cpu", points }], "single"));
    const ticks: string[] = [];
    for (const tick of chart.findAll('svg text[text-anchor="middle"]:not([data-peak])'))
      ticks.push(tick.text());
    expect(ticks).toContain("12:00");
    expect(ticks.join(" ")).not.toMatch(/AM|PM/);
    await chart.get('[role="group"]').trigger("keydown", { key: "End" });
    expect(chart.get("[data-readout]").text()).toContain("13:00");
  });

  it("labels each line directly at its end, spread apart", () => {
    const chart = draw(
      prepareChart(
        [
          series("first", [0.5]),
          series("second", [0.5]),
          series("a very long container name", [0.5]),
        ],
        "categories",
      ),
    );
    const labels = chart.findAll('[data-margin-label^="line-"]');
    const positions: number[] = [];
    for (const label of labels)
      positions.push(Number(/,([-\d.]+)\)/.exec(label.attributes("transform") ?? "")?.[1]));
    positions.sort((first, second) => first - second);
    expect((positions[1] ?? 0) - (positions[0] ?? 0)).toBeGreaterThanOrEqual(16);
    expect((positions[2] ?? 0) - (positions[1] ?? 0)).toBeGreaterThanOrEqual(16);
    expect(labels[2]?.text()).toBe("a very long con…");
    expect(labels[0]?.get("circle").classes()).toContain("fill-dusty-oxblood");
  });

  it("reads each line's values at a moment in tabular numbers, from the keyboard", async () => {
    const chart = draw(prepareChart([series("cpu", [0.2, 0.4, 0.3])], "single"));
    expect(chart.find("[data-readout]").exists()).toBe(false);
    await chart.get('[role="group"]').trigger("keydown", { key: "End" });
    let readout = chart.get("[data-readout]");
    expect(readout.classes()).toContain("tabular-nums");
    expect(readout.text()).toContain("11:02");
    expect(readout.text()).toContain("30%");
    expect(readout.text()).toContain("15%–45%");
    await chart.get('[role="group"]').trigger("keydown", { key: "ArrowLeft" });
    readout = chart.get("[data-readout]");
    expect(readout.text()).toContain("11:01");
    expect(readout.text()).toContain("40%");
    await chart.get('[role="group"]').trigger("keydown", { key: "Escape" });
    expect(chart.find("[data-readout]").exists()).toBe(false);
  });

  it("reads the moment under the pointer", async () => {
    const chart = draw(prepareChart([series("cpu", [0.2, 0.4, 0.3])], "single"));
    const surface = chart.get("rect");
    vi.spyOn(surface.element, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 456, 164));
    // 640 wide less the margins: 456px for two minutes; the first point is at 0.
    await surface.trigger("pointermove", { clientX: 10 });
    expect(chart.get("[data-readout]").text()).toContain("11:00");
    await surface.trigger("pointerleave");
    expect(chart.find("[data-readout]").exists()).toBe(false);
  });

  it("names the chart and says its latest values for assistive technology", () => {
    const chart = draw(prepareChart([series("cpu", [0.2, 0.4, 0.3])], "single"));
    const group = chart.get('[role="group"]');
    expect(group.attributes("aria-label")).toBe("CPU over the last hour");
    const description = chart.get(`#${CSS.escape(group.attributes("aria-describedby") ?? "")}`);
    expect(description.text()).toContain("Latest: cpu 30%.");
  });
});
