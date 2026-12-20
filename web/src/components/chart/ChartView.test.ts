import { readFileSync } from "node:fs";

import { type DOMWrapper, flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { defineComponent, h, nextTick, ref } from "vue";

import type { MetricsPoint, MetricsRange } from "../../screens/metrics";
import { stubResizeObserver } from "../../testing/screenTesting";
import {
  type ChartLine,
  chartPoints,
  type ChartSeries,
  type ChartThreshold,
  prepareChart,
} from "./chartModel";
import { provideChartSection } from "./chartSection";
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

/** A series with a point each minute, its band 50% either way; an undefined average leaves its minute out. */
function series(
  key: string,
  averages: (number | undefined)[],
  extra: Partial<ChartSeries> = {},
): ChartSeries {
  const points: MetricsPoint[] = [];
  for (const [pointIndex, average] of averages.entries()) {
    if (average !== undefined)
      points.push([start + pointIndex * 60_000, average, average * 0.5, average * 1.5]);
  }

  return {
    key,
    name: key,
    points: chartPoints({ name: "core.example", labels: {}, points }, 60_000),
    ...extra,
  };
}

/** Gives each observed chart its width, in the order they were mounted. */
const Resizes: ((width: number) => void)[] = [];

/** A ResizeObserver that fires when the test resizes a chart. */
class TestResizeObserver {
  readonly #onResize: ResizeObserverCallback;

  constructor(onResize: ResizeObserverCallback) {
    this.#onResize = onResize;
  }

  observe(target: Element) {
    Resizes.push((width) => {
      const entry = {
        contentRect: new DOMRect(0, 0, width, 200),
        target,
      } as unknown as ResizeObserverEntry;
      this.#onResize([entry], this as unknown as ResizeObserver);
    });
  }

  disconnect() {
    return undefined;
  }
}

/** How many unbroken pieces a path has. */
function pieces(path: Pick<DOMWrapper<Element>, "attributes">): number {
  return (path.attributes("d") ?? "").split("M").length - 1;
}

/** How wide a chart's plot is, which its labels decide. */
function plotWidth(chart: Pick<DOMWrapper<Element>, "get">): number {
  return Number(chart.get("svg rect").attributes("width"));
}

function draw(lines: ChartLine[], thresholds: ChartThreshold[] = []) {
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

  // Spec review S1: the third shade used to be border-strong, which vanished on a card.
  it("draws every part of a whole as an area in a grey that stays visible, without a band", () => {
    const chart = draw(
      prepareChart(
        [series("used", [0.5, 0.5]), series("cached", [0.3, 0.3]), series("free", [0.1, 0.1])],
        "partsOfWhole",
      ),
    );
    const layers: string[] = [];
    for (const layer of chart.findAll("[data-layer]")) {
      layers.push(layer.classes().join(" "));
      expect(Number(layer.attributes("fill-opacity"))).toBeGreaterThanOrEqual(0.25);
    }
    expect(layers).toEqual(["fill-text", "fill-text-2", "fill-text-secondary"]);
    expect(chart.find("[data-band]").exists()).toBe(false);
  });

  // m1/host-screens AC-9: the areas can be told apart without their lines.
  it("fills each part clearly apart from the next, and from the card", () => {
    const tokens = readFileSync("src/tokens.css", "utf8");
    const channel = (name: string) =>
      parseInt(new RegExp(`--color-${name}: #(..)`).exec(tokens)?.[1] ?? "", 16);
    const luminance = (grey: number) => ((grey / 255 + 0.055) / 1.055) ** 2.4;
    const card = channel("card");
    const chart = draw(
      prepareChart(
        [series("used", [0.5, 0.5]), series("cached", [0.3, 0.3]), series("free", [0.1, 0.1])],
        "partsOfWhole",
      ),
    );
    const fills: number[] = [];
    for (const layer of chart.findAll("[data-layer]")) {
      const grey = channel((layer.classes()[0] ?? "").replace("fill-", ""));
      fills.push(luminance(card + (grey - card) * Number(layer.attributes("fill-opacity"))));
    }
    fills.push(luminance(card));
    expect(fills).toHaveLength(4);
    for (const [fillIndex, fill] of fills.slice(1).entries())
      expect(((fills[fillIndex] ?? 0) + 0.05) / (fill + 0.05)).toBeGreaterThan(1.5);
  });

  // How many thresholds there are is up to the agent: a sensor's limits.
  it("doesn't grow with its thresholds", () => {
    const lines = prepareChart([series("cpu", [0.2, 0.4])], "single");
    const height = draw(lines).get("svg").attributes("height");
    wrapper?.unmount();
    const thresholds: ChartThreshold[] = [];
    for (let limit = 0; limit < 400; limit += 1)
      thresholds.push({ value: limit / 400, severity: "warning" });
    const chart = draw(lines, thresholds);
    expect(chart.get("svg").attributes("height")).toBe(height);
    // Nor do its labels spill over what's above the chart.
    const labels = chart.findAll("[data-margin-label]");
    expect(labels.length).toBeGreaterThan(1);
    for (const label of labels) {
      const position = /,([-\d.]+)\)/.exec(label.attributes("transform") ?? "")?.[1];
      expect(Number(position)).toBeGreaterThanOrEqual(0);
    }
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
      { value: 0.8, severity: "warning", label: "Sustained heavy load from everything on it" },
    ]);
    const label = chart.get('[data-margin-label="threshold-warning-0.8"]');
    expect(label.get("text").element.firstChild?.textContent?.trim()).toMatch(
      /^Sustained heavy load .+… 80%$/,
    );
    // All of it is in the tooltip.
    expect(label.get("title").text()).toBe("Sustained heavy load from everything on it 80%");
  });

  // m1/host-screens AC-10: in a short form where several share it.
  it("says whose a threshold is where that isn't all of the chart", () => {
    const chart = draw(prepareChart([series("sda", [0.2])], "single"), [
      { value: 0.6, severity: "warning", label: "High", sources: ["drivetemp"] },
      { value: 0.7, severity: "critical", sources: ["drivetemp", "nvme_composite", "nvme_2"] },
      { value: 0.8, severity: "warning", label: "High", sources: ["x".repeat(500)] },
    ]);
    const textOf = (key: string) =>
      chart
        .get(`[data-margin-label="threshold-${key}"] text`)
        .element.firstChild?.textContent?.trim();
    expect(textOf("warning-0.6")).toBe("High 60% (drivetemp)");
    expect(textOf("critical-0.7")).toBe("Critical 70% (drivetemp +2)");
    expect(chart.get('[data-margin-label="threshold-critical-0.7"] title').text()).toBe(
      "Critical 70% (drivetemp, nvme_composite, nvme_2)",
    );
    expect(textOf("warning-0.8")).toMatch(/^High 80% \(x{5,20}…\)$/);
  });

  // Spec review S8: the axis and the readout read times the same way.
  it("labels the time axis in the readout's 24-hour format", async () => {
    const averages: number[] = [];
    for (let minute = 0; minute <= 120; minute += 1) averages.push(0.5);
    const chart = draw(prepareChart([series("cpu", averages)], "single"));
    const ticks: string[] = [];
    for (const tick of chart.findAll('svg text[text-anchor="middle"]:not([data-peak])'))
      ticks.push(tick.text());
    expect(ticks).toContain("12:00");
    expect(ticks.join(" ")).not.toMatch(/AM|PM/);
    await chart.get('[role="group"]').trigger("keydown", { key: "End" });
    expect(chart.get("[data-readout]").text()).toContain("13:00");
  });

  it("names no minute twice where the axis has room for steps of half a minute", async () => {
    vi.stubGlobal("ResizeObserver", TestResizeObserver);
    Resizes.length = 0;
    const chart = draw(prepareChart([series("cpu", [0.5, 0.5, 0.5, 0.5, 0.5, 0.5])], "single"));
    Resizes[0]?.(1200);
    await nextTick();
    const ticks: string[] = [];
    for (const tick of chart.findAll('svg text[text-anchor="middle"]:not([data-peak])'))
      ticks.push(tick.text());
    expect(ticks).toEqual(["11:00", "11:01", "11:02", "11:03", "11:04", "11:05"]);
  });

  // m1/host-screens AC-9: a threshold of a whole is for its first part, so free memory never "breaches" one.
  it("marks a breach in a stack on its first part only", () => {
    const draws = (used: number, free: number) =>
      draw(prepareChart([series("used", [used]), series("free", [free])], "partsOfWhole"), [
        { value: 0.9, severity: "warning" },
      ]).findAll("[data-peak]").length;
    expect(draws(0.2, 0.95)).toBe(0);
    wrapper?.unmount();
    expect(draws(0.95, 0.05)).toBe(1);
  });

  it("labels each line directly at its end, spread apart", () => {
    const chart = draw(
      prepareChart(
        [
          series("first", [0.5]),
          series("second", [0.5]),
          series("a very long name of a container in a stack", [0.5]),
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
    expect(labels[2]?.get("text").element.firstChild?.textContent?.trim()).toMatch(
      /^a very long name of a .*…$/,
    );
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
    // Neither a value and its unit nor a range wraps.
    const figures = readout.findAll("p:last-child > span:not(:first-child)");
    expect(figures).toHaveLength(2);
    for (const figure of figures) expect(figure.classes()).toContain("whitespace-nowrap");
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
    vi.spyOn(surface.element, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 400, 164));
    // Wherever the plot is on the page, its left edge is the first point's.
    await surface.trigger("pointermove", { clientX: 10 });
    expect(chart.get("[data-readout]").text()).toContain("11:00");
    await surface.trigger("pointerleave");
    expect(chart.find("[data-readout]").exists()).toBe(false);
  });

  // m1/host-screens AC-9: a screen reader gets the range and the extremes too.
  it("names the chart and says its range and values for assistive technology", () => {
    const chart = draw(prepareChart([series("cpu", [0.2, 0.4, 0.3])], "single"));
    const group = chart.get('[role="group"]');
    expect(group.attributes("aria-label")).toBe("CPU over the last hour");
    const description = chart.get(`#${CSS.escape(group.attributes("aria-describedby") ?? "")}`);
    expect(description.text()).toContain(
      "From 11:00 to 11:02. cpu: latest 30%, lowest 10%, highest 60%.",
    );
  });

  it("says which day where the range is a day", () => {
    const day: ChartLine[] = prepareChart([series("cpu", [0.2, 0.2])], "single");
    const [line] = day;
    const [first, last] = line?.points ?? [];
    if (first === undefined || last === undefined) throw new Error("the line has two points");
    last.time = first.time + 86_400_000;
    expect(draw(day).text()).toContain("From Tue 1 Dec, 11:00 to Wed 2 Dec, 11:00.");
  });
});

