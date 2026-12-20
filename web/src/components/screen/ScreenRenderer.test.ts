import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { Panel, Screen } from "../../api/screen.gen";
import { PanelLoadError, type ScreenDataSources } from "../../screens/dataSources";
import {
  mountWithScreens,
  never,
  screenOf,
  stubResizeObserver,
  testLiveChannel,
  testSources,
} from "../../testing/screenTesting";
import ScreenRenderer from "./ScreenRenderer.vue";

let wrapper: VueWrapper | undefined;

beforeEach(() => {
  stubResizeObserver();
});

afterEach(() => {
  wrapper?.unmount();
  wrapper = undefined;
  localStorage.clear();
  vi.unstubAllGlobals();
});

function stat(id: string, span: number, pointer = `/${id}`): Panel {
  return {
    id,
    type: "stat",
    title: id.toUpperCase(),
    layout: { span },
    binding: { kind: "api", operation: "getVersion", pointer },
  };
}

async function render(sources: ScreenDataSources, path = "/") {
  wrapper = await mountWithScreens(
    ScreenRenderer,
    { screenId: "test", fallbackTitle: "Screen" },
    sources,
    {
      path,
    },
  );
  return wrapper;
}

function serving(screen: Screen, overrides: Partial<ScreenDataSources> = {}): ScreenDataSources {
  return testSources({
    fetchScreen: () => Promise.resolve(screen),
    fetchOperation: () => Promise.resolve({ one: "first", two: "second", three: "third" }),
    ...overrides,
  });
}

