import { QueryClient, VueQueryPlugin } from "@tanstack/vue-query";
import { DOMWrapper, flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createMemoryHistory, RouterView } from "vue-router";

import type { components } from "../../api/openapi.gen";
import type { Screen } from "../../api/screen.gen";
import { exampleFleet } from "../../fixtures/exampleMachines";
import { EmptyOverview, exampleOverview } from "../../fixtures/exampleOverview";
import { fixtureEnd } from "../../fixtures/metricSeries";
import { liveChannelKey } from "../../live/liveChannel";
import { createAppRouter } from "../../router";
import {
  PanelLoadError,
  type ScreenDataSources,
  screenDataSourcesKey,
} from "../../screens/dataSources";
import { GatheringMilliseconds } from "../../screens/refetchSoon";
import {
  mountWithScreens,
  testLiveChannel,
  type TestLiveChannel,
  testSources,
} from "../../testing/screenTesting";
import { provideSignedInUser } from "../../testing/users";
import ScreenRenderer from "../screen/ScreenRenderer.vue";
// The screens as the hub serves them: what they bind to and follow is part of what's tested.
import hostsDeclaration from "../../../../internal/hub/screens/core/hosts.json";
import overviewDeclaration from "../../../../internal/hub/screens/core/overview.json";

// m1/host-screens AC 6, with the rulings "Both screens" and "The Overview (f2)".

type Overview = components["schemas"]["Overview"];

const OverviewScreen = overviewDeclaration as unknown as Screen;
const HostsScreen = hostsDeclaration as unknown as Screen;
const RefetchMilliseconds = 15_000;

/** A fleet in which everything is well. */
const CalmOverview: Overview = {
  ...exampleOverview,
  counts: { total: 3, down: 0, critical: 0, warning: 0, informational: 0, healthy: 3 },
  needsAttention: [],
};

let wrapper: VueWrapper | undefined;
let live: TestLiveChannel;
let overview: Overview;
const fetchOperation = vi.fn<ScreenDataSources["fetchOperation"]>();

beforeEach(() => {
  vi.useFakeTimers({
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
    now: fixtureEnd,
  });
  localStorage.clear();
  live = testLiveChannel();
  fetchOperation.mockReset();
  fetchOperation.mockImplementation(({ operation }) =>
    Promise.resolve(
      operation === "listMachines" ? { machines: exampleFleet, nextChipColor: "aqua" } : overview,
    ),
  );
});

afterEach(() => {
  wrapper?.unmount();
  wrapper = undefined;
  vi.useRealTimers();
  document.body.innerHTML = "";
});

async function pass(milliseconds: number) {
  await vi.advanceTimersByTimeAsync(milliseconds);
  await flushPromises();
}

async function showOverview(shown: Overview) {
  overview = shown;
  wrapper = await mountWithScreens(
    ScreenRenderer,
    { screenId: "overview", fallbackTitle: "Overview" },
    testSources({ fetchScreen: () => Promise.resolve(OverviewScreen), fetchOperation }),
    { live },
  );
  await pass(0);
  return wrapper;
}

/** The card with this heading. */
function card(title: string): DOMWrapper<Element> {
  // Its own heading, not one of a card in it.
  for (const heading of wrapper?.findAll("section > h2") ?? []) {
    if (heading.text() === title && heading.element.parentElement !== null)
      return new DOMWrapper(heading.element.parentElement);
  }

  throw new Error(`there is no card ${title}`);
}

/** The text under a hot spot's label, which begins with `label`. */
function hotSpot(label: string): DOMWrapper<Element> {
  for (const spot of card("Hot spots").findAll("dl > div"))
    if (spot.get("dt").text().startsWith(label)) return spot;

  throw new Error(`there is no hot spot ${label}`);
}

/** What a screen reader hears of the problems' links, in order. */
function problemHosts(): string[] {
  return card("Needs attention")
    .findAll("li a")
    .map((link) => link.text());
}

