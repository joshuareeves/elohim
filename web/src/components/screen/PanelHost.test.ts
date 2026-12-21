import { focusManager, onlineManager, QueryClient } from "@tanstack/vue-query";
import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { reactive } from "vue";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { Panel } from "../../api/screen.gen";
import { panelGallerySources } from "../../fixtures/panelGallery";
import { PanelLoadError, type ScreenDataSources } from "../../screens/dataSources";
import { galleryPanel } from "../../testing/gallery";
import {
  mountWithScreens,
  never,
  stubResizeObserver,
  testSources,
} from "../../testing/screenTesting";
import HeaderActionPanel from "../panels/HeaderActionPanel.vue";
import PanelCard from "./PanelCard.vue";
import PanelHost from "./PanelHost.vue";

let wrapper: VueWrapper | undefined;

beforeEach(() => {
  stubResizeObserver();
});

afterEach(() => {
  focusManager.setFocused(undefined);
  onlineManager.setOnline(true);
  wrapper?.unmount();
  wrapper = undefined;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

async function host(panel: Panel, sources: ScreenDataSources, path = "/", routePattern = "/") {
  wrapper = await mountWithScreens(PanelHost, { screenId: "panel-gallery", panel }, sources, {
    path,
    routePattern,
  });
  return wrapper;
}

// The gallery's form takes no data; bound to an operation, a form starts from its answer.
const boundForm: Panel = {
  ...galleryPanel("connection-check"),
  binding: { kind: "api", operation: "getVersion" },
};

// One panel of each type in the gallery, and what it shows once loaded.
const panelsByType: [type: string, panel: Panel, shows: string][] = [
  ["summaryStrip", galleryPanel("fleet-summary"), "62%Memory in use"],
  ["table", galleryPanel("hosts"), "10.0.0.11"],
  ["stat", galleryPanel("agent-version"), "v0.3.0"],
  ["chart", galleryPanel("cpu"), "Busy 80%"],
  ["form", boundForm, "Host"],
  ["banner", galleryPanel("problem-banner"), "install bundles can't be made"],
  ["code", galleryPanel("bundle"), "ELOHIM-BUNDLE-1"],
  ["hostList", galleryPanel("host-tiles"), "TrueNAS Mini"],
  ["overview", galleryPanel("overview"), "/var 93% full"],
  ["groupedTemperatures", galleryPanel("temperatures"), "Show each sensor"],
];

const stalled = testSources({ fetchOperation: () => never(), fetchMetrics: () => never() });
const failing = testSources({
  fetchOperation: () => Promise.reject(new PanelLoadError("The hub answered 503 Busy.")),
  fetchMetrics: () => Promise.reject(new PanelLoadError("The hub answered 503 Busy.")),
});

// AC-8 and AC-10: every panel type loads its own binding and has its own states.
describe.each(panelsByType)("a %s panel", (type, panel, shows) => {
  it("is of the type the gallery says", () => {
    expect(panel.type).toBe(type);
  });

  it("shows its data once loaded", async () => {
    const shown = await host(panel, panelGallerySources);
    expect(shown.text()).toContain(shows);
    // Not the error state; a banner's live regions are there all along.
    expect(shown.find('section[role="alert"]').exists()).toBe(false);
  });

  it("says it's loading while its data is on the way", async () => {
    const shown = await host(panel, stalled);
    if (type === "banner") {
      // A banner stays out of the way until there's something to say.
      expect(shown.text()).toBe("");
      return;
    }
    expect(shown.get('[role="status"]').text()).toBe("Loading…");
    expect(shown.text()).not.toContain(shows);
  });

  it("shows the guide's error state with the reason and Retry when its data fails", async () => {
    const shown = await host(panel, failing);
    const alert = shown.get('[role="alert"]');
    expect(alert.classes()).toEqual(
      expect.arrayContaining(["bg-warning-tint", "border-warning-border"]),
    );
    expect(alert.find("svg").exists()).toBe(true);
    expect(alert.get("h2").text()).toBe(panel.title ?? "This panel");
    expect(alert.text()).toContain("Couldn't load. The hub answered 503 Busy.");
    expect(alert.get("button").text()).toBe("Retry");
  });
});

describe("a panel's own fetch", () => {
  it("picks the panel's field out of the operation's answer with its pointer", async () => {
    const panel: Panel = {
      id: "version",
      type: "stat",
      title: "Hub version",
      layout: { span: 4 },
      binding: { kind: "api", operation: "getVersion", pointer: "/version" },
    };
    const fetchOperation = vi.fn(() => Promise.resolve({ version: "v1.2.3", other: "not shown" }));
    const shown = await host(panel, testSources({ fetchOperation }));
    expect(shown.text()).toBe("Hub versionv1.2.3");
    expect(fetchOperation).toHaveBeenCalledWith(
      { operation: "getVersion", parameters: {} },
      expect.any(AbortSignal),
    );
  });

  it("asks for metrics over the binding's range, at a fixed number of points", async () => {
    vi.spyOn(Date, "now").mockReturnValue(Date.UTC(2026, 11, 1, 12));
    const fetchMetrics = vi.fn(() =>
      Promise.resolve({ pointIntervalMilliseconds: 15_000, series: [] }),
    );
    const panel: Panel = {
      id: "cpu",
      type: "chart",
      title: "CPU",
      layout: { span: 6 },
      binding: {
        kind: "metrics",
        machine: { route: "machineId" },
        series: ["core.cpu_usage_ratio"],
        range: "6h",
      },
    };
    const shown = await host(
      panel,
      testSources({ fetchMetrics }),
      "/hosts/nas",
      "/hosts/:machineId",
    );
    expect(shown.text()).toContain("No data in this range.");
    expect(fetchMetrics).toHaveBeenCalledWith(
      {
        panelId: "cpu",
        machineId: "nas",
        series: ["core.cpu_usage_ratio"],
        labels: {},
        from: Date.UTC(2026, 11, 1, 6),
        to: Date.UTC(2026, 11, 1, 12),
        points: 300,
      },
      expect.any(AbortSignal),
    );
  });

  it("says which part of the address is missing, with Retry disabled as it can't help", async () => {
    const panel: Panel = {
      id: "cpu",
      type: "stat",
      title: "CPU",
      layout: { span: 4 },
      binding: {
        kind: "metrics",
        machine: { route: "machineId" },
        series: ["core.cpu_usage_ratio"],
      },
    };
    const fetchMetrics = vi.fn(() =>
      Promise.resolve({ pointIntervalMilliseconds: 15_000, series: [] }),
    );
    const shown = await host(panel, testSources({ fetchMetrics }));
    expect(shown.get('[role="alert"]').text()).toContain(
      "Couldn't load. This page's address has no machineId, which the panel needs.",
    );
    // Disabled with the reason, not hidden (spec review S7).
    const retry = shown.get("button");
    expect(retry.text()).toBe("Retry");
    expect(retry.attributes("aria-disabled")).toBe("true");
    expect(shown.text()).toContain("Trying again won't help");
    await retry.trigger("click");
    await flushPromises();
    expect(fetchMetrics).not.toHaveBeenCalled();
  });

  it("fetches again on Retry", async () => {
    const fetchOperation = vi
      .fn<ScreenDataSources["fetchOperation"]>()
      .mockRejectedValueOnce(new PanelLoadError("The hub answered 503 Busy."))
      .mockResolvedValueOnce({ version: "v1.2.3" });
    const panel = galleryPanel("agent-version");
    const shown = await host(panel, testSources({ fetchOperation }));
    await shown.get('[role="alert"] button').trigger("click");
    await flushPromises();
    expect(shown.find('[role="alert"]').exists()).toBe(false);
    expect(shown.text()).toContain("v1.2.3");
    expect(fetchOperation).toHaveBeenCalledTimes(2);
  });

  it("says a list panel got something other than a list", async () => {
    const shown = await host(
      galleryPanel("hosts"),
      testSources({ fetchOperation: () => Promise.resolve({ not: "a list" }) }),
    );
    expect(shown.get('[role="alert"]').text()).toContain(
      "The hub sent something other than a list.",
    );
  });

  it("logs a failure that isn't the hub's answer, and shows a plain reason", async () => {
    const logged = vi.spyOn(console, "error").mockReturnValue(undefined);
    const bug = new TypeError("undefined is not a function");
    const shown = await host(
      galleryPanel("agent-version"),
      testSources({ fetchOperation: () => Promise.reject(bug) }),
    );
    expect(shown.get('[role="alert"]').text()).toContain(
      "Couldn't load. Something went wrong loading it.",
    );
    expect(logged).toHaveBeenCalledWith(bug);
  });
});

// Spec review S3/R5: the error state is for a panel with nothing to show.
describe("a panel whose refetch fails", () => {
  function focusAgain() {
    focusManager.setFocused(false);
    focusManager.setFocused(true);
  }

  it("keeps what it loaded, with a quiet notice saying from when it is and why", async () => {
    const loadedAt = vi.spyOn(Date, "now").mockReturnValue(Date.UTC(2026, 11, 1, 12));
    const fetchOperation = vi
      .fn<ScreenDataSources["fetchOperation"]>()
      .mockResolvedValueOnce({ version: "v1.2.3" })
      .mockRejectedValueOnce(new PanelLoadError("The hub answered 503 Busy."));
    const shown = await host(galleryPanel("agent-version"), testSources({ fetchOperation }));
    // The moment of the data, not of the refetch that failed.
    loadedAt.mockReturnValue(Date.UTC(2026, 11, 1, 12, 30));
    focusAgain();
    await flushPromises();
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    expect(shown.text()).toContain("v1.2.3");
    expect(shown.find('[role="alert"]').exists()).toBe(false);
    expect(shown.get('[data-stale] [role="status"]').text()).toBe(
      "Couldn't refresh, so this may be out of date. It's from 1 Dec 2026, 12:00. The hub answered 503 Busy.",
    );
  });

  it("keeps a form's typed values", async () => {
    const fetchOperation = vi
      .fn<ScreenDataSources["fetchOperation"]>()
      .mockResolvedValueOnce({})
      .mockRejectedValueOnce(new PanelLoadError("The hub answered 503 Busy."));
    const shown = await host(boundForm, testSources({ fetchOperation }));
    await shown.get('input[type="text"]').setValue("typed by hand");
    focusAgain();
    await flushPromises();
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    expect(shown.get<HTMLInputElement>('input[type="text"]').element.value).toBe("typed by hand");
  });
});

// Spec ruling R1 / security review X1: a capability runs again only when the user asks.
describe("a data panel bound to a capability", () => {
  const capabilityStat: Panel = {
    id: "echo",
    type: "stat",
    title: "Echo",
    layout: { span: 4 },
    binding: {
      kind: "capability",
      module: "diagnostics",
      capability: "echo",
      machine: { value: "nas" },
    },
    options: { pointer: "/message" },
  };
  const retrying = () =>
    new QueryClient({ defaultOptions: { queries: { retry: 2, retryDelay: 0 } } });

  it("doesn't retry a failed run by itself, where an API panel does", async () => {
    const runCapability = vi.fn(() => Promise.reject(new PanelLoadError("The agent is offline.")));
    wrapper = await mountWithScreens(
      PanelHost,
      { screenId: "s", panel: capabilityStat },
      testSources({ runCapability }),
      {
        queryClient: retrying(),
      },
    );
    // The error state shows once the query has given up, retries included.
    await vi.waitFor(() => {
      expect(wrapper?.find('[role="alert"]').exists()).toBe(true);
    });
    expect(runCapability).toHaveBeenCalledTimes(1);
    wrapper.unmount();

    const fetchOperation = vi.fn(() =>
      Promise.reject(new PanelLoadError("The hub answered 503 Busy.")),
    );
    wrapper = await mountWithScreens(
      PanelHost,
      { screenId: "s", panel: galleryPanel("agent-version") },
      testSources({ fetchOperation }),
      {
        queryClient: retrying(),
      },
    );
    await vi.waitFor(() => {
      expect(fetchOperation).toHaveBeenCalledTimes(3);
    });
  });

  it("doesn't run again when the window regains focus or the network comes back", async () => {
    const runCapability = vi.fn(() =>
      Promise.resolve({ result: { message: "hello" }, durationMilliseconds: 5 }),
    );
    const shown = await host(capabilityStat, testSources({ runCapability }));
    expect(shown.text()).toContain("hello");
    focusManager.setFocused(false);
    focusManager.setFocused(true);
    onlineManager.setOnline(false);
    onlineManager.setOnline(true);
    await flushPromises();
    expect(runCapability).toHaveBeenCalledTimes(1);
  });
});

describe("a header action", () => {
  const updateAction: Panel = {
    id: "update",
    type: "headerAction",
    title: "Update agent",
    layout: { span: 12 },
    binding: { kind: "api", operation: "getVersion" },
    options: { action: { label: "Update", to: "/settings" } },
  };

  // Spec review S4.
  it("is disabled with the reason while its data loads", async () => {
    const shown = await host(updateAction, testSources({ fetchOperation: () => never() }));
    expect(shown.get("button").attributes("aria-disabled")).toBe("true");
    expect(shown.text()).toContain("Checking whether this applies…");
  });

  // Spec review S6.
  it("loads its data again from the Retry beside it", async () => {
    const fetchOperation = vi
      .fn<ScreenDataSources["fetchOperation"]>()
      .mockRejectedValueOnce(new PanelLoadError("The hub answered 503 Busy."))
      .mockResolvedValueOnce({});
    const shown = await host(updateAction, testSources({ fetchOperation }));
    expect(shown.text()).toContain(
      "Couldn't check whether this applies. The hub answered 503 Busy.",
    );
    await shown.get('[aria-label="Retry checking Update agent"]').trigger("click");
    await flushPromises();
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    expect(shown.get("button").attributes("aria-disabled")).toBeUndefined();
    expect(shown.find('[aria-label="Retry checking Update agent"]').exists()).toBe(false);
  });
});

const Echo = {
  kind: "capability",
  module: "diagnostics",
  capability: "echo",
  machine: { value: "nas" },
} as const;

// Fix round 2, B1: TanStack's refetch runs even a disabled query, which for an
// action would run its capability with no input, skipping the form.
describe("Retry on a panel that runs a capability on demand", () => {
  it("never runs a form's capability", async () => {
    const runCapability = vi.fn(() => Promise.resolve({ result: {}, durationMilliseconds: 5 }));
    const form: Panel = { ...galleryPanel("connection-check"), binding: Echo };
    const shown = await host(form, testSources({ runCapability }));
    shown.getComponent(PanelCard).vm.$emit("retry");
    await flushPromises();
    expect(runCapability).not.toHaveBeenCalled();
  });

  it("never runs a header action's capability", async () => {
    const runCapability = vi.fn(() => Promise.resolve({ result: {}, durationMilliseconds: 5 }));
    const action: Panel = {
      id: "restart",
      type: "headerAction",
      title: "Restart agent",
      layout: { span: 12 },
      binding: Echo,
    };
    const shown = await host(action, testSources({ runCapability }));
    shown.getComponent(HeaderActionPanel).vm.$emit("retry");
    await flushPromises();
    expect(runCapability).not.toHaveBeenCalled();
  });
});

// Fix round 2, W1: the query's options follow the panel's current binding.
it("takes a capability's query options when its binding changes to one", async () => {
  const properties = reactive<{ screenId: string; panel: Panel }>({
    screenId: "s",
    panel: galleryPanel("agent-version"),
  });
  const runCapability = vi.fn(() => Promise.reject(new PanelLoadError("The agent is offline.")));
  wrapper = await mountWithScreens(
    PanelHost,
    properties,
    testSources({ fetchOperation: () => Promise.resolve({ version: "v1" }), runCapability }),
    { queryClient: new QueryClient({ defaultOptions: { queries: { retry: 2, retryDelay: 0 } } }) },
  );
  properties.panel = {
    id: "agent-version",
    type: "stat",
    title: "Echo",
    layout: { span: 4 },
    binding: Echo,
    options: { pointer: "/message" },
  };
  await vi.waitFor(() => {
    expect(wrapper?.find('[role="alert"]').exists()).toBe(true);
  });
  expect(runCapability).toHaveBeenCalledTimes(1);
});

// Fix round 2, W2: as on a panel's card, Retry is disabled when it can't help.
it("disables a header action's Retry when the address lacks what it needs", async () => {
  const fetchOperation = vi.fn(() => Promise.resolve({ result: {}, durationMilliseconds: 5 }));
  const action: Panel = {
    id: "update",
    type: "headerAction",
    title: "Update agent",
    layout: { span: 12 },
    binding: { kind: "api", operation: "getScreen", parameters: { id: { route: "screenId" } } },
    options: { action: { label: "Update", to: "/settings" } },
  };
  const shown = await host(action, testSources({ fetchOperation }));
  const retry = shown.get('[aria-label="Retry checking Update agent"]');
  expect(retry.attributes("aria-disabled")).toBe("true");
  expect(shown.text()).toContain("Trying again won't help");
  await retry.trigger("click");
  await flushPromises();
  expect(fetchOperation).not.toHaveBeenCalled();
});

// Fix round 2, W3: capability panels don't refetch by themselves, so a stale
// one would stay stale without a Retry.
it("lets a stale capability-bound panel load again from its notice", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const runCapability = vi
    .fn<ScreenDataSources["runCapability"]>()
    .mockResolvedValueOnce({ result: { message: "first" }, durationMilliseconds: 5 })
    .mockRejectedValueOnce(new PanelLoadError("The agent is offline."))
    .mockResolvedValueOnce({ result: { message: "second" }, durationMilliseconds: 5 });
  const panel: Panel = {
    id: "echo",
    type: "stat",
    title: "Echo",
    layout: { span: 4 },
    binding: Echo,
    options: { pointer: "/message" },
  };
  wrapper = await mountWithScreens(
    PanelHost,
    { screenId: "s", panel },
    testSources({ runCapability }),
    { queryClient },
  );
  // As the reconnect refetch (AC 13) will.
  await queryClient.invalidateQueries();
  await flushPromises();
  const notice = wrapper.get("[data-stale]");
  expect(notice.text()).toContain("The agent is offline.");
  expect(wrapper.text()).toContain("first");
  await notice.get("button").trigger("click");
  await flushPromises();
  expect(runCapability).toHaveBeenCalledTimes(3);
  expect(wrapper.text()).toContain("second");
  expect(wrapper.find("[data-stale]").exists()).toBe(false);
});
