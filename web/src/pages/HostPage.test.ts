import { focusManager, type QueryClient } from "@tanstack/vue-query";
import { type DOMWrapper, flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Router } from "vue-router";

import type { Panel, Screen } from "../api/screen.gen";
import { fixtureMachines } from "../fixtures/hosts";
import { fixtureEnd } from "../fixtures/metricSeries";
import {
  MetricsTimeoutError,
  PanelLoadError,
  type ScreenDataSources,
} from "../screens/dataSources";
import type { MetricsHistory, MetricsQuery } from "../screens/metrics";
import { createAppQueryClient } from "../screens/queryClient";
import { GatheringMilliseconds } from "../screens/refetchSoon";
import { fixtureMetrics, FixtureThresholds, HostScreen, hostSources } from "../testing/hostScreen";
import {
  mountWithScreens,
  never,
  stubResizeObserver,
  testLiveChannel,
  type TestLiveChannel,
} from "../testing/screenTesting";
import HostPage from "./HostPage.vue";

// Tests for spec m1/host-screens, AC-9 and AC-10: the host Overview, from the
// declaration that the hub serves, for made-up hosts.

const MinuteMilliseconds = 60_000;
// The delay of AppTooltip, for the pointer.
const TooltipDelayMilliseconds = 300;
const RangeKey = "elohim.range.host";

let page: VueWrapper;
let live: TestLiveChannel;

