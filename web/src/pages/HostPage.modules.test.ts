import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Router } from "vue-router";

import type { components } from "../api/openapi.gen";
import type { Screen } from "../api/screen.gen";
import type { MetricsQuery } from "../screens/metrics";
import { NoAnswer, notUp } from "../fixtures/exampleMachines";
import { fixtureMachines } from "../fixtures/hosts";
import { fixtureEnd } from "../fixtures/metricSeries";
import {
  type CapabilityAnswer,
  type CapabilityRequest,
  CapabilityRunError,
  PanelLoadError,
  RefusedFieldsError,
  type ScreenDataSources,
} from "../screens/dataSources";
import {
  answer,
  HostScreen,
  HostWithModulesScreen,
  hostWithModulesSources,
  machineModules,
} from "../testing/hostWithModules";
import {
  mountWithScreens,
  never,
  stubResizeObserver,
  testLiveChannel,
  type TestLiveChannel,
} from "../testing/screenTesting";
import HostPage from "./HostPage.vue";

type MachineModule = components["schemas"]["MachineModule"];

// Tests for spec m1/settings-screens, AC-9 and AC-10: a module's panels in
// their places on the host page, from the screen that the hub serves with
// them (testing/hostWithModules.ts). "Settled" refers to the spec's Decisions
// "Settled before building task c" and "Settled before building tasks f and g".

const TooltipDelayMilliseconds = 300;
const DiagnosticsSection = "diagnostics--section";
const OriginNote = "From the module diagnostics of this host's agent, not from Elohim itself.";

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
  page.unmount();
  localStorage.clear();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

async function pass(milliseconds: number) {
  await vi.advanceTimersByTimeAsync(milliseconds);
  await flushPromises();
}

async function open(
  host: string,
  sources: Partial<ScreenDataSources> = {},
  section?: string,
): Promise<Router> {
  const query = section === undefined ? "" : `?section=${section}`;
  page = await mountWithScreens(HostPage, {}, hostWithModulesSources(sources), {
    path: `/hosts/${host}${query}`,
    routePattern: "/hosts/:machineId",
    live,
  });
  await flushPromises();
  return page.vm.$router;
}

const panel = (id: string) => page.get(`[data-panel="${id}"]`);

async function goTo(router: Router, section: string) {
  await router.push({ query: { section } });
  await flushPromises();
}

/**
 * A capability that answers when the test says so; the card's status, which
 * loads with the Overview, answers at once and isn't counted.
 */
function heldRun() {
  let settle: {
    resolve: (answered: CapabilityAnswer) => void;
    reject: (runFailure: unknown) => void;
  };
  const runCapability = vi.fn(
    (request: CapabilityRequest) =>
      new Promise<CapabilityAnswer>((resolve, reject) => {
        expect(request.capability).not.toBe("status");
        settle = { resolve, reject };
      }),
  );
  return {
    runCapability,
    sources: {
      runCapability: (request: CapabilityRequest) =>
        request.capability === "status"
          ? Promise.resolve(answer({ ageSeconds: 7200 }))
          : runCapability(request),
    },
    async succeed(answered: CapabilityAnswer) {
      settle.resolve(answered);
      await flushPromises();
    },
    async fail(failure: unknown) {
      settle.reject(failure);
      await flushPromises();
    },
  };
}

function statusOf(panelId: string): string {
  return panel(panelId).get("[role=status]").text();
}

async function submit(panelId: string) {
  await panel(panelId).get("form").trigger("submit");
  await flushPromises();
}

/** The text of `shown` without what `hidden` selects, with its words spaced as they're shown. */
function textWithout(shown: { element: Element }, hidden: string): string {
  const copy = shown.element.cloneNode(true) as Element;
  for (const element of copy.querySelectorAll(hidden)) element.remove();
  const words: string[] = [];
  for (const child of copy.querySelectorAll("span")) {
    const word = child.textContent.trim();
    if (word !== "") words.push(word);
  }
  return words.join(" ");
}
const visibleText = (shown: { element: Element }) => textWithout(shown, ".sr-only");
const spokenText = (shown: { element: Element }) => textWithout(shown, '[aria-hidden="true"]');