// AC-8: the renderer turns a declaration into a page of panels.
describe("ScreenRenderer", () => {
  it("lays panels out on a 12-column grid by their spans", async () => {
    const page = await render(serving(screenOf(stat("one", 4), stat("two", 8), stat("three", 12))));
    expect(page.get("h1").text()).toBe("Test screen");
    expect(page.get("[data-grid]").classes()).toContain("grid-cols-12");
    const cells = page.findAll("[data-grid] > div");
    const spans: string[] = [];
    // The full width comes first: the declared span takes over where there's room.
    for (const cell of cells) {
      spans.push(
        `${cell.text()} ${cell.classes().slice(0, 1).concat(cell.classes().slice(-1)).join(" ")}`,
      );
    }
    expect(spans).toEqual([
      "ONEfirst col-span-12 @3xl:col-span-4",
      "TWOsecond col-span-12 @3xl:col-span-8",
      "THREEthird col-span-12 @3xl:col-span-12",
    ]);
  });

  it("keeps the other panels when one panel fails", async () => {
    const failing: Panel = {
      ...stat("two", 4),
      binding: { kind: "api", operation: "getSettings", pointer: "/two" },
    };
    const fetchOperation = vi.fn<ScreenDataSources["fetchOperation"]>((request) =>
      request.operation === "getSettings"
        ? Promise.reject(new PanelLoadError("The hub answered 500 Internal Server Error."))
        : Promise.resolve({ one: "first", three: "third" }),
    );
    const page = await render(
      serving(screenOf(stat("one", 4), failing, stat("three", 4)), { fetchOperation }),
    );
    const cells = page.findAll("[data-grid] > div");
    expect(cells[0]?.text()).toBe("ONEfirst");
    expect(cells[1]?.get('[role="alert"]').text()).toContain(
      "The hub answered 500 Internal Server Error.",
    );
    expect(cells[2]?.text()).toBe("THREEthird");
  });

  it("lists sections when there's more than one, showing the one the address names", async () => {
    const screen: Screen = {
      id: "test",
      title: "Test screen",
      sections: [
        { id: "overview", title: "Overview", panels: [stat("one", 6)] },
        { id: "details", title: "Details", panels: [stat("two", 6)] },
      ],
    };
    const first = await render(serving(screen));
    expect(first.text()).toContain("Overview");
    expect(first.text()).toContain("Details");
    expect(first.get("[data-grid]").text()).toBe("ONEfirst");
    first.unmount();
    wrapper = undefined;

    const second = await render(serving(screen), "/?section=details");
    expect(second.get("[data-grid]").text()).toBe("TWOsecond");
  });

  it("shows no section list for one section", async () => {
    const page = await render(serving(screenOf(stat("one", 12))));
    expect(page.find('nav[aria-label="Sections"]').exists()).toBe(false);
  });

  it("puts header actions in the page header, from whichever section declares them", async () => {
    const action: Panel = {
      id: "open-hosts",
      type: "headerAction",
      title: "Open hosts",
      layout: { span: 12 },
      options: { action: { label: "Open hosts", to: "/hosts" } },
    };
    const screen: Screen = {
      id: "test",
      title: "Test screen",
      sections: [
        { id: "overview", title: "Overview", panels: [stat("one", 6)] },
        { id: "details", title: "Details", panels: [action, stat("two", 6)] },
      ],
    };
    const page = await render(serving(screen));
    const heading = page.get("h1").element.parentElement;
    expect(heading?.textContent).toContain("Open hosts");
    expect(page.get("[data-grid]").text()).not.toContain("Open hosts");
  });

  // AC-13: the tab follows the topics of the panels on screen, and drops
  // them when the panels leave.
  it("follows the live topics of the section on screen, and updates its panels in place", async () => {
    const channel = testLiveChannel();
    const screen: Screen = {
      id: "test",
      title: "Test screen",
      sections: [
        {
          id: "overview",
          title: "Overview",
          panels: [
            { ...stat("one", 6), live: { topic: "machineState", machine: { value: "nas" } } },
          ],
        },
        {
          id: "details",
          title: "Details",
          panels: [
            { ...stat("two", 6), live: { topic: "moduleEvents", machine: { value: "nas" } } },
          ],
        },
      ],
    };
    const fetchOperation = vi
      .fn<ScreenDataSources["fetchOperation"]>()
      .mockResolvedValue({ one: "first", two: "second" });
    wrapper = await mountWithScreens(
      ScreenRenderer,
      { screenId: "test", fallbackTitle: "Screen" },
      serving(screen, { fetchOperation }),
      { live: channel },
    );
    expect(channel.followed()).toEqual(["machineState/nas"]);

    const sectionLinks = wrapper.findAll('nav[aria-label="Sections"] a');
    await sectionLinks[1]?.trigger("click");
    await flushPromises();
    expect(channel.followed()).toEqual(["moduleEvents/nas"]);

    fetchOperation.mockResolvedValue({ two: "second, updated" });
    channel.emit(
      { kind: "moduleEvents", machineId: "nas" },
      { module: "backup", event: "snapshot_taken", time: 1, summary: "Snapshot 1 taken" },
    );
    await vi.waitFor(() => {
      expect(wrapper?.get("[data-grid]").text()).toBe("TWOsecond, updated");
    });
  });

  it("says it's loading the screen, then shows it", async () => {
    let answer: (screen: Screen) => void = () => undefined;
    const page = await render(
      serving(screenOf(stat("one", 12)), {
        fetchScreen: () =>
          new Promise<Screen>((resolve) => {
            answer = resolve;
          }),
      }),
    );
    expect(page.get("h1").text()).toBe("Screen");
    expect(page.get('[role="status"]').text()).toBe("Loading…");
    answer(screenOf(stat("one", 12)));
    await flushPromises();
    expect(page.get("[data-grid]").text()).toBe("ONEfirst");
  });

  it("shows the error state with the reason when the screen fails, and retries", async () => {
    const fetchScreen = vi
      .fn<ScreenDataSources["fetchScreen"]>()
      .mockRejectedValueOnce(new PanelLoadError("The hub answered 404 Not Found: No screen test."))
      .mockResolvedValueOnce(screenOf(stat("one", 12)));
    const page = await render(serving(screenOf(stat("one", 12)), { fetchScreen }));
    const alert = page.get('[role="alert"]');
    expect(alert.text()).toContain("This screen");
    expect(alert.text()).toContain(
      "Couldn't load. The hub answered 404 Not Found: No screen test.",
    );
    await alert.get("button").trigger("click");
    await flushPromises();
    expect(page.get("[data-grid]").text()).toBe("ONEfirst");
  });

  it("keeps the page while panels are still loading", async () => {
    const page = await render(
      serving(screenOf(stat("one", 12)), { fetchOperation: () => never() }),
    );
    expect(page.get("h1").text()).toBe("Test screen");
    expect(page.get("[data-grid]").text()).toContain("Loading…");
  });
});