describe("the count card", () => {
  it("has the total and a count for each state, worst first", async () => {
    await showOverview(exampleOverview);
    const figures = card("Hosts").findAll("li");
    expect(figures.map((figure) => figure.text())).toEqual([
      "11All hosts",
      "1Down",
      "3Critical",
      "4Warning",
      "3In progress",
      "2Healthy",
    ]);
    // Where each link goes, to who hears it without the number and the heading.
    const names = figures.map((figure) => figure.get("a").attributes("aria-label"));
    expect(names).toEqual([
      "All hosts",
      "Down hosts",
      "Critical hosts",
      "Warning hosts",
      "In progress hosts",
      "Healthy hosts",
    ]);
  });

  it("keeps the state's color on the number, and the word beside it is the blue link", async () => {
    await showOverview(exampleOverview);
    const figures = card("Hosts").findAll("li");
    expect(figures.map((figure) => figure.get("span").classes().at(-1))).toEqual([
      "text-text",
      "text-down",
      "text-critical",
      "text-warning",
      "text-text-secondary",
      "text-healthy",
    ]);
    for (const figure of figures) {
      expect(figure.get("a").classes()).toContain("text-link");
      expect(figure.get("a").text()).not.toMatch(/\d/);
    }
  });

  it("links zeros too, which have no color: nothing is wrong", async () => {
    await showOverview(CalmOverview);
    const zeros = card("Hosts").findAll("li").slice(1, 5);
    expect(zeros.map((figure) => figure.get("a").attributes("href"))).toEqual([
      "/hosts?status=down",
      "/hosts?status=critical",
      "/hosts?status=warning",
      "/hosts?status=informational",
    ]);
    for (const figure of zeros) {
      expect(figure.get("span").text()).toBe("0");
      expect(figure.get("span").classes()).toContain("text-text-secondary");
    }
  });

  it("opens Hosts with as many hosts as each number says, and the same number in its strip", async () => {
    overview = exampleOverview;
    const router = createAppRouter(createMemoryHistory());
    await router.push("/");
    const sources = testSources({
      fetchScreen: (id) => Promise.resolve(id === "hosts" ? HostsScreen : OverviewScreen),
      fetchOperation,
    });
    const app = mount(RouterView, {
      global: {
        plugins: [router, [VueQueryPlugin, { queryClient: new QueryClient() }]],
        provide: {
          [screenDataSourcesKey as symbol]: sources,
          [liveChannelKey as symbol]: live,
          ...provideSignedInUser(),
        },
      },
      attachTo: document.body,
    });
    wrapper = app;
    await pass(0);

    const figureCount = card("Hosts").findAll("li").length;
    expect(figureCount).toBe(6);
    for (let figureIndex = 0; figureIndex < figureCount; figureIndex += 1) {
      const figure = card("Hosts").findAll("li")[figureIndex];
      const label = figure?.text() ?? "";
      await figure?.get("a").trigger("click");
      await pass(0);
      expect(app.get("h1").text()).toBe("Hosts");
      const shownHosts = app.findAll("a[href^='/hosts/example-']");
      expect(`${String(shownHosts.length)} of ${label}`).toBe(
        `${String(Number.parseInt(label, 10))} of ${label}`,
      );
      const stateCounts = new Set<string>();
      for (const counted of app.findAll("ul[aria-label=Summary] li"))
        stateCounts.add(counted.text());

      // The strip has no total.
      if (figureIndex > 0) expect(stateCounts).toContain(label);
      await router.push("/");
      await pass(0);
    }
  });
});