describe("AC-9: a module's card on the Overview", () => {
  it("shows what its capability answers, after the core's cards, with the module's ID as a chip", async () => {
    const runCapability = vi.fn(() => Promise.resolve(answer({ ageSeconds: 7200 })));
    await open("server", { runCapability });
    const card = panel("backup--last-backup");
    expect(card.get("h2").text()).toContain("Last backup");
    expect(card.text()).toContain("2 h");
    const chip = card.get("h2 [data-module-chip]");
    // The owner's decision: "Module" in visible words, and the whole for screen readers.
    expect(visibleText(chip)).toBe("Module backup");
    expect(spokenText(chip)).toBe("From the module backup");
    expect(chip.get(".font-mono").text()).toBe("backup");
    expect(runCapability).toHaveBeenCalledWith({
      panelId: "backup--last-backup",
      module: "backup",
      capability: "status",
      machineId: "server",
      input: {},
    });
    const ids = page.findAll("[data-panel]").map((shown) => shown.attributes("data-panel"));
    expect(ids.at(-1)).toBe("backup--last-backup");
  });

  // Settled, "A module's panels say whose they are": in every state.
  it("keeps the chip when it couldn't load", async () => {
    await open("server", {
      runCapability: () => Promise.reject(new CapabilityRunError("The module failed.", true)),
    });
    const card = panel("backup--last-backup");
    expect(card.attributes("role")).toBe("alert");
    expect(spokenText(card.get("h2 [data-module-chip]"))).toBe("From the module backup");
  });

  it("is drawn within its card, whatever its text", async () => {
    await open("server");
    expect(panel("backup--last-backup").classes()).toEqual(
      expect.arrayContaining(["contain-paint", "wrap-anywhere"]),
    );
    expect(panel("current-values").classes()).not.toContain("contain-paint");
  });
});

describe("AC-9: a module's header action", () => {
  it("is in the host's header before Update agent, and says whose it is in its tooltip", async () => {
    await open("server");
    const header = page.get("header");
    const buttons = header.findAll("button").map((button) => button.text());
    expect(buttons).toEqual(["Back up now", "Update agent"]);
    const action = header.get("button");
    const description = document.getElementById(action.attributes("aria-describedby") ?? "");
    expect(description?.textContent).toBe(
      "From the module backup of this host's agent, not from Elohim itself.",
    );
    await action.trigger("pointermove");
    await pass(TooltipDelayMilliseconds);
    expect(document.body.querySelector("[role=tooltip]")?.textContent).toBe(
      "From the module backup of this host's agent, not from Elohim itself.",
    );
  });

  // Settled, "Results" and "Header actions send an empty input".
  it("runs its capability once with an empty input, and says Done until it's pressed again", async () => {
    const run = heldRun();
    await open("server", run.sources);
    const action = page.get("header button");
    await action.trigger("click");
    await action.trigger("click");
    expect(run.runCapability).toHaveBeenCalledOnce();
    expect(run.runCapability).toHaveBeenCalledWith({
      panelId: "backup--back-up-now",
      module: "backup",
      capability: "run",
      machineId: "server",
      input: {},
    });
    expect(action.attributes("aria-disabled")).toBe("true");
    const status = () => panel("backup--back-up-now").get("[role=status]").text();
    expect(status()).toBe("Running…");
    await run.succeed(answer({}, 23));
    expect(status()).toBe("Done in 23 ms");
    await action.trigger("click");
    expect(status()).toBe("Running…");
    await run.fail(new CapabilityRunError("The connection to the host's agent was lost.", true));
    expect(status()).toBe(
      "Couldn't run Back up now. The connection to the host's agent was lost. It may have run.",
    );
    // Found in task f's security review: the title is cut there as on the button.
    const shownTitle = panel("backup--back-up-now").get("[role=status] span span");
    expect(shownTitle.text()).toBe("Back up now");
    expect(shownTitle.classes()).toEqual(expect.arrayContaining(["max-w-cell", "truncate"]));
    expect(run.runCapability).toHaveBeenCalledTimes(2);
  });

  // Settled, "While the machine isn't up, a module's buttons are disabled".
  it("waits for the host to be up, with the reason", async () => {
    const runCapability = vi.fn(() => Promise.resolve(answer({})));
    const down = { ...fixtureMachines.server, ...notUp("down", NoAnswer) };
    await open("server", {
      runCapability,
      fetchOperation: (request) => {
        if (request.operation === "getMachine") return Promise.resolve(down);
        return hostWithModulesSources().fetchOperation(request, new AbortController().signal);
      },
    });
    runCapability.mockClear();
    const action = page.get("header button");
    expect(action.attributes("aria-disabled")).toBe("true");
    expect(document.getElementById(action.attributes("aria-describedby") ?? "")?.textContent).toBe(
      "The host isn't up. From the module backup of this host's agent, not from Elohim itself.",
    );
    await action.trigger("click");
    await flushPromises();
    expect(runCapability).not.toHaveBeenCalled();
  });
});