// m1/host-screens AC-9: lines and bands break where data is missing.
describe("a chart with missing data", () => {
  const gap = [undefined, undefined, undefined];

  it("breaks the line and its band", () => {
    const chart = draw(prepareChart([series("cpu", [0.2, 0.4, ...gap, 0.3, 0.2])], "single"));
    expect(pieces(chart.get("[data-line]"))).toBe(2);
    expect(pieces(chart.get("[data-band]"))).toBe(2);
    expect(chart.find("[data-lone-point]").exists()).toBe(false);
  });

  it("draws a point between two gaps as a dot", () => {
    const chart = draw(
      prepareChart([series("cpu", [0.2, 0.4, ...gap, 0.3, ...gap, 0.2, 0.2])], "single"),
    );
    expect(pieces(chart.get("[data-line]"))).toBe(2);
    expect(chart.findAll("[data-lone-point]")).toHaveLength(1);
    expect(chart.get("[data-lone-point]").classes()).toContain("fill-text-2");
  });

  it("breaks only the side of a mirrored pair that has the gap", () => {
    const chart = draw(
      prepareChart(
        [
          series("receive", [0.2, 0.4, ...gap, 0.3, 0.2]),
          series("transmit", [0.2, 0.2, 0.2, 0.2, 0.2, 0.2, 0.2]),
        ],
        "pair",
      ),
    );
    expect(pieces(chart.get('[data-series="receive"] [data-line]'))).toBe(2);
    expect(pieces(chart.get('[data-series="transmit"] [data-line]'))).toBe(1);
  });

  it("reads no data for a line without a point near the moment", async () => {
    const chart = draw(
      prepareChart([series("a", [0.2, 0.2, 0.2, 0.2]), series("b", [0.4])], "categories"),
    );
    await chart.get('[role="group"]').trigger("keydown", { key: "End" });
    const rows = chart.findAll("[data-readout] p");
    expect(rows[1]?.text()).toContain("20%");
    expect(rows[2]?.text()).toBe("bno data");
    expect(chart.findAll("[data-crosshair] circle")).toHaveLength(1);
  });

  it("reads no data where the pointer is in a gap", async () => {
    const chart = draw(prepareChart([series("cpu", [0.2, ...gap, ...gap, 0.3, 0.3])], "single"));
    const surface = chart.get("rect");
    vi.spyOn(surface.element, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 400, 164));
    // Eight minutes are shown: halfway between the third and the fourth.
    await surface.trigger("pointermove", { clientX: (plotWidth(chart) / 8) * 3.5 });
    expect(chart.get("[data-readout]").text()).toBe("11:03cpuno data");
  });
});

