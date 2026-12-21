import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { Topic } from "../../api/live.gen";
import type { Panel } from "../../api/screen.gen";
import { type ScreenDataSources } from "../../screens/dataSources";
import type { MetricsHistory, MetricsPoint } from "../../screens/metrics";
import { GatheringMilliseconds } from "../../screens/refetchSoon";
import { galleryPanel } from "../../testing/gallery";
import {
  mountWithScreens,
  never,
  stubResizeObserver,
  testLiveChannel,
  type TestLiveChannel,
  testSources,
} from "../../testing/screenTesting";
import PanelHost from "./PanelHost.vue";

let wrapper: VueWrapper | undefined;
let live: TestLiveChannel;

beforeEach(() => {
  // Refetches wait a moment for more of what asks for them: `settle` has it pass.
  vi.useFakeTimers({
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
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

async function host(panel: Panel, sources: ScreenDataSources) {
  wrapper = await mountWithScreens(PanelHost, { screenId: "s", panel }, sources, { live });
  await settle();
  return wrapper;
}

/** Waits until what was asked for just now is fetched and shown. */
async function settle() {
  await vi.advanceTimersByTimeAsync(GatheringMilliseconds);
  await flushPromises();
}

/** The hub drops and the channel comes back: every panel refetches. */
async function reconnect() {
  live.setState("reconnecting");
  live.setState("live");
  await settle();
}

const NasState: Topic = { kind: "machineState", machineId: "nas" };
const CpuTopic: Topic = { kind: "metricSamples", machineId: "nas", series: "core.cpu_usage_ratio" };
const NasEvents: Topic = { kind: "moduleEvents", machineId: "nas" };

const versionStat: Panel = {
  ...galleryPanel("agent-version"),
  live: { topic: "machineState", machine: { value: "nas" } },
};

const CpuNow: Panel = {
  id: "cpu-now",
  type: "stat",
  title: "CPU now",
  layout: { span: 3 },
  binding: {
    kind: "metrics",
    machine: { value: "nas" },
    series: ["core.cpu_usage_ratio"],
    range: "1h",
  },
  live: { topic: "metricSamples", machine: { value: "nas" }, series: ["core.cpu_usage_ratio"] },
};

function cpuHistory(): MetricsHistory {
  const now = Date.now();
  return {
    pointIntervalMilliseconds: 15_000,
    series: [{ name: "core.cpu_usage_ratio", labels: {}, points: [[now - 1000, 0.2, 0.2, 0.2]] }],
  };
}

// AC-13: panels follow their live topics and update in place.
describe("a panel with a live topic", () => {
  it("follows its topics while it's on screen, and drops them when it leaves", async () => {
    await host(versionStat, testSources({ fetchOperation: () => never() }));
    expect(live.followed()).toEqual(["machineState/nas"]);
    wrapper?.unmount();
    wrapper = undefined;
    expect(live.followed()).toEqual([]);
  });

  it("appends metric samples to its series in place, without fetching again", async () => {
    const fetchMetrics = vi.fn(() => Promise.resolve(cpuHistory()));
    const shown = await host(CpuNow, testSources({ fetchMetrics }));
    expect(shown.text()).toContain("20%");

    live.emit(CpuTopic, { samples: [{ labels: {}, time: Date.now(), value: 0.57 }] });
    await settle();
    expect(shown.text()).toContain("57%");
    expect(fetchMetrics).toHaveBeenCalledOnce();
  });

  it("drops samples it can't read, and keeps what it shows", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const shown = await host(
      CpuNow,
      testSources({ fetchMetrics: () => Promise.resolve(cpuHistory()) }),
    );
    live.emit(CpuTopic, { samples: [{ labels: {}, time: "now", value: 0.57 }] });
    await settle();
    expect(shown.text()).toContain("20%");
    expect(warn).toHaveBeenCalledOnce();
  });

  // Fix round 2, W1: a browser clock behind the hub's drops every sample
  // as "in the future"; the panel stops moving, and the console says why,
  // once.
  it("says once in the console when it drops samples for their date", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const shown = await host(
      CpuNow,
      testSources({ fetchMetrics: () => Promise.resolve(cpuHistory()) }),
    );
    const hubAhead = Date.now() + 5 * 60_000;
    for (let second = 0; second < 3; second += 1) {
      live.emit(CpuTopic, {
        samples: [{ labels: {}, time: hubAhead + second * 1000, value: 0.57 }],
      });
    }
    await settle();
    expect(shown.text()).toContain("20%");
    expect(warn).toHaveBeenCalledOnce();
    expect(warn.mock.calls[0]?.[0]).toContain("clock");
  });

  it("refetches its binding on a machine state event, showing the old value meanwhile", async () => {
    let answerRefetch: (answer: unknown) => void = () => undefined;
    const fetchOperation = vi
      .fn<ScreenDataSources["fetchOperation"]>()
      .mockResolvedValueOnce({ version: "v1.0.0" })
      .mockReturnValueOnce(
        new Promise((resolve) => {
          answerRefetch = resolve;
        }),
      );
    const shown = await host(versionStat, testSources({ fetchOperation }));
    live.emit(NasState, {});
    await settle();
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    expect(shown.text()).toContain("v1.0.0");
    expect(shown.text()).not.toContain("Loading");
    answerRefetch({ version: "v1.1.0" });
    await settle();
    expect(shown.text()).toContain("v1.1.0");
  });

  it("refetches a metrics panel on samples of a series its binding doesn't show", async () => {
    const fetchMetrics = vi.fn(() => Promise.resolve(cpuHistory()));
    const uptime: Topic = {
      kind: "metricSamples",
      machineId: "nas",
      series: "core.uptime_seconds",
    };
    await host(
      {
        ...CpuNow,
        live: {
          topic: "metricSamples",
          machine: { value: "nas" },
          series: ["core.uptime_seconds"],
        },
      },
      testSources({ fetchMetrics }),
    );
    live.emit(uptime, { samples: [{ labels: {}, time: Date.now(), value: 1 }] });
    await settle();
    expect(fetchMetrics).toHaveBeenCalledTimes(2);
  });

  it("follows only the module and event it's narrowed to", async () => {
    const fetchOperation = vi.fn(() => Promise.resolve({ version: "v1.0.0" }));
    await host(
      {
        ...versionStat,
        live: {
          topic: "moduleEvents",
          machine: { value: "nas" },
          module: "backup",
          event: "snapshot_taken",
        },
      },
      testSources({ fetchOperation }),
    );
    live.emit(NasEvents, { module: "docker", event: "snapshot_taken", time: 1, summary: "" });
    live.emit(NasEvents, { module: "backup", event: "image_pulled", time: 1, summary: "" });
    await settle();
    expect(fetchOperation).toHaveBeenCalledOnce();
    live.emit(NasEvents, { module: "backup", event: "snapshot_taken", time: 1, summary: "" });
    await settle();
    expect(fetchOperation).toHaveBeenCalledTimes(2);
  });
});

// m1/host-screens AC-9: the chart panel takes live samples at 1 h.
describe("a chart with a live topic", () => {
  const start = Date.UTC(2026, 11, 1, 11);
  const coreTopic: Topic = {
    kind: "metricSamples",
    machineId: "nas",
    series: "core.cpu_core_usage_ratio",
  };
  const coresChart: Panel = {
    id: "cores",
    type: "chart",
    title: "Cores",
    layout: { span: 6 },
    options: { seriesKind: "categories", labelKey: "core" },
    binding: {
      kind: "metrics",
      machine: { value: "nas" },
      series: ["core.cpu_core_usage_ratio"],
      range: "1h",
    },
    live: {
      topic: "metricSamples",
      machine: { value: "nas" },
      series: ["core.cpu_core_usage_ratio"],
    },
  };

  beforeEach(() => {
    vi.setSystemTime(start + 60_000);
  });

  /** A history of cores, the first the busiest, with a point 0, 15 and 30 s after the start. */
  function coreHistory(coreCount: number): MetricsHistory {
    const history: MetricsHistory = { pointIntervalMilliseconds: 15_000, series: [] };
    for (let core = 0; core < coreCount; core += 1) {
      const ratio = 0.9 - core * 0.1;
      const points: MetricsPoint[] = [];
      for (const second of [0, 15, 30]) points.push([start + second * 1000, ratio, ratio, ratio]);
      history.series.push({
        name: "core.cpu_core_usage_ratio",
        labels: { core: String(core) },
        points,
      });
    }
    return history;
  }

  function lineStarts(shown: VueWrapper): number {
    const path = shown.get("[data-line]").attributes("d") ?? "";
    return path.split("M").length - 1;
  }

  it("breaks its line where a sample comes long after the history", async () => {
    const shown = await host(
      coresChart,
      testSources({ fetchMetrics: () => Promise.resolve(coreHistory(1)) }),
    );
    expect(lineStarts(shown)).toBe(1);
    live.emit(coreTopic, {
      samples: [
        { labels: { core: "0" }, time: start + 68_000, value: 0.5 },
        { labels: { core: "0" }, time: start + 83_000, value: 0.5 },
      ],
    });
    await settle();
    expect(lineStarts(shown)).toBe(2);
  });

  it("goes on with its line where a sample follows in time", async () => {
    const shown = await host(
      coresChart,
      testSources({ fetchMetrics: () => Promise.resolve(coreHistory(1)) }),
    );
    live.emit(coreTopic, {
      samples: [{ labels: { core: "0" }, time: start + 45_000, value: 0.5 }],
    });
    await settle();
    expect(lineStarts(shown)).toBe(1);
    expect(shown.text()).toContain("latest 50%");
  });

  it("keeps each color until the next fetch, whatever the samples say", async () => {
    const shown = await host(
      coresChart,
      testSources({ fetchMetrics: () => Promise.resolve(coreHistory(6)) }),
    );
    const labels = () => shown.findAll("[data-margin-label]").map((label) => label.text());
    const before = [...labels()].sort();
    expect(before).toEqual(["0", "1", "2", "3", "4", "Other (sum)"]);
    // The sixth, in Other, is now the busiest by far.
    live.emit(coreTopic, {
      samples: [{ labels: { core: "5" }, time: start + 45_000, value: 100 }],
    });
    await settle();
    expect([...labels()].sort()).toEqual(before);
    expect(shown.text()).toContain("highest 10000%");
  });
});

const Echo = {
  kind: "capability",
  module: "diagnostics",
  capability: "echo",
  machine: { value: "nas" },
} as const;

/** A fetchOperation whose answers the test gives, one call at a time. */
function answeredByTest() {
  const answers: ((answer: unknown) => void)[] = [];
  const signals: AbortSignal[] = [];
  const fetchOperation = vi.fn<ScreenDataSources["fetchOperation"]>(
    (_, signal) =>
      new Promise((resolve) => {
        answers.push(resolve);
        signals.push(signal);
      }),
  );
  async function answer(call: number, version: string) {
    answers[call]?.({ version });
    await settle();
  }
  return { fetchOperation, signals, answer };
}

// AC-13 (fix round 1, W2): event data is hostile, and so is its rate; a
// burst of events can't abort fetches or keep the panel from ever showing
// an answer.
describe("refetches from events", () => {
  it("run one at a time, never aborted, with at most one more after the one in flight", async () => {
    const { fetchOperation, signals, answer } = answeredByTest();
    const shown = await host(versionStat, testSources({ fetchOperation }));
    await answer(0, "v1.0.0");

    for (let event = 0; event < 5; event += 1) live.emit(NasState, {});
    await settle();
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    for (let event = 0; event < 5; event += 1) live.emit(NasState, {});
    await settle();
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    await answer(1, "v1.1.0");
    expect(shown.text()).toContain("v1.1.0");
    // The events during the fetch asked for one more, now under way.
    expect(fetchOperation).toHaveBeenCalledTimes(3);

    for (let event = 0; event < 5; event += 1) live.emit(NasState, {});
    await answer(2, "v1.2.0");
    expect(shown.text()).toContain("v1.2.0");
    await answer(3, "v1.3.0");
    expect(shown.text()).toContain("v1.3.0");
    expect(fetchOperation).toHaveBeenCalledTimes(4);
    expect(signals.some((signal) => signal.aborted)).toBe(false);
  });
});

// AC-13 (fix round 1, W8): a panel refetches once its topic's subscription
// is acknowledged, so a change between its first fetch and the subscription
// isn't missed.
describe("once its topic's subscription is acknowledged", () => {
  it("a panel refetches", async () => {
    const fetchOperation = vi.fn(() => Promise.resolve({ version: "v1.0.0" }));
    await host(versionStat, testSources({ fetchOperation }));
    expect(fetchOperation).toHaveBeenCalledOnce();
    live.acknowledge(NasState);
    await settle();
    expect(fetchOperation).toHaveBeenCalledTimes(2);
  });

  it("a panel still on its first fetch fetches again once that's done, without aborting it", async () => {
    const { fetchOperation, signals, answer } = answeredByTest();
    const shown = await host(versionStat, testSources({ fetchOperation }));
    live.acknowledge(NasState);
    await settle();
    expect(fetchOperation).toHaveBeenCalledOnce();
    await answer(0, "v1.0.0");
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    await answer(1, "v1.1.0");
    expect(shown.text()).toContain("v1.1.0");
    expect(signals[0]?.aborted).toBe(false);
  });

  it("a capability-bound panel doesn't run again", async () => {
    const runCapability = vi.fn(() =>
      Promise.resolve({ result: { message: "hello" }, durationMilliseconds: 5 }),
    );
    await host(
      {
        id: "echo",
        type: "stat",
        title: "Echo",
        layout: { span: 4 },
        binding: Echo,
        options: { pointer: "/message" },
        live: { topic: "moduleEvents", machine: { value: "nas" } },
      },
      testSources({ runCapability }),
    );
    live.acknowledge(NasEvents);
    await settle();
    expect(runCapability).toHaveBeenCalledOnce();
  });
});

// AC-13: after a reconnect, what's on screen refetches; per the task 10c
// ruling, that and Retry are the only things that run a capability again.
describe("after the live channel reconnects", () => {
  it("every panel that loads refetches, live topic or not", async () => {
    const fetchOperation = vi.fn(() => Promise.resolve({ version: "v1.0.0" }));
    await host(galleryPanel("agent-version"), testSources({ fetchOperation }));
    expect(fetchOperation).toHaveBeenCalledOnce();
    await reconnect();
    expect(fetchOperation).toHaveBeenCalledTimes(2);
  });

  it("a capability-bound panel runs again, though no event runs it", async () => {
    const runCapability = vi.fn(() =>
      Promise.resolve({ result: { message: "hello" }, durationMilliseconds: 5 }),
    );
    const capabilityStat: Panel = {
      id: "echo",
      type: "stat",
      title: "Echo",
      layout: { span: 4 },
      binding: Echo,
      options: { pointer: "/message" },
      live: { topic: "moduleEvents", machine: { value: "nas" } },
    };
    await host(capabilityStat, testSources({ runCapability }));
    live.emit(NasEvents, { module: "diagnostics", event: "echoed", time: 1, summary: "" });
    await settle();
    expect(runCapability).toHaveBeenCalledOnce();
    await reconnect();
    expect(runCapability).toHaveBeenCalledTimes(2);
  });

  it("a form never runs its capability", async () => {
    const runCapability = vi.fn(() => Promise.resolve({ result: {}, durationMilliseconds: 5 }));
    await host(
      {
        ...galleryPanel("connection-check"),
        binding: Echo,
        live: { topic: "moduleEvents", machine: { value: "nas" } },
      },
      testSources({ runCapability }),
    );
    live.emit(NasEvents, { module: "diagnostics", event: "echoed", time: 1, summary: "" });
    await reconnect();
    expect(runCapability).not.toHaveBeenCalled();
  });
});