describe("AC-9 and AC-10: the Diagnostics section", () => {
  it("is in the Host group after the core's, with the module icon and whose it is", async () => {
    await open("server");
    const sectionList = page.get("nav[aria-label=Sections]");
    expect(sectionList.text()).toContain("HostSettingsModulesDiagnostics");
    const entry = sectionList.get(`a[href*="${DiagnosticsSection}"]`);
    expect(entry.find("[data-module-icon]").exists()).toBe(true);
    const description = document.getElementById(entry.attributes("aria-describedby") ?? "");
    expect(description?.textContent).toBe(OriginNote);
    // The core's entries have none.
    expect(
      sectionList.get('a[href*="section=settings"]').attributes("aria-describedby"),
    ).toBeUndefined();
    await entry.trigger("pointermove");
    await pass(TooltipDelayMilliseconds);
    expect(document.body.querySelector("[role=tooltip]")?.textContent).toBe(OriginNote);
  });

  it("says first whose panels these are, with the ID in monospace", async () => {
    await open("server", {}, DiagnosticsSection);
    const origin = page.get("[data-module-origin]");
    expect(origin.text()).toContain(
      "These panels come from a module of this host's agent, not from Elohim itself. Its ID: diagnostics",
    );
    expect(origin.get(".font-mono").text()).toBe("diagnostics");
    const ids = page.findAll("[data-panel]").map((shown) => shown.attributes("data-panel"));
    expect(ids.slice(ids.indexOf("diagnostics--_origin"))).toEqual([
      "diagnostics--_origin",
      "diagnostics--echo",
      "diagnostics--round-trip",
      "diagnostics--self-test",
      "diagnostics--send-test-event",
      "diagnostics--heartbeat",
      "diagnostics--test-events",
    ]);
    // In its own section a card has no chip: the panel above says it for all.
    expect(page.find("[data-module-chip]").exists()).toBe(false);
  });

  // Settled, "A module's panels say whose they are": also when the list can't be read.
  it("says whose its panels are while the modules can't be read", async () => {
    await open(
      "server",
      {
        fetchOperation: (request, signal) =>
          request.operation === "listMachineModules"
            ? Promise.reject(new PanelLoadError("The hub answered 500."))
            : hostWithModulesSources().fetchOperation(request, signal),
      },
      DiagnosticsSection,
    );
    const origin = page.get("[data-module-origin]");
    expect(origin.text()).toContain("not from Elohim itself. Its ID: diagnostics");
    expect(origin.text()).toContain("Couldn't check how the module is. The hub answered 500.");
  });

  // AC-10, settled "The result of a capability form" and "Results".
  it("runs echo and shows the declared values of its result, and how long it took and its size", async () => {
    const run = heldRun();
    await open("server", run.sources, DiagnosticsSection);
    const echo = panel("diagnostics--echo");
    expect(echo.get("h2").text()).toBe("Echo");
    await echo.get("input").setValue("hello");
    await submit("diagnostics--echo");
    expect(run.runCapability).toHaveBeenCalledWith({
      panelId: "diagnostics--echo",
      module: "diagnostics",
      capability: "echo",
      machineId: "server",
      input: { text: "hello" },
    });
    expect(statusOf("diagnostics--echo")).toBe("Running…");
    await run.succeed(answer({ text: "hello", note: "from the settings" }, 23));
    // {"text":"hello","note":"from the settings"} is 43 bytes.
    expect(statusOf("diagnostics--echo")).toBe(
      "Answered in 23 ms, 43 BTexthelloNotefrom the settings",
    );
    expect(echo.find("pre").exists()).toBe(false);
  });

  // Settled: "That line is all that round trip and the test event show."
  it("shows only how long a round trip took, and its size", async () => {
    const runCapability = vi.fn(() =>
      Promise.resolve(answer({ payload: "x".repeat(16_384 - 14) }, 1_234)),
    );
    await open("server", { runCapability }, DiagnosticsSection);
    await submit("diagnostics--round-trip");
    expect(runCapability).toHaveBeenCalledWith(
      expect.objectContaining({ capability: "round_trip", input: { payloadBytes: 1024 } }),
    );
    expect(statusOf("diagnostics--round-trip")).toBe("Answered in 1.2 s, 16 KiB");
    expect(panel("diagnostics--round-trip").find("pre").exists()).toBe(false);
    expect(panel("diagnostics--round-trip").find("dl").exists()).toBe(false);
  });

  // Settled: "A self-test that failed says so in words, without a status color."
  it("says in words that a self-test failed, without a status color", async () => {
    const runCapability = vi.fn(() =>
      Promise.resolve(
        answer({
          succeeded: false,
          stage: "start",
          reason: "fork refused",
          durationMilliseconds: 4,
        }),
      ),
    );
    await open("server", { runCapability }, DiagnosticsSection);
    await submit("diagnostics--self-test");
    const values = panel("diagnostics--self-test").get("dl");
    expect(values.text()).toBe("ResultFailedLast stageStarting itReasonfork refused");
    expect(values.html()).not.toMatch(/text-(warning|critical|down)/);
  });

  it("charts its heartbeat over a fixed hour, live, without a range picker", async () => {
    const sources = hostWithModulesSources();
    const fetchMetrics = vi.fn((query: MetricsQuery, signal: AbortSignal) =>
      sources.fetchMetrics(query, signal),
    );
    await open("server", { fetchMetrics }, DiagnosticsSection);
    expect(page.find("[data-range-picker]").exists()).toBe(false);
    const asked = fetchMetrics.mock.calls.find(
      ([query]) => query.panelId === "diagnostics--heartbeat",
    );
    expect(asked?.[0]).toMatchObject({
      machineId: "server",
      series: ["diagnostics.heartbeat_count"],
    });
    expect((asked?.[0].to ?? 0) - (asked?.[0].from ?? 0)).toBe(3_600_000);
    expect(live.followed()).toContain("metricSamples/server/diagnostics.heartbeat_count");
  });

  // Settled, "The records layout" and "The events data source".
  it("lists its test events by time to the second, in the data's order, and follows new ones", async () => {
    let events: unknown[] = [];
    const fetchOperation = vi.fn((request: Parameters<ScreenDataSources["fetchOperation"]>[0]) =>
      request.operation === "listModuleEvents"
        ? Promise.resolve({ events })
        : hostWithModulesSources().fetchOperation(request, new AbortController().signal),
    );
    await open("server", { fetchOperation }, DiagnosticsSection);
    const table = () => panel("diagnostics--test-events");
    expect(table().text()).toContain("No test events yet.");
    expect(fetchOperation).toHaveBeenCalledWith(
      {
        operation: "listModuleEvents",
        parameters: { id: "server", module: "diagnostics", event: "test" },
      },
      expect.anything(),
    );
    events = [
      {
        id: 2,
        module: "diagnostics",
        event: "test",
        time: Date.UTC(2026, 11, 1, 11, 59, 30),
        summary: "second",
      },
      {
        id: 1,
        module: "diagnostics",
        event: "test",
        time: Date.UTC(2026, 11, 1, 11, 58, 5),
        summary: "first",
      },
    ];
    live.emit(
      { kind: "moduleEvents", machineId: "server" },
      { module: "diagnostics", event: "test", time: Date.now(), summary: "second" },
    );
    await pass(100);
    expect(
      table()
        .findAll("thead th")
        .map((header) => header.text()),
    ).toEqual(["Time", "Message"]);
    expect(table().find("thead button").exists()).toBe(false);
    expect(
      table()
        .findAll("tbody th")
        .map((cell) => cell.text()),
    ).toEqual(["1 Dec 2026, 11:59:30", "1 Dec 2026, 11:58:05"]);
    expect(table().text()).not.toContain("State");
  });
});

