import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { QueryClient, VueQueryPlugin } from "@tanstack/vue-query";
import { h, type Ref } from "vue";
import { createMemoryHistory, createRouter, type Router, RouterView } from "vue-router";

import type { components } from "../api/openapi.gen";
import { exampleMachine } from "../fixtures/exampleMachines";
import { liveChannelKey } from "../live/liveChannel";
import AddHostPage from "../pages/AddHostPage.vue";
import HostPage from "../pages/HostPage.vue";
import {
  type BundleProblem,
  checkedIssuedBundle,
  type IssuedBundle,
  type MachineRegistration,
  NotFoundError,
  type Platform,
  type ScreenDataSources,
  screenDataSourcesKey,
} from "../screens/dataSources";
import type { SignedInUser } from "../session/session";
import { FixtureThresholds, hostSources, VerifiedRelease } from "./hostScreen";
import { never, testLiveChannel, type TestLiveChannel } from "./screenTesting";
import { provideSignedInUser } from "./users";

type Machine = components["schemas"]["Machine"];

/** The ID that the fake hub gives the host it registers. */
export const NewMachineId = "abcdefghijklmnopqrstuvwxyz";

/** What every token of the fake hub is: made up, in the token's format, so a test can look for it. */
export const FakeToken = "c0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ffeeabcd";
/**
 * The fake hub's certificate pin, made up in the pin's format. It comes beside
 * every token and in every bundle, so a test can check that the page keeps it
 * nowhere but in the bundle it shows.
 */
export const FakePin = "sha256:abababababababababababababababababababababababababababababababab";

const TokenLifetimeMilliseconds = 15 * 60_000;

/** The bundle that the fake hub makes, which holds the token, the pin and the port. */
export function fakeBundle(platform: Platform, port: number): string {
  return `# ${platform}\nELOHIM_AGENT_TOKEN=${FakeToken}\nELOHIM_HUB_PIN=${FakePin}\nELOHIM_AGENT_PORT=${String(port)}\n`;
}

const Waiting = {
  code: "waitingForAgent",
  severity: "informational",
  reason: "The hub waits for an agent to enroll with the token.",
} as const;

/** A hub for the tests of Add host and new tokens: one host at most, made up. */
export interface EnrollmentHub {
  machine?: Machine;
  registrations: MachineRegistration[];
  tokenRequests: { machineId: string; platform: Platform }[];
  /** Why the next bundle can't be made, if it can't. */
  bundleProblem?: BundleProblem;
  /** What the next registration or token request fails with, if it fails. */
  failure?: Error;
  /** While set, registrations and token requests are answered only once it settles. */
  hold?: Promise<void>;
  /** The API's zones, which the zone field offers. */
  zones: unknown[];
}

/**
 * A fake hub with no host yet, for `enrollmentSources`: a test changes its
 * fields to change what the hub answers from then on, and reads what was asked.
 */
export function createEnrollmentHub(): EnrollmentHub {
  return { registrations: [], tokenRequests: [], zones: [] };
}

/** Holds the hub's answers to registrations and new tokens until the function it gives is called. */
export function holdAnswers(hub: EnrollmentHub): () => void {
  let release = () => {};
  hub.hold = new Promise<void>((resolve) => {
    release = resolve;
  });
  return () => {
    release();
  };
}

/** A machine that waits for its agent, as the hub has it at registration. */
export function waitingMachine(changes: Partial<Machine> = {}): Machine {
  return exampleMachine({
    id: NewMachineId,
    state: "awaitingEnrollment",
    health: "informational",
    healthCause: Waiting,
    conditions: [Waiting],
    tokenExpiresAt: Date.now() + TokenLifetimeMilliseconds,
    tokenState: "usable",
    meters: {},
    uptimeSeconds: undefined,
    agent: undefined,
    lastSeenAt: undefined,
    clockOffsetMilliseconds: undefined,
    totalMemoryBytes: undefined,
    ...changes,
  });
}

/** The hub's answer with a new token, as the page reads it: through `checkedIssuedBundle`. */
function credentials(hub: EnrollmentHub, machine: Machine, platform: Platform): IssuedBundle {
  return checkedIssuedBundle({
    machineId: machine.id,
    pin: FakePin,
    token: FakeToken,
    tokenExpiresAt: machine.tokenExpiresAt,
    ...(hub.bundleProblem === undefined
      ? { bundle: fakeBundle(platform, machine.port) }
      : { bundleProblem: hub.bundleProblem }),
  });
}

/** The fake hub's data sources: the host screen, and what it has of the machine. */
export function enrollmentSources(hub: EnrollmentHub): ScreenDataSources {
  return hostSources({
    fetchOperation: ({ operation }) => {
      if (operation === "listMachines")
        return Promise.resolve({ machines: [], nextChipColor: "violet" });
      if (operation === "getMeterThresholds") return Promise.resolve(FixtureThresholds);
      if (operation === "getRelease") return Promise.resolve(VerifiedRelease);
      if (operation === "listZones") return Promise.resolve({ zones: hub.zones });
      return hub.machine === undefined
        ? Promise.reject(new NotFoundError("The hub answered 404 Not Found."))
        : Promise.resolve(hub.machine);
    },
    fetchMetrics: never,
    saveOperation: (_, changes) => {
      if (hub.machine === undefined) return Promise.reject(new Error("no machine to change"));
      hub.machine = { ...hub.machine, ...changes };
      return Promise.resolve(hub.machine);
    },
    registerMachine: async (registration) => {
      hub.registrations.push(registration);
      await hub.hold;
      if (hub.failure !== undefined) throw hub.failure;
      hub.machine = waitingMachine({
        displayName: registration.displayName,
        address: registration.address,
        port: registration.port,
        platform: registration.platform,
        chipColor: registration.chipColor ?? "violet",
      });
      return credentials(hub, hub.machine, registration.platform);
    },
    issueMachineToken: async (machineId, platform) => {
      hub.tokenRequests.push({ machineId, platform });
      await hub.hold;
      if (hub.failure !== undefined) throw hub.failure;
      if (hub.machine === undefined) throw new Error("no machine");
      const isUp = hub.machine.state === "up";
      hub.machine = {
        ...hub.machine,
        platform,
        tokenExpiresAt: Date.now() + TokenLifetimeMilliseconds,
        tokenState: "usable",
        ...(isUp
          ? {}
          : {
              state: "awaitingEnrollment",
              health: "informational",
              healthCause: Waiting,
              conditions: [Waiting],
            }),
      };
      return credentials(hub, hub.machine, platform);
    },
  });
}

/** The app's pages of hosts, mounted at `path`: Hosts is a stand-in, and anything else is "elsewhere". For `user`, or an Admin. */
export async function mountHostPages(
  path: string,
  sources: ScreenDataSources,
  live: TestLiveChannel = testLiveChannel(),
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  user?: Ref<SignedInUser>,
): Promise<{ wrapper: VueWrapper; router: Router; queryClient: QueryClient }> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: "/hosts", component: { render: () => h("h1", "Hosts") } },
      { path: "/hosts/new", component: AddHostPage },
      { path: "/hosts/:machineId", component: HostPage },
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
  return { wrapper, router, queryClient };
}
