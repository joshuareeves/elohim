import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { defineComponent, h, ref } from "vue";

import type { Topic } from "../../api/live.gen";
import type { Panel } from "../../api/screen.gen";
import type { MetricsHistory, MetricsPoint, MetricsRange } from "../../screens/metrics";
import {
  mountWithScreens,
  stubResizeObserver,
  testLiveChannel,
  type TestLiveChannel,
  testSources,
} from "../../testing/screenTesting";
import { provideChartSection } from "../chart/chartSection";
import PanelHost from "../screen/PanelHost.vue";

const CpuSeries = "core.cpu_usage_ratio";
const TemperatureSeries = "core.temperature_celsius";

function metricsPanel(id: string, type: "chart" | "groupedTemperatures", series: string): Panel {
  return {
    id,
    type,
    title: id,
    layout: { span: 6 },
    binding: { kind: "metrics", machine: { value: "nas" }, series: [series], range: "1h" },
    live: { topic: "metricSamples", machine: { value: "nas" }, series: [series] },
  };
}

const cpuPanel = metricsPanel("cpu", "chart", CpuSeries);
const temperaturePanel = metricsPanel("temperatures", "groupedTemperatures", TemperatureSeries);

// m1/host-screens AC-9: the panels of a section show its time span.
describe("the metrics panels of a section", () => {
  const start = Date.UTC(2026, 11, 1, 11);
  const now = start + 3_600_000;
  let live: TestLiveChannel;
  let wrapper: VueWrapper | undefined;

  beforeEach(() => {
    // Only the date: the section's clock doesn't tick unless the test waits.
    vi.useFakeTimers({ toFake: ["Date"], now });
    stubResizeObserver();
    live = testLiveChannel();
  });
  afterEach(() => {
    wrapper?.unmount();
    wrapper = undefined;
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  /** Mounts both panels in one section, each with a point at these times. */
  async function mountSection(times: number[]): Promise<VueWrapper> {
    const points: MetricsPoint[] = [];
    for (const time of times) points.push([time, 0.5, 0.5, 0.5]);
    const section = defineComponent({
      setup() {
        provideChartSection(ref<MetricsRange>("1h"));
        return () =>
          [cpuPanel, temperaturePanel].map((panel) =>
            h(PanelHost, { key: panel.id, screenId: "s", panel }),
          );
      },
    });
    const sources = testSources({
      fetchMetrics: ({ series: [name = ""] }) => {
        const history: MetricsHistory = {
          pointIntervalMilliseconds: 15_000,
          series: [{ name, labels: {}, points }],
        };
        return Promise.resolve(history);
      },
    });
    wrapper = await mountWithScreens(section, {}, sources, { live });
    return wrapper;
  }

  /** The horizontal positions a panel's first line goes through, in its plot. */
  function positions(shown: VueWrapper, panelId: string): number[] {
    const path = shown.get(`[data-panel="${panelId}"] [data-line]`).attributes("d") ?? "";
    const found: number[] = [];
    for (const match of path.matchAll(/[ML](-?[\d.]+),/g)) found.push(Number(match[1]));
    return found;
  }

  /** How wide a panel's first plot is, which its labels decide. */
  function plotWidth(shown: VueWrapper, panelId: string): number {
    return Number(shown.get(`[data-panel="${panelId}"] svg rect`).attributes("width"));
  }

  it.each(["cpu", "temperatures"])(
    "leave out points older than the span: no line of %s starts left of the plot",
    async (panelId) => {
      const shown = await mountSection([start - 15_000, start, start + 15_000]);
      const drawn = positions(shown, panelId);
      expect(drawn).toHaveLength(2);
      expect(drawn[0]).toBe(0);
    },
  );

  it.each([
    [CpuSeries, "cpu", "temperatures"],
    [TemperatureSeries, "temperatures", "cpu"],
  ])(
    "show a live sample of %s at once, on one axis, before the section's clock ticks",
    async (series, panelId, otherId) => {
      const shown = await mountSection([now - 15_000, now]);
      expect(positions(shown, panelId).at(-1)).toBe(plotWidth(shown, panelId));

      // The host's clock is a little ahead of this browser's, too.
      const topic: Topic = { kind: "metricSamples", machineId: "nas", series };
      live.emit(topic, { samples: [{ labels: {}, time: now + 15_000, value: 0.6 }] });
      await flushPromises();
      const drawn = positions(shown, panelId);
      expect(drawn).toHaveLength(3);
      expect(drawn.at(-1)).toBe(plotWidth(shown, panelId));
      // The other chart's axis moved along: its last point is 15 s from the end.
      expect(positions(shown, otherId).at(-1)).toBeCloseTo(
        plotWidth(shown, otherId) * (1 - 15 / 3600),
        2,
      );
    },
  );

  it("don't reach for a point dated more than a minute ahead", async () => {
    const shown = await mountSection([now - 15_000, now, now + 60_001]);
    expect(positions(shown, "cpu")).toHaveLength(2);
    expect(positions(shown, "cpu").at(-1)).toBe(plotWidth(shown, "cpu"));
  });
});