describe("Needs attention", () => {
  it("has a row for each problem in the hub's order: its state in words, its host and the reason", async () => {
    await showOverview(exampleOverview);
    const rows = card("Needs attention").findAll("li");
    expect(rows).toHaveLength(exampleOverview.needsAttention.length);
    expect(rows[0]?.text()).toBe("Down■birchThe agent doesn't answer the hub.");
    expect(rows[1]?.text()).toBe("Critical■cedar/var 93% full");
    expect(rows[4]?.text()).toBe("Warning■cedarMemory 91% used");
  });

  it.each([
    [0, "down", "/hosts/example-02", "text-identity-violet"],
    [2, "critical", "/hosts/example-06", "text-identity-teal"],
    [8, "warning", "/hosts/example-09", "text-identity-mint"],
  ])(
    "tints row %i as %s and links its host's chip, in the host's color",
    async (rowIndex, severity, path, chipColor) => {
      await showOverview(exampleOverview);
      const row = card("Needs attention").findAll("li")[rowIndex];
      expect(row?.classes()).toContain(`bg-${severity}-tint`);
      expect(row?.findAll("a").map((link) => link.attributes("href"))).toEqual([path]);
      expect(row?.find(`.${chipColor}`).text()).toBe("■");
    },
  );

  it.each(["critical", "warning"] as const)(
    "says how many more meters there are, as %s as the hub says, with a link to the host",
    async (severity) => {
      const machine = { id: "example-03", displayName: "cedar", chipColor: "pink" } as const;
      const reason = "4 more meters past their thresholds";
      await showOverview({
        ...exampleOverview,
        needsAttention: [{ machine, condition: { code: "moreMetersHigh", severity, reason } }],
      });
      const row = card("Needs attention").get("li");
      expect(row.text()).toContain(reason);
      expect(row.text()).toMatch(severity === "critical" ? /^Critical/ : /^Warning/);
      expect(row.classes()).toContain(`bg-${severity}-tint`);
      expect(row.get("a").attributes("href")).toBe("/hosts/example-03");
    },
  );

  it("has no limit on its rows", async () => {
    const [first] = exampleOverview.needsAttention;
    if (first === undefined) throw new Error("the fixture has changed");
    await showOverview({ ...exampleOverview, needsAttention: Array(120).fill(first) as [] });
    expect(card("Needs attention").findAll("li")).toHaveLength(120);
  });

  it("is quiet when nothing needs it", async () => {
    const calm = await showOverview(CalmOverview);
    expect(card("Needs attention").text()).toBe("Needs attentionNothing needs attention.");
    expect(calm.find("[data-banner]").exists()).toBe(false);
  });

  it("shows names and reasons as text, whatever is in them", async () => {
    const markup = "<img src=x onerror=alert(1)>";
    const shown = await showOverview({
      ...exampleOverview,
      needsAttention: [
        {
          machine: { id: "../settings?x", displayName: markup, chipColor: "pink" },
          condition: { code: "diskHigh", severity: "critical", reason: `${markup} 93% full` },
        },
      ],
      hotSpots: {
        disk: {
          machine: { id: "..", displayName: markup, chipColor: "pink" },
          meter: { value: 0.5, state: "healthy", name: markup },
        },
      },
    });
    expect(shown.find("img").exists()).toBe(false);
    expect(card("Needs attention").text()).toContain(`${markup} 93% full`);
    expect(card("Needs attention").get("a").attributes("href")).toBe("/hosts/..%2Fsettings%3Fx");
    expect(hotSpot("Fullest disk").text()).toContain(markup);
    // An ID that would lead elsewhere makes no link.
    expect(hotSpot("Fullest disk").find("a").exists()).toBe(false);
  });
});