describe("mirrored detail", () => {
  const chartLines: ChartLine[] = prepareChart(
    (() => {
      const interfaces: ChartSeries[] = [];
      for (const [place, sideName] of ["Receive", "Transmit"].entries()) {
        for (const name of ["a", "b", "c", "d", "e", "f"]) {
          interfaces.push(
            series(`${sideName}/${name}`, [0.5, 0.5], { name, place, category: name, sideName }),
          );
        }
      }
      return interfaces;
    })(),
    "pair",
  );

  it("names the sides of the axis, and an interface with its side in the readout", async () => {
    const chart = draw(chartLines);
    const sides: string[] = [];
    for (const side of chart.findAll("[data-side-name]")) sides.push(side.text());
    expect(sides).toEqual(["Receive", "Transmit"]);
    await chart.get('[role="group"]').trigger("keydown", { key: "End" });
    expect(chart.get("[data-readout]").text()).toContain("a Transmit50%");
  });

  it("grows so that its twelve labels don't overlap", () => {
    const positions: number[] = [];
    for (const label of draw(chartLines).findAll("[data-margin-label]"))
      positions.push(Number(/,([-\d.]+)\)/.exec(label.attributes("transform") ?? "")?.[1]));
    positions.sort((first, second) => first - second);
    expect(positions).toHaveLength(12);
    expect(positions[0]).toBeGreaterThanOrEqual(0);
    for (const [index, position] of positions.entries())
      if (index > 0) expect(position - (positions[index - 1] ?? 0)).toBeGreaterThanOrEqual(16);
  });
});