// Settled, "A failed module's section says so at its top".
describe("a failed module's section", () => {
  function listing(changes: Partial<MachineModule>, machine = fixtureMachines.server) {
    return {
      fetchOperation: (request: Parameters<ScreenDataSources["fetchOperation"]>[0]) => {
        if (request.operation === "listMachineModules")
          return Promise.resolve(machineModules({ diagnostics: changes }));
        if (request.operation === "getMachine") return Promise.resolve(machine);
        return hostWithModulesSources().fetchOperation(request, new AbortController().signal);
      },
    };
  }

  it("has a banner with the reason in words, and a link to Modules", async () => {
    await open("server", listing({ state: "failed", stateReason: "panicked" }), DiagnosticsSection);
    const banner = page.get("[data-module-origin] [data-banner]");
    expect(banner.text()).toContain("The module has failed");
    expect(banner.text()).toContain(
      "The module stopped on a fault of its own (a panic). The agent's log has the details.",
    );
    expect(banner.get("a").attributes("href")).toBe("/hosts/server?section=modules");
    expect(banner.classes()).toContain("bg-warning-tint");
  });

  it("follows the machine's topic, and reads the list every 15 seconds", async () => {
    let state: MachineModule["state"] = "running";
    const fetchOperation = vi.fn((request: Parameters<ScreenDataSources["fetchOperation"]>[0]) =>
      request.operation === "listMachineModules"
        ? Promise.resolve(machineModules({ diagnostics: { state, stateReason: "crashed" } }))
        : hostWithModulesSources().fetchOperation(request, new AbortController().signal),
    );
    await open("server", { fetchOperation }, DiagnosticsSection);
    expect(page.find("[data-module-origin] [data-banner]").exists()).toBe(false);
    state = "failed";
    live.emit({ kind: "machineState", machineId: "server" }, {});
    await pass(100);
    expect(page.find("[data-module-origin] [data-banner]").exists()).toBe(true);
    state = "running";
    await pass(15_000);
    expect(page.find("[data-module-origin] [data-banner]").exists()).toBe(false);
  });

  it("has none while the host isn't up, or the hub has the module's state from before", async () => {
    const down = { ...fixtureMachines.server, ...notUp("down", NoAnswer) };
    await open(
      "server",
      listing({ state: "failed", stateReason: "crashed" }, down),
      DiagnosticsSection,
    );
    expect(page.find("[data-module-origin] [data-banner]").exists()).toBe(false);
    page.unmount();
    await open(
      "server",
      listing({ state: "failed", stateReason: "crashed", stale: true }),
      DiagnosticsSection,
    );
    expect(page.find("[data-module-origin] [data-banner]").exists()).toBe(false);
  });
});