describe("Hot spots", () => {
  it("has the busiest CPU, the fullest disk and the hottest sensor, each with its host", async () => {
    await showOverview(exampleOverview);
    const juniper = "juniper-with-a-name-of-as-many-characters-as-the-hub-allows-here";
    expect(hotSpot("Busiest CPU").text()).toBe(`Busiest CPU (5 min) 99%■${juniper}`);
    expect(hotSpot("Fullest disk").text()).toBe("Fullest disk /var93%Critical■cedar");
    expect(hotSpot("Hottest sensor").text()).toBe(
      `Hottest sensor nct6791 a-sensor-with-an-unusually-long-label96 °CCritical■${juniper}`,
    );
    const links = card("Hot spots").findAll("a");
    expect(links.map((link) => link.attributes("href"))).toEqual([
      "/hosts/example-10",
      "/hosts/example-03",
      "/hosts/example-10",
    ]);
    expect(hotSpot("Fullest disk").find(".text-identity-pink").exists()).toBe(true);
  });

  it("colors a value past a threshold, and leaves the others grey and without a word", async () => {
    await showOverview(exampleOverview);
    expect(hotSpot("Fullest disk").get(".text-metric").classes()).toContain("text-critical");
    expect(hotSpot("Busiest CPU").get(".text-metric").classes()).toContain("text-text");
    expect(hotSpot("Busiest CPU").text()).not.toContain("Healthy");
  });

  it("rounds down, as the hub's reasons do", async () => {
    const [{ machine } = {}] = exampleOverview.needsAttention;
    if (machine === undefined) throw new Error("the fixture has changed");
    await showOverview({
      ...exampleOverview,
      hotSpots: {
        cpu: { machine, meter: { value: 0.999, state: "healthy" } },
        disk: { machine, meter: { value: 0.899, state: "warning", name: "/" } },
        temperature: { machine, meter: { value: 79.6, state: "healthy", name: "nvme" } },
      },
    });
    expect(hotSpot("Busiest CPU").get(".text-metric").text()).toBe("99%");
    expect(hotSpot("Fullest disk").get(".text-metric").text()).toBe("89%");
    expect(hotSpot("Hottest sensor").get(".text-metric").text()).toBe("79 °C");
  });

  describe.each([
    ["cpu", "Busiest CPU (5 min)"],
    ["disk", "Fullest disk"],
    ["temperature", "Hottest sensor"],
  ])("without a value for %s", (kind, label) => {
    it.each([
      [false, "No data"],
      [true, "Couldn't be read"],
    ])("with metricsUnavailable %s says: %s", async (metricsUnavailable, words) => {
      const hotSpots = { ...exampleOverview.hotSpots, [kind]: undefined };
      await showOverview({ ...exampleOverview, hotSpots, metricsUnavailable });
      expect(hotSpot(label).text()).toBe(`${label} ${words}`);
      // The others are as they were.
      expect(card("Hot spots").findAll(".text-metric")).toHaveLength(2);
    });
  });
});

