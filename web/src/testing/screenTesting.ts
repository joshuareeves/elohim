import { QueryClient, VueQueryPlugin } from "@tanstack/vue-query";
import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { vi } from "vitest";
import { type Component, h } from "vue";
import { createMemoryHistory, createRouter, RouterView } from "vue-router";

import type { Panel, Screen } from "../api/screen.gen";
import {
  PanelLoadError,
  type ScreenDataSources,
  screenDataSourcesKey,
} from "../screens/dataSources";

/**
 * Data sources for tests: every method fails unless the test overrides it,
 * so a test states exactly what its panels get.
 */
export function testSources(overrides: Partial<ScreenDataSources> = {}): ScreenDataSources {
  const unexpected = (what: string) => () =>
    Promise.reject(new PanelLoadError(`The test gives no ${what}.`));
  return {
    fetchScreen: unexpected("screen"),
    fetchOperation: unexpected("operation data"),
    fetchMetrics: unexpected("metrics"),
    runCapability: unexpected("capability"),
    ...overrides,
  };
}

/** A promise that never settles: a fetch still in flight. */
export function never<Result>(): Promise<Result> {
  return new Promise<Result>(() => undefined);
}

/** jsdom has no ResizeObserver, which the chart sizes itself with; a fake one that never fires. */
export function stubResizeObserver(): void {
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {
        return undefined;
      }
      disconnect() {
        return undefined;
      }
    },
  );
}

/**
 * Mounts `component` at `path` (matched against `routePattern`, so route
 * parameters exist), with the given data sources and a fresh TanStack Query
 * client that doesn't retry (or `queryClient`). Any other path shows "elsewhere", so a test
 * sees a navigation. Wait with `flushPromises` for fetches.
 */
export async function mountWithScreens(
  component: Component,
  properties: Record<string, unknown>,
  sources: ScreenDataSources,
  {
    path = "/",
    routePattern = "/",
    queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  }: { path?: string; routePattern?: string; queryClient?: QueryClient } = {},
): Promise<VueWrapper> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: routePattern, component: { render: () => h(component, properties) } },
      { path: "/:other(.*)*", component: { render: () => h("p", "elsewhere") } },
    ],
  });
  await router.push(path);
  const wrapper = mount(RouterView, {
    attachTo: document.body,
    global: {
      plugins: [router, [VueQueryPlugin, { queryClient }]],
      provide: { [screenDataSourcesKey as symbol]: sources },
    },
  });
  await flushPromises();
  return wrapper;
}

/** A one-section screen holding `panels`. */
export function screenOf(...panels: Panel[]): Screen {
  const [first, ...rest] = panels;
  if (first === undefined) throw new Error("a screen needs a panel");
  return {
    id: "test",
    title: "Test screen",
    sections: [{ id: "main", title: "Main", panels: [first, ...rest] }],
  };
}