beforeEach(() => {
  vi.useFakeTimers({
    now: fixtureEnd,
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
  stubResizeObserver();
  live = testLiveChannel();
});

afterEach(() => {
  focusManager.setFocused(undefined);
  page.unmount();
  localStorage.clear();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

/** A promise for a test to hold answers back with, and what fulfills it. */
function pendingAnswers() {
  let fulfill: (() => void) | undefined;
  const answered = new Promise<undefined>((resolve) => {
    fulfill = () => {
      resolve(undefined);
    };
  });
  return { answered, answerAll: () => fulfill?.() };
}

async function pass(milliseconds: number) {
  await vi.advanceTimersByTimeAsync(milliseconds);
  await flushPromises();
}

async function open(
  host: string,
  sources: Partial<ScreenDataSources> = {},
  queryClient?: QueryClient,
) {
  page = await mountWithScreens(HostPage, {}, hostSources(sources), {
    path: `/hosts/${host}`,
    routePattern: "/hosts/:machineId",
    live,
    queryClient,
  });
  await flushPromises();
}

const panel = (id: string) => page.get(`[data-panel="${id}"]`);

function textsOf(selector: string): string[] {
  const texts: string[] = [];
  for (const element of page.findAll(selector)) texts.push(element.text());
  return texts;
}

/** The tooltip of the element with exactly this text, as if the layout had cut it: jsdom lays nothing out. */
async function tooltipWhenCut(
  within: Pick<DOMWrapper<Element>, "findAll"> | undefined,
  text: string,
) {
  const isLeaf = (element: DOMWrapper<Element>) =>
    element.element.childElementCount === 0 && element.text() === text;
  const cut = within?.findAll("*").find(isLeaf);
  if (cut === undefined) throw new Error(`nothing says ${text}`);
  expect(cut.classes()).toContain("truncate");
  Object.defineProperty(cut.element, "clientWidth", { value: 100 });
  Object.defineProperty(cut.element, "scrollWidth", { value: 101 });
  await cut.trigger("pointermove");
  await pass(TooltipDelayMilliseconds);
  return document.body.querySelector("[role=tooltip]")?.textContent;
}

async function pick(label: string) {
  for (const button of page.findAll("[data-range-picker] button"))
    if (button.text() === label) await button.trigger("click");
  await flushPromises();
}

async function toggleDetail(id: string) {
  await panel(id).get("button[aria-expanded]").trigger("click");
  await flushPromises();
}

/** A fetchMetrics that answers for the fixture hosts, and keeps the queries it got. */
function recordingMetrics() {
  const queries: MetricsQuery[] = [];
  const fetchMetrics = (query: MetricsQuery): Promise<MetricsHistory> => {
    queries.push(query);
    return Promise.resolve(fixtureMetrics(query));
  };
  const panelsAsked = () => {
    const asked: string[] = [];
    for (const { panelId } of queries.splice(0)) asked.push(panelId);
    return asked;
  };
  return { queries, fetchMetrics, panelsAsked };
}

const ServerPanels = [
  "cpu",
  "load",
  "memory",
  "disk-usage",
  "disk-transfer",
  "network",
  "temperatures",
];

/** The disks' second request at longer ranges, for how full they are now. */
const LastHourOfDisks = ["disk-usage", 60 * MinuteMilliseconds];

describe("the cards of the host Overview", () => {
  it("come in the order of the ruling, the strip first", async () => {
    await open("server");
    const ids: string[] = [];
    for (const card of page.findAll("[data-panel]")) ids.push(card.attributes("data-panel") ?? "");
    expect(ids).toEqual(["problems", "enrollment", "header", "current-values", ...ServerPanels]);
    expect(textsOf("[data-panel] h2")).toEqual([
      "CPU usage",
      "Load average",
      "Memory",
      "Disk usage",
      "Disk I/O",
      "Network",
      "Temperatures",
    ]);
  });

  it("leave out load average and temperatures on a host without them, and only once that's known", async () => {
    const { answered, answerAll } = pendingAnswers();
    await open("windows", {
      fetchMetrics: (query) => answered.then(() => fixtureMetrics(query)),
    });
    expect(panel("load").text()).toContain("Loading…");
    answerAll();
    await flushPromises();
    expect(page.find('[data-panel="load"]').exists()).toBe(false);
    expect(page.find('[data-panel="temperatures"]').exists()).toBe(false);
    expect(textsOf("[data-panel] h2")).toEqual([
      "CPU usage",
      "Memory",
      "Disk usage",
      "Disk I/O",
      "Network",
    ]);
    // Their cells are empty, which the grid takes as not there.
    const emptyCells = page
      .findAll("[data-grid] > div")
      .filter((cell) => cell.element.childElementCount === 0);
    expect(emptyCells).toHaveLength(2);
    for (const cell of emptyCells) expect(cell.classes()).toContain("empty:hidden");
  });

  it("come back with their data", async () => {
    let hasTemperatures = false;
    await open("server", {
      fetchMetrics: (query) =>
        Promise.resolve(
          query.panelId === "temperatures" && !hasTemperatures
            ? { pointIntervalMilliseconds: 15_000, series: [] }
            : fixtureMetrics(query),
        ),
    });
    expect(page.find('[data-panel="temperatures"]').exists()).toBe(false);
    hasTemperatures = true;
    await pass(5 * MinuteMilliseconds);
    expect(panel("temperatures").text()).toContain("CPU");
  });

  it("say that there's no data in the range, for what every host has", async () => {
    await open("server", {
      fetchMetrics: () => Promise.resolve({ pointIntervalMilliseconds: 15_000, series: [] }),
    });
    for (const id of ["cpu", "memory", "disk-usage", "disk-transfer", "network"])
      expect(panel(id).text()).toContain("No data in this range.");

    expect(page.find('[data-panel="load"]').exists()).toBe(false);
  });

  it("show what went wrong instead of being left out", async () => {
    await open("server", {
      fetchMetrics: () => Promise.reject(new PanelLoadError("The hub answered 500.")),
    });
    expect(panel("temperatures").text()).toContain("The hub answered 500.");
    expect(panel("load").text()).toContain("The hub answered 500.");
  });
});

describe("the range picker", () => {
  it("is one for the section, at 1 h until another is picked, and counts for every chart", async () => {
    const { queries, fetchMetrics, panelsAsked } = recordingMetrics();
    await open("server", { fetchMetrics });
    expect(page.findAll("[data-range-picker]")).toHaveLength(1);
    expect(textsOf("[data-range-picker] button")).toEqual(["1 h", "6 h", "24 h", "7 d", "30 d"]);
    expect(page.get('[aria-pressed="true"]').text()).toBe("1 h");
    const isAbove =
      page
        .get("[data-range-picker]")
        .element.compareDocumentPosition(page.get("[data-grid]").element) &
      Node.DOCUMENT_POSITION_FOLLOWING;
    expect(isAbove).toBeTruthy();

    queries.length = 0;
    const panelsWithLastHour = [...ServerPanels, "disk-usage"].sort();
    for (const [label, hours] of [
      ["6 h", 6],
      ["24 h", 24],
      ["7 d", 168],
      ["30 d", 720],
    ] as const) {
      await pick(label);
      for (const { panelId, from, to } of queries)
        if (to - from !== hours * 3_600_000) expect([panelId, to - from]).toEqual(LastHourOfDisks);

      expect(panelsAsked().sort()).toEqual(panelsWithLastHour);
    }
  });

  it("is remembered for the screen, whichever host it was picked on", async () => {
    await open("server");
    await pick("7 d");
    expect(localStorage.getItem(RangeKey)).toBe("7d");
    page.unmount();
    const { queries, fetchMetrics } = recordingMetrics();
    await open("raspberryPi", { fetchMetrics });
    expect(page.get('[aria-pressed="true"]').text()).toBe("7 d");
    expect((queries[0]?.to ?? 0) - (queries[0]?.from ?? 0)).toBe(7 * 86_400_000);
  });

  it.each(["2h", "", "constructor", '"7d"'])(
    "ignores the unknown stored value %j",
    async (stored) => {
      localStorage.setItem(RangeKey, stored);
      await open("raspberryPi");
      expect(page.get('[aria-pressed="true"]').text()).toBe("1 h");
    },
  );

  it("works where the browser blocks storage", async () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("blocked");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("blocked");
    });
    await open("raspberryPi");
    await pick("24 h");
    expect(page.get('[aria-pressed="true"]').text()).toBe("24 h");
  });

  it("keeps the old charts, on their old axis, until the new ones are there", async () => {
    const { answered, answerAll } = pendingAnswers();
    await open("server", {
      fetchMetrics: (query) =>
        query.to - query.from === 3_600_000
          ? Promise.resolve(fixtureMetrics(query))
          : answered.then(() => fixtureMetrics(query)),
    });
    const before = panel("cpu").html();
    await pick("24 h");
    const cpu = panel("cpu");
    expect(cpu.text()).not.toContain("Loading…");
    expect(cpu.attributes("aria-busy")).toBe("true");
    expect(cpu.html().replace(' aria-busy="true"', "")).toBe(before);

    answerAll();
    await flushPromises();
    expect(panel("cpu").attributes("aria-busy")).toBeUndefined();
    expect(panel("cpu").get("svg").text()).toContain("18:00");
  });

  it("never keeps another host's charts", async () => {
    await open("server", {
      fetchMetrics: (query) =>
        query.machineId === "server" ? Promise.resolve(fixtureMetrics(query)) : never(),
    });
    expect(panel("cpu").find("[data-line]").exists()).toBe(true);
    const { $router } = page.vm as unknown as { $router: Router };
    await $router.push("/hosts/raspberryPi");
    await flushPromises();
    for (const id of ServerPanels) {
      expect(panel(id).text()).toContain("Loading…");
      expect(panel(id).find("[data-line]").exists()).toBe(false);
    }
  });
});

describe("the crosshair", () => {
  it("is one for the section, with its values only on the chart that's read", async () => {
    await open("server");
    await toggleDetail("cpu");
    expect(page.find("[data-crosshair]").exists()).toBe(false);
    const chart = panel("cpu").get('[role="group"]');
    await chart.trigger("keydown", { key: "End" });
    await chart.trigger("keydown", { key: "ArrowLeft" });
    for (const id of ["cpu", "cpu-cores", "memory", "disk-usage", "temperatures"])
      expect(panel(id).find("[data-crosshair]").exists()).toBe(true);

    for (const row of page.findAll("[data-mount]"))
      expect(row.find("[data-crosshair]").exists()).toBe(true);

    expect(page.findAll("[data-readout]")).toHaveLength(1);
    expect(chart.find("[data-readout]").exists()).toBe(true);
    await chart.trigger("keydown", { key: "Escape" });
    expect(page.find("[data-crosshair]").exists()).toBe(false);
  });
});

describe("live samples and refetches", () => {
  it("follows its metrics at 1 h only, and the host's state at any range", async () => {
    await open("server");
    const sampleTopics = () => live.followed().filter((key) => key.includes("metricSamples"));
    expect(sampleTopics()).not.toHaveLength(0);
    await pick("6 h");
    expect(sampleTopics()).toEqual([]);
    expect(live.followed()).toHaveLength(1);
    expect(live.followed()[0]).toContain("machineState");
    await pick("1 h");
    expect(sampleTopics()).not.toHaveLength(0);
  });

  it("appends a sample at 1 h", async () => {
    await open("server");
    const lineOf = () => panel("cpu").get("[data-line]").attributes("d");
    const before = lineOf();
    live.emit(
      { kind: "metricSamples", machineId: "server", series: "core.cpu_usage_ratio" },
      { samples: [{ labels: {}, time: fixtureEnd + 15_000, value: 0.5 }] },
    );
    await flushPromises();
    expect(lineOf()).not.toBe(before);
  });

  it.each([
    ["1 h", 5 * MinuteMilliseconds],
    ["6 h", MinuteMilliseconds],
    ["24 h", MinuteMilliseconds],
    ["7 d", MinuteMilliseconds],
    ["30 d", MinuteMilliseconds],
  ])("refetches the charts of %s every %d ms", async (label, interval) => {
    const { fetchMetrics, panelsAsked } = recordingMetrics();
    await open("raspberryPi", { fetchMetrics });
    await pick(label);
    panelsAsked();
    const refetched = label === "1 h" ? ServerPanels : [...ServerPanels, "disk-usage"].sort();
    await pass(interval - 1000);
    expect(panelsAsked()).toEqual([]);
    await pass(1000);
    expect(panelsAsked().sort()).toEqual([...refetched].sort());
    await pass(interval);
    expect(panelsAsked().sort()).toEqual([...refetched].sort());
  });

  // What an agent sends later is only in the stored history, so live samples mustn't put this off.
  it("refetches at 1 h after 5 minutes, however many samples come meanwhile", async () => {
    const { fetchMetrics, panelsAsked } = recordingMetrics();
    await open("raspberryPi", { fetchMetrics });
    panelsAsked();
    for (let time = 15_000; time < 5 * MinuteMilliseconds; time += 15_000) {
      await pass(15_000);
      live.emit(
        { kind: "metricSamples", machineId: "raspberryPi", series: "core.cpu_usage_ratio" },
        { samples: [{ labels: {}, time: fixtureEnd + time, value: 0.5 }] },
      );
    }
    await flushPromises();
    expect(panelsAsked()).toEqual([]);
    await pass(15_000);
    expect(panelsAsked()).toContain("cpu");
    // Once, and then not before the next 5 minutes are over.
    await pass(MinuteMilliseconds);
    expect(panelsAsked()).toEqual([]);
  });

  it("waits another interval after a refetch that failed", async () => {
    let fetches = 0;
    await open("raspberryPi", {
      fetchMetrics: (query) => {
        if (query.panelId !== "cpu") return Promise.resolve(fixtureMetrics(query));
        fetches += 1;
        return fetches === 1
          ? Promise.resolve(fixtureMetrics(query))
          : Promise.reject(new PanelLoadError("The hub answered 500."));
      },
    });
    await pass(5 * MinuteMilliseconds);
    expect(fetches).toBe(2);
    await pass(5 * MinuteMilliseconds - 1000);
    expect(fetches).toBe(2);
    await pass(1000);
    expect(fetches).toBe(3);
  });

  it("refetches the strip every 15 seconds", async () => {
    let machineFetches = 0;
    await open("server", {
      fetchOperation: ({ operation }) => {
        if (operation !== "getMachine") return Promise.resolve(FixtureThresholds);
        machineFetches += 1;
        return Promise.resolve(fixtureMachines.server);
      },
    });
    machineFetches = 0;
    await pass(14_000);
    expect(machineFetches).toBe(0);
    await pass(1000);
    expect(machineFetches).toBe(1);
  });
});

describe("a chart that the hub gave up", () => {
  const reason = "The hub answered 503 Service Unavailable: The query took too long.";
  let fetches: number;
  const givingUp = (query: MetricsQuery) => {
    if (query.panelId !== "cpu") return Promise.resolve(fixtureMetrics(query));
    fetches += 1;
    return Promise.reject(new MetricsTimeoutError(reason));
  };

  beforeEach(() => {
    fetches = 0;
  });

  /** The host screen with only its CPU chart, which follows another series than it shows. */
  function screenFollowing(series: string) {
    const [section] = HostScreen.sections;
    const cpuPanel = section.panels.find(({ id }) => id === "cpu");
    if (cpuPanel === undefined) throw new Error("the host screen has a CPU chart");
    const following: Panel = {
      ...cpuPanel,
      live: { topic: "metricSamples", machine: { route: "machineId" }, series: [series] },
    };
    const screen: Screen = { ...HostScreen, sections: [{ ...section, panels: [following] }] };
    return { cpuPanel, screen };
  }

  it("says why at once and isn't asked again on its own, until Retry", async () => {
    await open("raspberryPi", { fetchMetrics: givingUp }, createAppQueryClient());
    expect(panel("cpu").text()).toContain(reason);
    await pass(6 * MinuteMilliseconds);
    expect(fetches).toBe(1);
    expect(panel("cpu").text()).toContain(reason);
    await panel("cpu").get("button").trigger("click");
    await flushPromises();
    expect(fetches).toBe(2);
  });

  it("isn't asked again for other events on its topics, but is after a reconnect", async () => {
    const { cpuPanel, screen } = screenFollowing("core.load_average");
    await open(
      "raspberryPi",
      {
        fetchScreen: () => Promise.resolve(screen),
        fetchMetrics: givingUp,
      },
      createAppQueryClient(),
    );
    expect(panel(cpuPanel.id).text()).toContain(reason);
    live.emit(
      { kind: "metricSamples", machineId: "raspberryPi", series: "core.load_average" },
      { samples: [{ labels: {}, time: fixtureEnd, value: 0.5 }] },
    );
    live.acknowledge({
      kind: "metricSamples",
      machineId: "raspberryPi",
      series: "core.load_average",
    });
    await pass(GatheringMilliseconds);
    expect(fetches).toBe(1);
    live.setState("reconnecting");
    live.setState("live");
    await pass(GatheringMilliseconds);
    expect(fetches).toBe(2);
  });

  it("isn't asked again because the user comes back to the page", async () => {
    const { queries, fetchMetrics } = recordingMetrics();
    await open(
      "raspberryPi",
      {
        fetchMetrics: (query) => (query.panelId === "cpu" ? givingUp(query) : fetchMetrics(query)),
      },
      createAppQueryClient(),
    );
    queries.length = 0;
    focusManager.setFocused(false);
    focusManager.setFocused(true);
    await flushPromises();
    // The others are, as ever.
    expect(queries.map(({ panelId }) => panelId)).toContain("memory");
    expect(fetches).toBe(1);
  });

  it("isn't asked again for a change from while the hub was working on it", async () => {
    const { answered, answerAll } = pendingAnswers();
    await open(
      "raspberryPi",
      { fetchMetrics: (query) => answered.then(() => givingUp(query)) },
      createAppQueryClient(),
    );
    // The hub's acknowledgment comes while the first load is running, as it does on every page.
    live.acknowledge({
      kind: "metricSamples",
      machineId: "raspberryPi",
      series: "core.cpu_usage_ratio",
    });
    await pass(GatheringMilliseconds);
    answerAll();
    await pass(MinuteMilliseconds);
    expect(fetches).toBe(1);
    expect(panel("cpu").text()).toContain(reason);
  });

  it("is asked again when it has data to show, which it then says may be old", async () => {
    let isBusy = false;
    await open(
      "raspberryPi",
      {
        fetchMetrics: (query) =>
          isBusy ? givingUp(query) : Promise.resolve(fixtureMetrics(query)),
      },
      createAppQueryClient(),
    );
    isBusy = true;
    await pass(5 * MinuteMilliseconds);
    expect(fetches).toBe(1);
    expect(panel("cpu").text()).toContain("this may be out of date");
    expect(panel("cpu").find("[data-line]").exists()).toBe(true);
    isBusy = false;
    await pass(5 * MinuteMilliseconds);
    expect(panel("cpu").text()).not.toContain("this may be out of date");
  });
});

describe("the summary strip", () => {
  it("shows the host's current values, with the state in words and what has the highest", async () => {
    await open("server");
    expect(textsOf('[data-panel="current-values"] li')).toEqual([
      "47 daysUptime",
      "34%CPU",
      "63%Memory",
      "93%CriticalFullest disk/var",
      "71 °CTemperaturek10temp_tctl",
    ]);
    expect(page.findAll('[data-panel="current-values"] li')[3]?.get("span").classes()).toContain(
      "text-critical",
    );
  });

  // The fixtures' history has to end on the current values, or the page's pictures contradict themselves.
  it.each([
    ["server", "/var", "93%"],
    ["raspberryPi", "/", "21%"],
    ["windows", "C:\\", "85%"],
  ])("says the same of the fullest disk of %s as its row", async (host, mount, percentage) => {
    await open(host);
    expect(textsOf('[data-panel="current-values"] li')[3]).toContain(percentage);
    expect(
      page.get(`[role="meter"][aria-label="${CSS.escape(mount)}"]`).attributes(),
    ).toMatchObject({ "aria-valuetext": percentage });
  });

  // As in the hub's reasons: 89.9% hasn't reached a mark of 90%.
  it("rounds its percentages and the temperature down to whole ones", async () => {
    const { server } = fixtureMachines;
    const cpu = { value: 0.899, state: "healthy" };
    const temperature = { ...server.meters.temperature, value: 79.6 };
    await open("server", {
      fetchOperation: ({ operation }) =>
        Promise.resolve(
          operation === "getMachine"
            ? { ...server, meters: { ...server.meters, cpu, temperature } }
            : FixtureThresholds,
        ),
    });
    expect(textsOf('[data-panel="current-values"] li')[1]).toBe("89%CPU");
    expect(textsOf('[data-panel="current-values"] li')[4]).toBe("79 °CTemperaturek10temp_tctl");
  });

  it("has the whole of a name that's cut as a tooltip", async () => {
    await open("server");
    expect(await tooltipWhenCut(panel("current-values"), "k10temp_tctl")).toBe("k10temp_tctl");
  });

  it("shows a dash for what isn't current or isn't there", async () => {
    await open("server", {
      fetchOperation: ({ operation }) =>
        Promise.resolve(
          operation === "getMachine"
            ? { ...fixtureMachines.server, uptimeSeconds: undefined, meters: {} }
            : FixtureThresholds,
        ),
    });
    expect(textsOf('[data-panel="current-values"] li')).toEqual([
      "—No valueUptime",
      "—No valueCPU",
      "—No valueMemory",
      "—No valueFullest disk",
      "—No valueTemperature",
    ]);
    expect(page.text()).not.toContain("couldn't read this host's metrics");
  });

  it("warns when the hub couldn't read the metrics", async () => {
    await open("server", {
      fetchOperation: ({ operation }) =>
        Promise.resolve(
          operation === "getMachine"
            ? { ...fixtureMachines.server, metricsUnavailable: true, meters: {} }
            : FixtureThresholds,
        ),
    });
    expect(panel("current-values").text()).toContain(
      "The hub couldn't read this host's metrics, so values are missing and its state is only about the connection: with a full disk it may show as healthy.",
    );
    expect(textsOf('[data-panel="current-values"] li')[1]).toBe("—No valueCPU");
  });
});

describe("detail on demand", () => {
  it.each([
    ["cpu", ["cpu-states", "cpu-cores"], ["CPU time by state", "CPU usage by core"]],
    ["memory", ["swap"], ["Swap"]],
    ["disk-transfer", ["disk-transfer-devices"], ["Disk I/O by device"]],
    ["network", ["network-interfaces"], ["Network by interface"]],
  ])("of %s is fetched and followed only while it's open", async (id, details, titles) => {
    const { fetchMetrics, panelsAsked } = recordingMetrics();
    await open("server", { fetchMetrics });
    expect(panelsAsked()).toEqual(ServerPanels);
    const followedBefore = live.followed();
    const button = panel(id).get("button[aria-expanded]");
    expect(button.attributes("aria-expanded")).toBe("false");

    await toggleDetail(id);
    expect(button.attributes("aria-expanded")).toBe("true");
    expect(panelsAsked()).toEqual(details);
    expect(live.followed().length).toBeGreaterThan(followedBefore.length);
    // In the same card, below its chart.
    expect(textsOf(`[data-panel="${id}"] h3`)).toEqual(titles);
    for (const detail of details)
      expect(panel(id).find(`[data-panel="${detail}"] [data-line]`).exists()).toBe(true);

    await toggleDetail(id);
    expect(live.followed()).toEqual(followedBefore);
    expect(panel(id).find("h3").exists()).toBe(false);
    await pass(5 * MinuteMilliseconds);
    expect(panelsAsked()).toEqual(ServerPanels);
  });

  it("doesn't stretch the card beside it, nor change the other rows", async () => {
    await open("server");
    const unstretched = () => {
      const ids: string[] = [];
      for (const cell of page.findAll("[data-grid] > .self-start"))
        ids.push(cell.get("[data-panel]").attributes("data-panel") ?? "");
      return ids;
    };
    expect(unstretched()).toEqual([]);
    await toggleDetail("cpu");
    expect(unstretched()).toEqual(["cpu", "load"]);
    await toggleDetail("network");
    expect(unstretched()).toEqual(["cpu", "load", "disk-transfer", "network"]);
    await toggleDetail("cpu");
    expect(unstretched()).toEqual(["disk-transfer", "network"]);
  });

  it("doesn't stretch the card that has moved up where another is left out", async () => {
    await open("windows");
    await toggleDetail("cpu");
    expect(page.get('[data-grid] > :has([data-panel="memory"])').classes()).toContain("self-start");
    expect(page.get('[data-grid] > :has([data-panel="disk-usage"])').classes()).not.toContain(
      "self-start",
    );
  });

  it("is closed after a reload", async () => {
    await open("server");
    await toggleDetail("cpu");
    page.unmount();
    await open("server");
    expect(panel("cpu").get("button[aria-expanded]").attributes("aria-expanded")).toBe("false");
  });

  it("says how the CPU's time divides: five states and the sum of the rest, never idle", async () => {
    await open("server");
    await toggleDetail("cpu");
    expect(textsOf('[data-panel="cpu-states"] [data-margin-label]')).toEqual([
      "iowait",
      "nice",
      "softirq",
      "system",
      "user",
      "Other (sum)",
    ]);
    // Lines, not a stack: parts don't add up without idle.
    expect(page.find('[data-panel="cpu-states"] [data-layer]').exists()).toBe(false);
  });

  it("shows the five busiest of 32 cores, and the rest as their average in a band", async () => {
    await open("server");
    await toggleDetail("cpu");
    const labels = textsOf('[data-panel="cpu-cores"] [data-margin-label]');
    expect(labels).toHaveLength(6);
    expect([...labels].sort()).toEqual(["10", "17", "24", "3", "31", "Other (average)"]);
    const band = page.get('[data-panel="cpu-cores"] [data-series="other"] [data-band]');
    expect(band.attributes("d")).not.toBe("");
  });

  it("shows every interface mirrored, though the main chart has the agent's totals", async () => {
    await open("server");
    expect(textsOf('[data-panel="network"] [data-margin-label]')).toEqual(["Receive", "Transmit"]);
    expect(textsOf('[data-panel="disk-transfer"] [data-margin-label]')).toEqual(["Read", "Write"]);
    await toggleDetail("network");
    expect(textsOf('[data-panel="network-interfaces"] [data-side-name]')).toEqual([
      "Receive",
      "Transmit",
    ]);
    expect(textsOf('[data-panel="network-interfaces"] [data-margin-label]')).toContain("bond0");
  });
});

describe("the memory chart", () => {
  it("is in percent of the total, with the hub's thresholds", async () => {
    await open("server");
    const axis = panel("memory").get("svg").text();
    expect(axis).toContain("100%");
    expect(axis).not.toContain("GiB");
    // They count for used memory only, and the next part's edge may run along them.
    expect(axis).toContain("Used: warning 70%");
    expect(axis).toContain("Used: critical 91%");
    expect(panel("memory").findAll("[data-threshold]")).toHaveLength(2);
    expect(textsOf('[data-panel="memory"] [data-margin-label]').slice(0, 3)).toEqual([
      "Used",
      "Cached",
      "Free",
    ]);
  });

  it("says the bytes in the readout, and swap's", async () => {
    await open("server");
    await toggleDetail("memory");
    await panel("memory").get('[role="group"]').trigger("keydown", { key: "End" });
    expect(panel("memory").get("[data-readout]").text()).toMatch(/Used\s*6\d%\s*(7|8)\d GiB/);
    await page.get('[data-panel="swap"] [role="group"]').trigger("keydown", { key: "End" });
    expect(page.get('[data-panel="swap"] [data-readout]').text()).toMatch(
      /Swap\s*7\.\d%\s*6\d\d MiB/,
    );
  });

  it("has no cached part on Windows, and no swap chart on a host without any", async () => {
    await open("windows");
    expect(textsOf('[data-panel="memory"] [data-margin-label]').slice(0, 2)).toEqual([
      "Used",
      "Free",
    ]);
    page.unmount();
    await open("raspberryPi");
    await toggleDetail("memory");
    // A share of a total of 0 isn't 0%.
    expect(page.get('[data-panel="swap"]').text()).toContain("No data in this range.");
  });

  it("says that the thresholds are missing, and keeps the chart", async () => {
    let isFailing = true;
    await open("server", {
      fetchOperation: ({ operation }) => {
        if (operation === "getMachine") return Promise.resolve(fixtureMachines.server);
        return isFailing
          ? Promise.reject(new PanelLoadError("The hub answered 500."))
          : Promise.resolve(FixtureThresholds);
      },
    });
    for (const id of ["memory", "disk-usage"])
      expect(panel(id).text()).toContain("The hub answered 500.");
    expect(panel("memory").find("[data-line]").exists()).toBe(true);
    isFailing = false;
    await panel("memory").get("button").trigger("click");
    await flushPromises();
    expect(panel("memory").text()).toContain("Used: critical 91%");
    expect(panel("disk-usage").text()).toContain("Critical");
  });
});

describe("disk usage", () => {
  function rows() {
    return panel("disk-usage").findAll("[data-mount]");
  }

  it("has a row for every mount in the order of their paths, with its state by the hub's thresholds", async () => {
    await open("server");
    const texts = rows().map((row) => row.element.firstElementChild?.textContent.trim() ?? "");
    expect(texts).toHaveLength(6);
    expect(texts[0]).toMatch(/^\/\s*44%\s*42 GiB of 94 GiB$/);
    expect(texts[1]).toMatch(/^\/boot\/efi\s*1%/);
    expect(texts[2]).toMatch(/^\/mnt\/usb backup\s*No current value\. Last seen 11:3\d\.$/);
    expect(texts[3]).toMatch(/^\/srv\/backups.*library\s*52%/);
    // 60% and 88% are this test's thresholds, not the hub's 80% and 90%.
    expect(texts[4]).toMatch(/^\/srv\/media\s*Warning\s*82%/);
    expect(texts[5]).toMatch(/^\/var\s*Critical\s*9\d%/);
    for (const row of rows()) expect(row.findAll("[data-line]")).toHaveLength(1);
  });

  it("says how full a disk is now from the last hour, beside the picked range's history", async () => {
    const machineId = "raspberryPi";
    const unplugged: MetricsHistory["series"] = [];
    for (const name of ["core.disk_used_bytes", "core.disk_total_bytes"]) {
      const labels = { mount: "/mnt/unplugged" };
      const time = fixtureEnd - 3 * 86_400_000;
      unplugged.push({ name, labels, points: [[time, 1000, 1000, 1000]] });
    }
    await open(machineId, {
      fetchMetrics: (query) => {
        const answer = fixtureMetrics(query);
        if (query.panelId !== "disk-usage" || query.to - query.from === 60 * MinuteMilliseconds)
          return Promise.resolve(answer);
        // Over the week "/" was nearly empty.
        for (const { name, labels, points } of answer.series) {
          if (name !== "core.disk_used_bytes" || labels.mount !== "/") continue;
          for (const point of points) point[1] = point[2] = point[3] = 1;
        }
        answer.series.push(...unplugged);
        return Promise.resolve(answer);
      },
    });
    await pick("7 d");
    const [root, , gone] = rows();
    expect(root?.text()).toMatch(/^\/\s*21%\s*5\.9 GiB of 28 GiB/);
    const heights = root?.get("[data-line]").attributes("d") ?? "";
    expect(heights).toMatch(/^M[\d.]+,32L/);
    expect(gone?.text()).toContain("/mnt/unplugged");
    expect(gone?.text()).toContain("No current value. Last seen Sat 28 Nov, 12:00.");
    expect(gone?.find('[role="meter"]').exists()).toBe(false);
  });

  it("has no meter for a mount that was last seen a while ago", async () => {
    await open("server");
    expect(rows()[2]?.find('[role="meter"]').exists()).toBe(false);
    expect(rows()[3]?.find('[role="meter"]').exists()).toBe(true);
  });

  it("draws every history on the same scale, from empty to full", async () => {
    await open("server");
    const firstHeight = (rowIndex: number) =>
      Number(
        /^M[\d.]+,([\d.]+)/.exec(rows()[rowIndex]?.get("[data-line]").attributes("d") ?? "")?.[1],
      );
    // "/" is 45% full, so a little below the middle of the 32 px; /var is 93% full.
    expect(firstHeight(0)).toBeCloseTo(0.55 * 32, 0);
    expect(firstHeight(5)).toBeLessThan(0.1 * 32);
  });

  it("shows a long path cut, with the whole of it as a tooltip", async () => {
    await open("server");
    const path =
      "/srv/backups/machines/server1/snapshots/weekly/verified-copies-of-the-media-library";
    expect(await tooltipWhenCut(rows()[3], path)).toBe(path);
  });

  it("does so for a mount without a current value too", async () => {
    await open("server");
    expect(await tooltipWhenCut(rows()[2], "/mnt/usb backup")).toBe("/mnt/usb backup");
  });

  it("names the drives of Windows as they are", async () => {
    await open("windows");
    expect(rows().map((row) => row.text().slice(0, 3))).toEqual(["C:\\", "D:\\"]);
  });

  it("shows a path as text, never as markup", async () => {
    const mount = '<img src="x" onerror="alert(1)">';
    await open("server", {
      fetchMetrics: (query) => {
        const answer = fixtureMetrics(query);
        for (const series of answer.series)
          if (series.labels.mount === "/") series.labels = { mount };
        return Promise.resolve(answer);
      },
    });
    expect(panel("disk-usage").text()).toContain(mount);
    expect(panel("disk-usage").find("img").exists()).toBe(false);
  });
});

describe("the temperatures", () => {
  it("are one line for each group, by the hottest sensor, with every sensor on demand", async () => {
    await open("server");
    expect(
      textsOf('[data-panel="temperatures"] [aria-label$="per group"] [data-margin-label]'),
    ).toEqual(["CPU", "Storage", "Network", "Board"]);
    await panel("temperatures").get("button").trigger("click");
    const shown = panel("temperatures").text();
    for (const sensor of ["k10temp_tctl", "nvme_composite_2", "i350bb_loc1", "nct6791_cputin"])
      expect(shown).toContain(sensor);
  });

  it("need no more than a Pi's one sensor", async () => {
    await open("raspberryPi");
    expect(
      textsOf('[data-panel="temperatures"] [aria-label$="per group"] [data-margin-label]'),
    ).toEqual(["CPU", "Critical 90 °C"]);
  });
});