describe("what the hub can't say", () => {
  it("is said above the cards when it couldn't read its metrics, with what the counts then mean", async () => {
    const shown = await showOverview({ ...CalmOverview, hotSpots: {}, metricsUnavailable: true });
    const notice = shown.get("[role=status] > [data-banner].bg-warning-tint");
    expect(notice.text()).toBe(
      "The hub couldn't read its metrics, so values are missing and the states are only about connections: a host with a full disk may show as healthy.",
    );
    expect(
      notice.element.compareDocumentPosition(card("Hosts").element) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(card("Hosts").text()).toContain("3Healthy");
  });

  it("makes nothing that needs attention a statement about connections only", async () => {
    await showOverview({ ...CalmOverview, hotSpots: {}, metricsUnavailable: true });
    expect(card("Needs attention").get("p").text()).toBe(
      "Nothing needs attention, but only connections were checked: the hub couldn't read disks, memory and temperatures.",
    );
  });

  it("is one panel that couldn't load, with Retry, when the first load fails", async () => {
    fetchOperation.mockRejectedValueOnce(new PanelLoadError("Couldn't reach the hub."));
    const shown = await showOverview(CalmOverview);
    expect(shown.findAll("[role=alert]")).toHaveLength(1);
    const alert = shown.get("[role=alert]");
    expect(alert.get("h2").text()).toBe("Overview");
    expect(alert.text()).toContain("Couldn't load. Couldn't reach the hub.");
    expect(shown.text()).not.toContain("Nothing needs attention");
    expect(shown.text()).not.toContain("No hosts yet");

    await alert.get("button").trigger("click");
    await pass(0);
    expect(shown.find("[role=alert]").exists()).toBe(false);
    expect(card("Hosts").text()).toContain("3All hosts");
  });

  it.each([
    ["no answer", undefined],
    ["no counts", { ...CalmOverview, counts: undefined }],
    ["no list of problems", { ...CalmOverview, needsAttention: undefined }],
  ])("is an overview that can't be read, and never a calm one, with %s", async (_, answer) => {
    const shown = await showOverview(answer as unknown as Overview);
    expect(shown.get("[role=alert]").text()).toContain(
      "Couldn't load. The hub sent an overview the UI can't read.",
    );
    expect(shown.text()).not.toContain("Nothing needs attention");
  });

  it("keeps the overview when the hub can't be reached later, and says from when it is", async () => {
    const shown = await showOverview(exampleOverview);
    fetchOperation.mockRejectedValue(new PanelLoadError("Couldn't reach the hub."));
    await pass(10 * RefetchMilliseconds);
    expect(shown.findAll("[data-stale]")).toHaveLength(1);
    expect(shown.get("[data-stale]").text()).toContain(
      "Couldn't refresh, so this may be out of date. It's from 1 Dec 2026, 12:00. Couldn't reach the hub.",
    );
    expect(card("Needs attention").findAll("li")).toHaveLength(
      exampleOverview.needsAttention.length,
    );
  });
});

describe("a hub without hosts", () => {
  it.each([false, true])(
    "has one line and + Add host, and nothing else (metricsUnavailable %s)",
    async (metricsUnavailable) => {
      const shown = await showOverview({ ...EmptyOverview, metricsUnavailable });
      expect(shown.get("[data-panel=overview]").text()).toBe(
        "No hosts yet. Add one to start monitoring. Add host",
      );
      expect(shown.get("a[href='/hosts/new']").text()).toBe("Add host");
      expect(shown.find("[data-panel=overview] h2").exists()).toBe(false);
    },
  );
});

describe("live updates", () => {
  const [birchDown, cedarFull] = exampleOverview.needsAttention;
  if (birchDown === undefined || cedarFull === undefined) throw new Error("the fixture changed");

  it("come with every refetch, 15 seconds after the last one, in all cards from one request", async () => {
    await showOverview(CalmOverview);
    overview = exampleOverview;
    await pass(RefetchMilliseconds - 1);
    expect(fetchOperation).toHaveBeenCalledTimes(1);
    expect(card("Hosts").text()).toContain("3All hosts");
    await pass(1);
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    expect(card("Hosts").text()).toContain("11All hosts");
    expect(card("Needs attention").text()).toContain("/var 93% full");
  });

  it("come at once when something in the fleet changed", async () => {
    await showOverview(EmptyOverview);
    expect(live.followed()).toEqual(["fleet"]);
    overview = CalmOverview;
    live.emit({ kind: "fleet" }, {});
    await pass(GatheringMilliseconds);
    expect(card("Hosts").text()).toContain("3All hosts");
  });

  it("keep the focus on the same problem's link as others come before it, with nothing announced", async () => {
    const shown = await showOverview({ ...exampleOverview, needsAttention: [cedarFull] });
    const link = card("Needs attention").get<HTMLElement>("li a").element;
    link.focus();
    overview = {
      ...exampleOverview,
      needsAttention: [
        birchDown,
        { ...cedarFull, condition: { ...cedarFull.condition, reason: "/var 94% full" } },
      ],
    };
    await pass(RefetchMilliseconds);
    expect(problemHosts()).toEqual(["birch", "cedar"]);
    expect(card("Needs attention").text()).toContain("/var 94% full");
    expect(document.activeElement).toBe(link);

    overview = { ...exampleOverview, needsAttention: [cedarFull, birchDown] };
    await pass(RefetchMilliseconds);
    expect(problemHosts()).toEqual(["cedar", "birch"]);
    expect(document.activeElement).toBe(link);
    for (const region of shown.findAll("[role=status], [role=alert], [aria-live]"))
      expect(region.text()).toBe("");
  });
});