// Settled before building task c, "What tells an open page that the panels
// changed", and settled before f and g, "The modules list": the machine is part
// of the screen's query.
describe("the host screen with its modules", () => {
  it("is read for the page's machine, and again when its topic says so and after a reconnect", async () => {
    const fetchScreen = vi.fn(() => Promise.resolve(HostWithModulesScreen));
    await open("server", { fetchScreen });
    expect(fetchScreen).toHaveBeenCalledWith("host", expect.anything(), "server");
    expect(live.followed()).toContain("machineState/server");
    fetchScreen.mockClear();
    live.acknowledge({ kind: "machineState", machineId: "server" });
    await pass(100);
    expect(fetchScreen).toHaveBeenCalledOnce();
    live.emit({ kind: "machineState", machineId: "server" }, {});
    await pass(100);
    expect(fetchScreen).toHaveBeenCalledTimes(2);
    live.setState("reconnecting");
    live.setState("live");
    await pass(100);
    expect(fetchScreen).toHaveBeenCalledTimes(3);
  });

  it("never shows one host's panels on another's page", async () => {
    const fetchScreen = vi.fn((screenId: string, signal: AbortSignal, machineId?: string) =>
      Promise.resolve(machineId === "server" ? HostWithModulesScreen : HostScreen),
    );
    const router = await open("server", { fetchScreen });
    expect(page.find('[data-panel="backup--last-backup"]').exists()).toBe(true);
    const held = never<Screen>();
    fetchScreen.mockImplementation((screenId, signal, machineId) =>
      machineId === "server" ? Promise.resolve(HostWithModulesScreen) : held,
    );
    await router.push("/hosts/raspberryPi");
    await flushPromises();
    expect(page.find('[data-panel="backup--last-backup"]').exists()).toBe(false);
    expect(page.text()).not.toContain("Back up now");
  });

  // AC-9: a module whose declaration is invalid gets no panels from the hub,
  // and the page works without them.
  it("works without any module's panels", async () => {
    await open("server", { fetchScreen: () => Promise.resolve(HostScreen) });
    expect(page.find("[data-module-chip]").exists()).toBe(false);
    expect(page.get("header").text()).toContain("Update agent");
    expect(page.get("nav[aria-label=Sections]").text()).not.toContain("Diagnostics");
  });
});