// m1/host-screens AC-9: the disks' small lines, and charts in a narrow card.
describe("a chart in little room", () => {
  beforeEach(() => {
    Resizes.length = 0;
    vi.stubGlobal("ResizeObserver", TestResizeObserver);
  });

  /** The labels of the time axis with where they are. */
  function timeLabels() {
    const labels: { x: number; text: string }[] = [];
    for (const label of wrapper?.findAll('svg text[text-anchor="middle"]:not([data-peak])') ?? [])
      labels.push({ x: Number(label.attributes("x")), text: label.text() });
    return labels;
  }

  it.each([1200, 640, 430, 320, 222])(
    "keeps the labels of a week's axis apart at %d px, and names days alone",
    async (width) => {
      const hours: number[] = [];
      for (let hour = 0; hour <= 168; hour += 1) hours.push(0.5);
      const points = hours.map((average, hour) => ({
        time: start + hour * 3_600_000,
        average,
        minimum: average,
        maximum: average,
        interval: 3_600_000,
      }));
      draw(prepareChart([{ key: "cpu", name: "cpu", points }], "single"));
      Resizes[0]?.(width);
      await nextTick();
      const labels = timeLabels();
      expect(labels.length).toBeGreaterThan(0);
      for (const [index, label] of labels.entries()) {
        // "Wed 25 Nov" is about 66 px wide.
        expect(label.x - (labels[index - 1]?.x ?? -Infinity)).toBeGreaterThan(70);
        expect(label.text).toMatch(/^\w{3} \d{1,2} \w{3}$/);
      }
    },
  );

  it("is as narrow as its card when it's small, without axis labels, up to its highest value", async () => {
    const chart = mount(ChartView, {
      props: {
        lines: prepareChart([series("/", [0.5, 0.5])], "single"),
        unit: "ratio",
        thresholds: [],
        label: "Disk usage of /",
        isCompact: true,
        highest: 1,
      },
    });
    wrapper = chart;
    Resizes[0]?.(180);
    await nextTick();
    expect(chart.get("svg").attributes("width")).toBe("180");
    expect(chart.findAll("svg text")).toHaveLength(0);
    // Halfway up the 32 px, though nothing is above 75%.
    expect(chart.get("[data-line]").attributes("d")).toMatch(/^M0,16L/);
  });
});

