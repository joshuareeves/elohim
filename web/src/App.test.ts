import { QueryClient, VueQueryPlugin } from "@tanstack/vue-query";
import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createMemoryHistory } from "vue-router";

import App from "./App.vue";
import { createAppRouter } from "./router";
import { screenDataSourcesKey } from "./screens/dataSources";
import { stubResizeObserver, testSources } from "./testing/screenTesting";
import { SettingsScreen } from "./testing/settingsScreen";

const Mounted: VueWrapper[] = [];

// Add host has the Save bar of an object's page from the start, which measures itself.
beforeEach(() => {
  stubResizeObserver();
});

afterEach(() => {
  for (const wrapper of Mounted) wrapper.unmount();
  Mounted.length = 0;
  vi.unstubAllGlobals();
});

async function mountAt(path: string, sources = testSources()) {
  const router = createAppRouter(createMemoryHistory());
  await router.push(path);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = mount(App, {
    global: {
      plugins: [router, [VueQueryPlugin, { queryClient }]],
      provide: { [screenDataSourcesKey as symbol]: sources },
    },
    attachTo: document.body,
  });
  Mounted.push(wrapper);
  await flushPromises();
  return { wrapper, router };
}

// AC-1: the shell has the nav rail with Overview, Hosts and Settings.
describe("App shell", () => {
  it("has a main nav with Overview, Hosts and Settings linking to their pages", async () => {
    const { wrapper } = await mountAt("/");
    const links = wrapper.get("nav[aria-label=Main]").findAll("a");

    const names: string[] = [];
    const targets: (string | undefined)[] = [];
    for (const link of links) {
      names.push(link.text());
      targets.push(link.attributes("href"));
    }
    expect(names).toEqual(["Overview", "Hosts", "Settings"]);
    expect(targets).toEqual(["/", "/hosts", "/settings"]);
  });

  it("marks the current page's nav item", async () => {
    const { wrapper } = await mountAt("/hosts");
    const current = wrapper.get("nav[aria-label=Main] a[aria-current=page]");

    expect(current.text()).toBe("Hosts");
  });

  it("gives each page one h1 with its title", async () => {
    const { wrapper, router } = await mountAt("/");
    expect(wrapper.get("h1").text()).toBe("Overview");

    await router.push("/hosts");
    await flushPromises();
    expect(wrapper.get("h1").text()).toBe("Hosts");
  });

  it("has a page at the address that + Add host leads to", async () => {
    const { wrapper } = await mountAt("/hosts/new");

    expect(wrapper.get("h1").text()).toBe("Add host");
  });

  // m1/host-screens: no host has the ID "new", so the host's page leaves that address alone.
  it("has the page of a host at every other address under Hosts", async () => {
    const { wrapper, router } = await mountAt("/hosts/example-01");
    expect(wrapper.get("h1").text()).toBe("Host");

    await router.push("/hosts/new");
    await flushPromises();
    expect(wrapper.get("h1").text()).toBe("Add host");
  });

  it("lets keyboard users skip the nav", async () => {
    const { wrapper } = await mountAt("/");

    expect(wrapper.get("a[href='#main']").text()).toBe("Skip to content");
    expect(wrapper.find("main#main").exists()).toBe(true);
  });

  it("shows the not-found page for an unknown route, inside the shell", async () => {
    const { wrapper } = await mountAt("/no/such/page");

    expect(wrapper.get("h1").text()).toBe("Page not found");
    expect(wrapper.find("nav[aria-label=Main]").exists()).toBe(true);
    expect(wrapper.get("main a").attributes("href")).toBe("/");
  });

  const settingsSources = testSources({ fetchScreen: () => Promise.resolve(SettingsScreen) });

  it("shows the sections of a page that has them, and the one the URL names", async () => {
    const { wrapper } = await mountAt("/settings?section=developer-mode", settingsSources);
    const sections = wrapper.get("nav[aria-label=Sections]");

    expect(sections.findAll("a").map((link) => link.text())).toEqual([
      "Agent distribution",
      "Developer mode",
    ]);
    expect(sections.get("a[aria-current=page]").text()).toBe("Developer mode");
  });

  it("opens a page's first section when the URL names none", async () => {
    const { wrapper } = await mountAt("/settings", settingsSources);

    expect(wrapper.get("nav[aria-label=Sections] a[aria-current=page]").text()).toBe(
      "Agent distribution",
    );
  });
});