// Settled, "The section being looked at goes away".
describe("a module's section that goes away", () => {
  it("says so in its place with a link to Modules, keeps the address, and comes back by itself", async () => {
    let screen = HostWithModulesScreen;
    const router = await open(
      "server",
      { fetchScreen: () => Promise.resolve(screen) },
      DiagnosticsSection,
    );
    panel("diagnostics--echo").get("input").element.focus();
    // Disabled elsewhere: the hub publishes on the machine's topic.
    screen = HostScreen;
    live.emit({ kind: "machineState", machineId: "server" }, {});
    await pass(100);
    const gone = page.get("[data-module-section-gone]");
    expect(gone.text()).toContain("The section of the module diagnostics isn't on this page now.");
    expect(gone.text()).toContain("developer mode is turned off");
    expect(gone.get("a").attributes("href")).toBe("/hosts/server?section=modules");
    expect(router.currentRoute.value.query.section).toBe(DiagnosticsSection);
    expect(document.activeElement).toBe(gone.get("p").element);
    expect(page.find('nav[aria-label=Sections] [aria-current="page"]').exists()).toBe(false);

    screen = HostWithModulesScreen;
    live.emit({ kind: "machineState", machineId: "server" }, {});
    await pass(100);
    expect(page.find("[data-module-section-gone]").exists()).toBe(false);
    expect(page.find('[data-panel="diagnostics--echo"]').exists()).toBe(true);
  });

  // AC-9: a module that's disabled takes its card and header action with it
  // from a page that's open.
  it("takes the module's card and header action from the Overview too", async () => {
    let screen = HostWithModulesScreen;
    await open("server", { fetchScreen: () => Promise.resolve(screen) });
    expect(page.find('[data-panel="backup--last-backup"]').exists()).toBe(true);
    expect(page.get("header").text()).toContain("Back up now");
    screen = HostScreen;
    live.emit({ kind: "machineState", machineId: "server" }, {});
    await pass(100);
    expect(page.find('[data-panel="backup--last-backup"]').exists()).toBe(false);
    expect(page.get("header").text()).not.toContain("Back up now");
    expect(page.find('[data-panel="current-values"]').exists()).toBe(true);
  });

  it("isn't what an unknown core section gives", async () => {
    await open("server", {}, "no-such-section");
    expect(page.find("[data-module-section-gone]").exists()).toBe(false);
    expect(page.find('[data-panel="current-values"]').exists()).toBe(true);
  });
});

