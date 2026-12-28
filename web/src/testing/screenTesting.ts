import { QueryClient, VueQueryPlugin } from "@tanstack/vue-query";
import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { vi } from "vitest";
import { type Component, h, readonly, ref, type Ref } from "vue";
import { createMemoryHistory, createRouter, RouterView } from "vue-router";

import type { Topic } from "../api/live.gen";
import type { Panel, Screen } from "../api/screen.gen";
import {
  liveChannelKey,
  type LiveChannel,
  type LiveListener,
  type SubscribedListener,
  type LiveState,
} from "../live/liveChannel";
import { topicKey } from "../live/liveMessages";
import {
  PanelLoadError,
  type ScreenDataSources,
  screenDataSourcesKey,
} from "../screens/dataSources";
import type { SignedInUser } from "../session/session";
import { provideSignedInUser } from "./users";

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
    requestMachineUpdate: unexpected("update"),
    saveOperation: unexpected("answer to a save"),
    saveMachineModule: unexpected("answer to a module's change"),
    registerMachine: unexpected("registration"),
    issueMachineToken: unexpected("token"),
    createZone: unexpected("new zone"),
    deleteZone: unexpected("deletion"),
    createBackup: unexpected("backup"),
    deleteReplacedData: unexpected("deletion of the replaced data"),
    dismissRestoreNotice: unexpected("dismissal of the notice about a restore"),
    ...overrides,
  };
}

/** A live channel for tests: no socket; the test says what arrives and when. */
export interface TestLiveChannel extends LiveChannel {
  /** The keys (`topicKey`) of the topics followed now, sorted. */
  followed(): string[];
  /** Delivers an event on `topic` to its followers, as the hub would. */
  emit(topic: Topic, data: Record<string, unknown>): void;
  /** Tells `topic`'s followers the hub acknowledged its subscribe. */
  acknowledge(topic: Topic): void;
  /** Moves the channel to `state`; to "live" after "reconnecting", it tells the resubscribe listeners. */
  setState(state: LiveState): void;
}

/** Creates a test live channel, live from the start. */
export function testLiveChannel(): TestLiveChannel {
  const followers = new Map<
    string,
    Set<{ listener: LiveListener; onSubscribed?: SubscribedListener }>
  >();
  const resubscribedListeners = new Set<() => void>();
  const state = ref<LiveState>("live");
  const followedCount = ref(0);
  return {
    follow(topic, listener, onSubscribed) {
      const key = topicKey(topic);
      const listeners = followers.get(key) ?? new Set();
      followers.set(key, listeners);
      followedCount.value = followers.size;
      const follower = { listener, onSubscribed };
      listeners.add(follower);
      return () => {
        listeners.delete(follower);
        if (listeners.size === 0) followers.delete(key);
        followedCount.value = followers.size;
      };
    },
    onResubscribed(listener) {
      resubscribedListeners.add(listener);
      return () => resubscribedListeners.delete(listener);
    },
    state: readonly(state),
    followedCount: readonly(followedCount),
    followed: () => [...followers.keys()].sort(),
    emit(topic, data) {
      for (const { listener } of [...(followers.get(topicKey(topic)) ?? [])]) listener(data);
    },
    acknowledge(topic) {
      for (const { onSubscribed } of [...(followers.get(topicKey(topic)) ?? [])]) onSubscribed?.();
    },
    setState(next) {
      const wasReconnecting = state.value === "reconnecting";
      state.value = next;
      if (wasReconnecting && next === "live")
        for (const listener of [...resubscribedListeners]) listener();
    },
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
 * parameters exist), with the given data sources, a fresh TanStack Query
 * client that doesn't retry (or `queryClient`) and a test live channel (or
 * `live`), for `user` or an Admin. Any other path shows "elsewhere", so a test sees a navigation.
 * Wait with `flushPromises` for fetches.
 */
export async function mountWithScreens(
  component: Component,
  properties: Record<string, unknown>,
  sources: ScreenDataSources,
  {
    path = "/",
    routePattern = "/",
    queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
    live = testLiveChannel(),
    user,
  }: {
    path?: string;
    routePattern?: string;
    queryClient?: QueryClient;
    live?: LiveChannel;
    user?: Ref<SignedInUser>;
  } = {},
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
      provide: {
        [screenDataSourcesKey as symbol]: sources,
        [liveChannelKey as symbol]: live,
        ...provideSignedInUser(user),
      },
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