// m1/host-screens AC-9: one time axis and one crosshair for a section.
describe("the charts of a section", () => {
  const now = start + 60 * 60_000;

  beforeEach(() => {
    vi.useFakeTimers({ now });
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  /** Mounts a chart of each of these lines, in one section. */
  function mountSection(charts: ChartLine[][], range = ref<MetricsRange>("1h")): VueWrapper {
    const section = mount(
      defineComponent({
        setup() {
          provideChartSection(range);
          return () =>
            charts.map((lines, index) =>
              h(ChartView, { key: index, lines, unit: "ratio", thresholds: [], label: "Chart" }),
            );
        },
      }),
      { attachTo: document.body },
    );
    wrapper = section;
    return section;
  }

  function drawSection(range = ref<MetricsRange>("1h")) {
    // Data from 11:00 to 11:02 only, and from 11:00 to 11:01.
    const charts = [
      prepareChart([series("cpu", [0.2, 0.4, 0.3])], "single"),
      prepareChart([series("load", [0.5, 0.6])], "single"),
    ];
    const [first, second] = mountSection(charts, range).findAll('[role="group"]');
    if (first === undefined || second === undefined) throw new Error("there are two charts");
    return { first, second };
  }

  /** Where a chart's line ends, in pixels of its plot. */
  function lineEnd(chart: DOMWrapper<Element>): number {
    const path = chart.get("[data-line]").attributes("d") ?? "";
    return Number(/L([\d.]+),[^L]*$/.exec(path)?.[1]);
  }

  it("show the picked range up to now, also where there's no data", async () => {
    const range = ref<MetricsRange>("1h");
    const { first, second } = drawSection(range);
    expect(lineEnd(first)).toBeCloseTo((2 / 60) * plotWidth(first), 1);
    expect(lineEnd(second)).toBeCloseTo((1 / 60) * plotWidth(second), 1);
    expect(first.text()).toContain("From 11:00 to 12:00.");
    expect(first.text()).toContain("no data since 11:02");

    range.value = "6h";
    await flushPromises();
    expect(lineEnd(first)).toBeCloseTo((302 / 360) * plotWidth(first), 1);
  });

  it("move on with the clock while no data comes", async () => {
    const { first } = drawSection();
    vi.advanceTimersByTime(60_000);
    await nextTick();
    expect(first.text()).toContain("From 11:01 to 12:01.");
    expect(lineEnd(first)).toBeCloseTo((1 / 60) * plotWidth(first), 1);
  });

  it("show the same moment, with the readout only on the one that's read", async () => {
    const { first, second } = drawSection();
    await first.trigger("keydown", { key: "End" });
    expect(first.find("[data-readout]").exists()).toBe(true);
    expect(second.find("[data-readout]").exists()).toBe(false);
    const crosshairX = (chart: DOMWrapper<Element>) =>
      Number(chart.get("[data-crosshair] line").attributes("x1")) / plotWidth(chart);
    expect(crosshairX(second)).toBeCloseTo(crosshairX(first), 5);
    // 11:02 is one interval past the second's last point: it still has its value there.
    expect(second.findAll("[data-crosshair] circle")).toHaveLength(1);

    // The second takes over, from the same moment.
    await second.trigger("keydown", { key: "ArrowLeft" });
    expect(second.get("[data-readout]").text()).toContain("11:01");
    expect(first.find("[data-readout]").exists()).toBe(false);
    // Leaving the first doesn't take it from the second.
    await first.trigger("blur");
    expect(second.find("[data-readout]").exists()).toBe(true);
    await second.trigger("keydown", { key: "Escape" });
    expect(wrapper?.find("[data-crosshair]").exists()).toBe(false);
  });

  // m1/host-screens AC-9: the plot gets what its labels leave, and the crosshair runs straight through a column.
  it("start and end their plots where the others of the same width do", async () => {
    Resizes.length = 0;
    vi.stubGlobal("ResizeObserver", TestResizeObserver);
    const short = prepareChart([series("cpu", [0.2])], "single");
    const long = prepareChart([series("the longest of the labels", [0.2])], "single");
    const wide = prepareChart([series("cpu", [123_456_789_012])], "single");
    const shown = mountSection([short, long, wide, short]);
    for (const [index, width] of [600, 600, 600, 700].entries()) Resizes[index]?.(width);
    await nextTick();
    await nextTick();
    const widthOf = (index: number) => plotWidth(shown.findAll('[role="group"]')[index] ?? shown);
    const edges: string[] = [];
    for (const chart of shown.findAll('[role="group"]')) {
      edges.push(
        `${chart.get("svg > g").attributes("transform") ?? ""} ${String(plotWidth(chart))}`,
      );
    }
    expect(new Set(edges.slice(0, 3)).size).toBe(1);
    // "15000000000000%" is far wider than the usual margin, and stays in the chart.
    const left = Number(/\((\d+),/.exec(edges[0] ?? "")?.[1]);
    expect(left).toBeGreaterThan(90);
    // The longest label, about 160 px, has its room at the right.
    expect(600 - left - widthOf(1)).toBeGreaterThan(160);
    expect(600 - left - widthOf(1)).toBeLessThan(200);
    // The wider one is in no column with them, and has only short labels.
    expect(widthOf(3)).toBeGreaterThan(580);

    // One that's hidden again counts no more.
    Resizes[1]?.(0);
    Resizes[2]?.(0);
    await nextTick();
    await nextTick();
    expect(widthOf(0)).toBeGreaterThan(480);
  });

  it("clear the crosshair when the pointer leaves", async () => {
    const { first, second } = drawSection();
    const surface = first.get("rect");
    vi.spyOn(surface.element, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 400, 164));
    await surface.trigger("pointermove", { clientX: plotWidth(first) / 2 });
    expect(first.get("[data-readout]").text()).toBe("11:30cpuno data");
    expect(Number(second.get("[data-crosshair] line").attributes("x1"))).toBeCloseTo(
      plotWidth(second) / 2,
      0,
    );
    expect(second.find("[data-crosshair] circle").exists()).toBe(false);
    await surface.trigger("pointerleave");
    expect(wrapper?.find("[data-crosshair]").exists()).toBe(false);
  });
});
