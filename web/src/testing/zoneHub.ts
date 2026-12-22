import { QueryClient, VueQueryPlugin } from "@tanstack/vue-query";
import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { h, type Ref } from "vue";
import { createMemoryHistory, createRouter, type Router, RouterView } from "vue-router";

import type { components } from "../api/openapi.gen";
import type { Screen } from "../api/screen.gen";
import { liveChannelKey } from "../live/liveChannel";
import NewZonePage from "../pages/NewZonePage.vue";
import SettingsPage from "../pages/SettingsPage.vue";
import ZonePage from "../pages/ZonePage.vue";
import {
  ConflictError,
  NotFoundError,
  type OperationRequest,
  screenDataSourcesKey,
  type ScreenDataSources,
  type ZoneCreation,
} from "../screens/dataSources";
import type { SignedInUser } from "../session/session";
import { testLiveChannel, type TestLiveChannel, testSources } from "./screenTesting";
import { SettingsScreen } from "./settingsScreen";
import { provideSignedInUser } from "./users";
// The screen as the hub serves it: what it binds to and follows is part of what's tested.
import declaration from "../../../internal/hub/screens/core/zone.json";

type Zone = components["schemas"]["Zone"];

/** The zone's page as the hub embeds and validates it. */
export const ZoneScreen = declaration as unknown as Screen;

/** The ID that the fake hub gives the next zone it makes. */
export const NewZoneId = "newzoneaaaaaaaaaaaaaaaaaaa";

/** A fake hub of zones: a test changes its fields to change what it answers from then on, and reads what was asked. */
export interface ZoneHub {
  zones: Zone[];
  creations: ZoneCreation[];
  deletions: string[];
  changes: Record<string, unknown>[];
  /** How often each operation was read. */
  reads: Map<string, number>;
  /** What the next write fails with, if it fails. */
  failure?: Error;
  /** While set, writes are answered only once it settles. */
  hold?: Promise<void>;
  /** While set, the zones are read only once it settles. */
  listHold?: Promise<void>;
}

/** A fake hub with `zones`. */
export function createZoneHub(zones: Zone[] = []): ZoneHub {
  return { zones: [...zones], creations: [], deletions: [], changes: [], reads: new Map() };
}

/** Holds the hub's answers to writes until the function it gives is called. */
export function holdWrites(hub: ZoneHub): () => void {
  let release = () => {};
  hub.hold = new Promise<void>((resolve) => {
    release = resolve;
  });
  return () => {
    release();
  };
}

function zoneOf(hub: ZoneHub, zoneId: string | undefined): Zone {
  for (const zone of hub.zones) if (zone.id === zoneId) return zone;
  throw new NotFoundError("The hub answered 404 Not Found: No zone has this ID.");
}

async function write<Result>(hub: ZoneHub, act: () => Result): Promise<Result> {
  await hub.hold;
  const { failure } = hub;
  if (failure !== undefined) {
    hub.failure = undefined;
    throw failure;
  }
  return act();
}

function isTaken(hub: ZoneHub, name: string, exceptId?: string): boolean {
  for (const zone of hub.zones)
    if (zone.id !== exceptId && zone.name.toLowerCase() === name.toLowerCase()) return true;
  return false;
}

/** The fake hub's data sources: the Settings and zone screens, and what it has of zones. */
export function zoneSources(hub: ZoneHub): ScreenDataSources {
  return testSources({
    fetchScreen: (id) => Promise.resolve(id === "zone" ? ZoneScreen : SettingsScreen),
    fetchOperation: async ({ operation, parameters }: OperationRequest) => {
      hub.reads.set(operation, (hub.reads.get(operation) ?? 0) + 1);
      if (operation === "listZones") {
        await hub.listHold;
        return { zones: structuredClone(hub.zones) };
      }
      if (operation === "getZone") return structuredClone(zoneOf(hub, parameters.id));
      throw new Error(`The zone pages asked for ${operation}.`);
    },
    saveOperation: ({ parameters }, changes) =>
      write(hub, () => {
        hub.changes.push(changes);
        const zone = zoneOf(hub, parameters.id);
        if (typeof changes.name === "string" && isTaken(hub, changes.name, zone.id))
          throw new ConflictError("The hub answered 409 Conflict.");
        Object.assign(zone, changes);
        return structuredClone(zone);
      }),
    createZone: (creation) =>
      write(hub, () => {
        hub.creations.push(creation);
        if (isTaken(hub, creation.name)) throw new ConflictError("The hub answered 409 Conflict.");
        hub.zones.push({ id: NewZoneId, machineCount: 0, ...creation });
        return NewZoneId;
      }),
    deleteZone: (zoneId) =>
      write(hub, () => {
        hub.deletions.push(zoneId);
        const zone = zoneOf(hub, zoneId);
        hub.zones = hub.zones.filter((kept) => kept !== zone);
      }),
  });
}

/** The pages of zones, mounted at `path`: Hosts is a stand-in, and anything else is "elsewhere". For `user`, or an Admin. */
export async function mountZonePages(
  path: string,
  hub: ZoneHub,
  live: TestLiveChannel = testLiveChannel(),
  user?: Ref<SignedInUser>,
): Promise<{ wrapper: VueWrapper; router: Router; queryClient: QueryClient }> {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: "/settings", component: SettingsPage },
      { path: "/settings/zones/new", component: NewZonePage },
      { path: "/settings/zones/:zoneId", component: ZonePage },
      { path: "/hosts", component: { render: () => h("h1", "Hosts") } },
      { path: "/:other(.*)*", component: { render: () => h("p", "elsewhere") } },
    ],
  });
  await router.push(path);
  const wrapper = mount(RouterView, {
    attachTo: document.body,
    global: {
      plugins: [router, [VueQueryPlugin, { queryClient }]],
      provide: {
        [screenDataSourcesKey as symbol]: zoneSources(hub),
        [liveChannelKey as symbol]: live,
        ...provideSignedInUser(user),
      },
    },
  });
  await flushPromises();
  return { wrapper, router, queryClient };
}
