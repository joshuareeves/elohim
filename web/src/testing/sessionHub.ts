import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { vi } from "vitest";
import { createMemoryHistory, type Router } from "vue-router";

import { createHubClient } from "../api/client";
import App from "../App.vue";
import { createAppRouter } from "../router";
import { createHubDataSources, screenDataSourcesKey } from "../screens/dataSources";
import type { ScreenDataSources } from "../screens/dataSources";
import { createSession, sessionKey, type SignedInUser, type TabSession } from "../session/session";
import type { UserPresence } from "../session/userPresence";

/** Whom the fake hub signs in, at setup too. */
export const Maple: SignedInUser = {
  id: "mapleid",
  username: "maple",
  role: "admin",
  permissions: ["read", "ownAccount", "operateMachines", "manageMachines", "manageHub"],
};
/** Somebody else, for a test in which another user takes the browser over. */
export const Birch: SignedInUser = {
  id: "birchid",
  username: "birch",
  role: "viewer",
  permissions: ["read", "ownAccount"],
};

/** A request as the fake hub got it. */
interface ReceivedRequest {
  /** The method and the path, such as "GET /api/v1/session". */
  operation: string;
  body: unknown;
  isUserPresent: boolean;
  signal: AbortSignal;
}

type Answer = Response | Promise<Response>;

/** What the browser's tabs share: the fake hub, as their one cookie has them signed in to it. */
export interface SessionHub {
  isSetUp: boolean;
  /** Whom the browser's cookie stands for now. */
  signedInUser: SignedInUser | undefined;
  requests: ReceivedRequest[];
  /** Answers in place of the hub's own, by operation. */
  answers: Map<string, () => Answer>;
  /** What the client sends its requests with. */
  send: (request: Request) => Promise<Response>;
  /** How often an operation was asked for. */
  count: (operation: string) => number;
}

/** The question who is signed in: an operation as `SessionHub` counts and answers it, by method and path. */
export const AskOperation = "GET /api/v1/session";
/** Signing in, in the form of `AskOperation`, as are those below. */
export const SignInOperation = "POST /api/v1/session";
/** Signing out. */
export const SignOutOperation = "DELETE /api/v1/session";
/** Making the first user. Not the question whether setup is needed, which is a GET. */
export const SetupOperation = "POST /api/v1/setup";
/** Changing the password of the user who is signed in. */
export const ChangePasswordOperation = "PUT /api/v1/account/password";

/** An answer with a JSON body. */
export function jsonAnswer(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status });
}

/** An error as the hub answers with it. */
export function problemAnswer(
  status: number,
  title: string,
  more: Record<string, unknown> = {},
): Response {
  return jsonAnswer(status, { type: "about:blank", title, status, ...more });
}

/** The hub's answer to an attempt that has to wait. */
export function waitAnswer(retryAfterSeconds: number, address?: string): Response {
  const type = "urn:elohim:problem:too-many-failures";
  return problemAnswer(429, "Too Many Requests", { type, retryAfterSeconds, address });
}

/** What the hub answers to a request without a session. */
export const unauthorizedAnswer = () => problemAnswer(401, "Unauthorized");

/** What a fetch does while the hub can't be reached. */
export const unreachable = () => Promise.reject(new TypeError("Failed to fetch"));

/** An answer that comes once the test gives it. */
export function heldAnswer(): {
  answer: () => Promise<Response>;
  give: (response: Response) => void;
} {
  let give: (response: Response) => void = () => undefined;
  const answer = new Promise<Response>((resolve) => {
    give = resolve;
  });
  return { answer: () => answer, give };
}

/** A fake hub that is set up, with `signedInUser` signed in. Any password but "wrong" is right. */
export function createSessionHub(signedInUser?: SignedInUser): SessionHub {
  const ownAnswer = (operation: string): Response => {
    switch (operation) {
      case AskOperation:
        return hub.signedInUser === undefined
          ? unauthorizedAnswer()
          : jsonAnswer(200, hub.signedInUser);
      case "GET /api/v1/setup":
        return jsonAnswer(200, { isNeeded: !hub.isSetUp });
      case SetupOperation:
        if (hub.isSetUp) return problemAnswer(409, "Conflict", { detail: "It's set up already." });
        hub.isSetUp = true;
        hub.signedInUser = Maple;
        return jsonAnswer(201, Maple);
      case SignInOperation:
        hub.signedInUser = Maple;
        return jsonAnswer(201, Maple);
      case SignOutOperation:
        hub.signedInUser = undefined;
        return new Response(null, { status: 204 });
      case ChangePasswordOperation:
        return new Response(null, { status: 204 });
      default:
        return problemAnswer(404, "Not Found");
    }
  };
  const hub: SessionHub = {
    isSetUp: true,
    signedInUser,
    requests: [],
    answers: new Map(),
    async send(request) {
      const operation = `${request.method} ${new URL(request.url).pathname}`;
      const text = await request.clone().text();
      hub.requests.push({
        operation,
        body: text === "" ? undefined : JSON.parse(text),
        isUserPresent: request.headers.get("Elohim-User-Present") === "true",
        signal: request.signal,
      });
      return (hub.answers.get(operation) ?? (() => ownAnswer(operation)))();
    },
    count: (operation) => {
      let count = 0;
      for (const request of hub.requests) if (request.operation === operation) count += 1;
      return count;
    },
  };
  return hub;
}