// Settled, "Answers that arrive late".
describe("an answer that arrives late", () => {
  it("doesn't put a refusal at a field that was changed since, nor take the focus from where it went", async () => {
    const run = heldRun();
    await open("server", run.sources, DiagnosticsSection);
    const input = () => panel("diagnostics--echo").get("input");
    await input().setValue("first");
    await submit("diagnostics--echo");
    await input().setValue("second");
    await run.fail(new RefusedFieldsError("Refused.", new Map([["/text", "Too long."]])));
    expect(input().attributes("aria-invalid")).toBeUndefined();
    expect((input().element as HTMLInputElement).value).toBe("second");
    expect(page.text()).not.toContain("Too long.");
  });

  it("puts a refusal at its field, and moves the focus there only if it's still where it was", async () => {
    const run = heldRun();
    await open("server", run.sources, DiagnosticsSection);
    const echo = panel("diagnostics--echo");
    await echo.get("input").setValue("first");
    const button = echo.get("button[type=submit]");
    (button.element as HTMLButtonElement).focus();
    await submit("diagnostics--echo");
    const elsewhere = panel("diagnostics--send-test-event").get("input");
    (elsewhere.element as HTMLInputElement).focus();
    await run.fail(new RefusedFieldsError("Refused.", new Map([["/text", "Too long."]])));
    expect(echo.get("input").attributes("aria-invalid")).toBe("true");
    expect(echo.text()).toContain("Too long.");
    expect(document.activeElement).toBe(elsewhere.element);

    (button.element as HTMLButtonElement).focus();
    await submit("diagnostics--echo");
    await run.fail(new RefusedFieldsError("Refused.", new Map([["/text/0", "Not this."]])));
    expect(document.activeElement).toBe(echo.get("input").element);
    expect(echo.text()).toContain("Not this.");
  });

  it("is dropped after the section was left, which doesn't ask and doesn't stop the run", async () => {
    const run = heldRun();
    const router = await open("server", run.sources, DiagnosticsSection);
    await panel("diagnostics--echo").get("input").setValue("hello");
    await submit("diagnostics--echo");
    await goTo(router, "overview");
    expect(document.body.querySelector("[role=alertdialog]")).toBeNull();
    expect(router.currentRoute.value.query.section).toBe("overview");
    await run.fail(new CapabilityRunError("The module failed.", true));
    await goTo(router, DiagnosticsSection);
    expect(page.text()).not.toContain("The module failed.");
    expect(run.runCapability).toHaveBeenCalledOnce();
  });

  it("keeps what a one-shot form had while the screen is read again", async () => {
    const runCapability = vi.fn(() => Promise.resolve(answer({ text: "hello", note: "" })));
    await open("server", { runCapability }, DiagnosticsSection);
    await panel("diagnostics--echo").get("input").setValue("hello");
    await submit("diagnostics--echo");
    await panel("diagnostics--echo").get("input").setValue("typed since");
    live.emit({ kind: "machineState", machineId: "server" }, {});
    live.setState("reconnecting");
    live.setState("live");
    await pass(100);
    const echo = panel("diagnostics--echo");
    expect((echo.get("input").element as HTMLInputElement).value).toBe("typed since");
    expect(statusOf("diagnostics--echo")).toContain("Texthello");
    // A run is never repeated by itself.
    expect(runCapability).toHaveBeenCalledOnce();
  });

  // Not covered by the rulings, chosen: a declaration that changes during a run
  // (an agent updated meanwhile) doesn't change how its answer is shown.
  it("is shown with what the form declared when it was sent", async () => {
    const run = heldRun();
    let screen = HostWithModulesScreen;
    await open(
      "server",
      { ...run.sources, fetchScreen: () => Promise.resolve(screen) },
      DiagnosticsSection,
    );
    await panel("diagnostics--echo").get("input").setValue("hello");
    await submit("diagnostics--echo");
    screen = structuredClone(HostWithModulesScreen);
    const section = screen.sections.find(({ id }) => id === DiagnosticsSection);
    const echo = section?.panels.find(({ id }) => id === "diagnostics--echo");
    if (echo?.options === undefined) throw new Error("no echo");
    (echo.options as { result: unknown[] }).result = [{ label: "Other", pointer: "/note" }];
    live.emit({ kind: "machineState", machineId: "server" }, {});
    await pass(100);
    await run.succeed(answer({ text: "hello", note: "n" }));
    expect(statusOf("diagnostics--echo")).toContain("TexthelloNoten");
  });
});