/** A user who is there from their first `act` on. */
export interface TestPresence extends UserPresence {
  /** Does something, as the user. */
  act(): void;
}

/** Makes the user of a tab, who hasn't done anything yet. */
export function testPresence(): TestPresence {
  let isUserPresent = false;
  const listeners: (() => void)[] = [];
  return {
    isPresent: () => isUserPresent,
    onActivity(listener) {
      listeners.push(listener);
    },
    act() {
      isUserPresent = true;
      for (const listener of listeners) listener();
    },
  };
}

/** Another tab of the browser, as far as this one hears of it. */
export interface TestTabs {
  channel: Pick<BroadcastChannel, "postMessage" | "addEventListener" | "close">;
  /** How often this tab told the others that somebody signed in or out. */
  announcements: () => number;
  /** Says it in another tab. */
  announce: () => void;
}

/** Makes the other tab that a session under test hears of and tells: `createSession` takes its `channel`. */
export function testTabs(): TestTabs {
  const otherTabs = new EventTarget();
  const postMessage = vi.fn();
  return {
    channel: {
      postMessage,
      addEventListener: otherTabs.addEventListener.bind(otherTabs),
      close: () => undefined,
    },
    announcements: () => postMessage.mock.calls.length,
    announce: () => {
      otherTabs.dispatchEvent(new MessageEvent("message"));
    },
  };
}

/** A tab with a session at a fake hub. */
export interface TestTab {
  session: TabSession;
  presence: TestPresence;
  tabs: TestTabs;
  /** The data sources over the same client as the session's. */
  sources: ScreenDataSources;
}

/**
 * Makes a tab's session at `hub`, for a test without the app's pages (`openApp` has
 * them). The test starts it, and stops it afterwards.
 */
export function openTab(hub: SessionHub): TestTab {
  const presence = testPresence();
  const tabs = testTabs();
  const client = createHubClient(presence, hub.send);
  const session = createSession(client, presence, tabs.channel);
  return { session, presence, tabs, sources: createHubDataSources(client) };
}

/** The app in a tab. */
export interface AppTab extends TestTab {
  wrapper: VueWrapper;
  router: Router;
  /** Ends the tab: call it after the test. */
  close: () => void;
}

/** Opens the app at `path` in a tab of its own. What it reads from the hub comes from `sources`, if they're given. */
export async function openApp(
  hub: SessionHub,
  path = "/",
  sources?: ScreenDataSources,
): Promise<AppTab> {
  const tab = openTab(hub);
  const router = createAppRouter(createMemoryHistory());
  await router.push(path);
  tab.session.start();
  const wrapper = mount(App, {
    global: {
      plugins: [router],
      provide: {
        [sessionKey as symbol]: tab.session,
        [screenDataSourcesKey as symbol]: sources ?? tab.sources,
      },
    },
    attachTo: document.body,
  });
  await flushPromises();
  const close = () => {
    wrapper.unmount();
    tab.session.stop();
  };
  return { ...tab, wrapper, router, close };
}

/** A live channel's socket, as far as `stubWebSocket` plays it. */
export interface StubbedSocket {
  isClosedByPage: boolean;
  /** Ends it, as the hub or the network does. */
  drop: () => void;
}

/** Gives the page WebSockets that never open, and returns those that it opens. */
export function stubWebSocket(): StubbedSocket[] {
  const sockets: StubbedSocket[] = [];
  vi.stubGlobal(
    "WebSocket",
    class extends EventTarget {
      static readonly CONNECTING = 0;
      static readonly OPEN = 1;
      static readonly CLOSED = 3;
      readyState = 0;
      isClosedByPage = false;
      constructor() {
        super();
        sockets.push(this);
      }
      close() {
        this.isClosedByPage = true;
      }
      drop() {
        this.dispatchEvent(new Event("close"));
      }
    },
  );
  return sockets;
}
