import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { vi } from "vitest";
import { createMemoryHistory, type Router } from "vue-router";

import { createHubClient } from "../api/client";
import type { components } from "../api/openapi.gen";
import App from "../App.vue";
import { createAppRouter } from "../router";
import { createHubDataSources, screenDataSourcesKey } from "../screens/dataSources";
import type { ScreenDataSources } from "../screens/dataSources";
import { createSession, sessionKey, type SignedInUser, type TabSession } from "../session/session";
import type { SecondFactor } from "../session/secondFactor";
import type { UserPresence } from "../session/userPresence";
import { Maple } from "./users";

/** A request as the fake hub got it. */
interface ReceivedRequest {
  /** The method and the path, such as "GET /api/v1/session". */
  operation: string;
  body: unknown;
  isUserPresent: boolean;
  signal: AbortSignal;
}

type Answer = Response | Promise<Response>;

type SignInStepAnswer = components["schemas"]["SignInStep"];
type AuthenticatorSetupAnswer = components["schemas"]["AuthenticatorSetup"];

/** What the browser's tabs share: the fake hub, as their one cookie has them signed in to it. */
export interface SessionHub {
  isSetUp: boolean;
  /** Whom the browser's cookie stands for now. */
  signedInUser: SignedInUser | undefined;
  /** Of whoever signs in. The password only leads to the code with one that is on, and to setting it up with one that is required. */
  secondFactor: SecondFactor;
  /** Whether the password of whoever signs in is a temporary one, which leads to choosing a new one. */
  hasTemporaryPassword: boolean;
  /** What the browser's cookie of an unfinished sign-in stands for now. */
  unfinishedSignIn: SignInStepAnswer | undefined;
  /** The authenticator that the browser's session is setting up. */
  authenticatorSetup: AuthenticatorSetupAnswer | undefined;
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
/** The question which step an unfinished sign-in is at. */
export const AskStepOperation = "GET /api/v1/session/step";
/** Entering the code after the password. */
export const EnterCodeOperation = "POST /api/v1/session/step/code";
/** Choosing a new password after a temporary one, while signing in. */
export const ChooseNewPasswordOperation = "POST /api/v1/session/step/password";
/** The authenticator that an unfinished sign-in is setting up, with its secret. */
export const ReadSignInSetupOperation = "GET /api/v1/session/step/setup";
/** The first code of that authenticator. */
export const ConfirmSignInSetupOperation = "POST /api/v1/session/step/setup/code";
/** Starting over, instead of completing the step. */
export const StartOverOperation = "DELETE /api/v1/session/step";
/** How the second factor of the user who is signed in stands. */
export const ReadSecondFactorOperation = "GET /api/v1/account/second-factor";
/** The authenticator that is being set up, with its secret. */
export const ReadAuthenticatorSetupOperation = "GET /api/v1/account/second-factor/setup";
/** Turning the second factor on, up to the setup. */
export const TurnOnOperation = "POST /api/v1/account/second-factor/turn-on";
/** Replacing the authenticator, up to the setup. */
export const ReplaceOperation = "POST /api/v1/account/second-factor/replace";
/** Giving up the setup of an authenticator. */
export const CancelSetupOperation = "DELETE /api/v1/account/second-factor/setup";
/** The first code of a new authenticator. */
export const ConfirmOperation = "POST /api/v1/account/second-factor/setup/code";
/** Making new recovery codes. */
export const RenewOperation = "POST /api/v1/account/second-factor/recovery-codes";
/** Turning the second factor off. */
export const TurnOffOperation = "POST /api/v1/account/second-factor/turn-off";

/** The one code, of either kind, that `createSessionHub`'s hub refuses. */
export const WrongCode = "000000";
/** What the hub says of a wrong code from the app. */
export const WrongCodeText =
  "This code is wrong or was used already. Check that the clocks of your phone and of the hub are right.";
/** The one new password that `createSessionHub`'s hub refuses. */
export const TemporaryPassword = "a temporary password";
/** What the hub says of it. */
export const SameAsTemporaryText = "Must be different from the temporary password.";
/** What the hub says of a wrong recovery code. */
export const WrongRecoveryCodeText = "This recovery code is wrong or was used already.";

/** The ten recovery codes that the fake hub gives out: one letter each, so that nobody takes them for real ones. */
export function testRecoveryCodes(): string[] {
  const codes: string[] = [];
  for (const letter of "ABCDEFGHIJ") {
    const group = letter.repeat(4);
    codes.push(`${group}-${group}-${group}-${group}`);
  }
  return codes;
}

/** An authenticator that is being set up, with a key that is no secret and a QR code that is only a pattern. */
export function testAuthenticatorSetup(): AuthenticatorSetupAnswer {
  const rows: string[] = [];
  for (let row = 0; row < 21; row += 1)
    rows.push(row % 2 === 0 ? "101".repeat(7) : "010".repeat(7));
  return {
    key: "ABCDEFGH".repeat(4),
    qrCode: rows,
    accountName: "maple",
    remainingSeconds: 1800,
  };
}

/** The step after the password, at its start. */
export function testSignInStep(more: Partial<SignInStepAnswer> = {}): SignInStepAnswer {
  return { step: "code", username: Maple.username, remainingSeconds: 300, ...more };
}

/** The step after a temporary password, at its start. */
export function testNewPasswordStep(more: Partial<SignInStepAnswer> = {}): SignInStepAnswer {
  return testSignInStep({
    step: "newPassword",
    remainingSeconds: 1800,
    passwordKind: "temporary",
    ...more,
  });
}

/** The step that sets the second factor up, at its start. */
export function testSetupStep(more: Partial<SignInStepAnswer> = {}): SignInStepAnswer {
  return testSignInStep({ step: "setup", remainingSeconds: 1800, ...more });
}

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
export function waitAnswer(
  retryAfterSeconds: number,
  address?: string,
  isForCodes?: boolean,
): Response {
  const type = "urn:elohim:problem:too-many-failures";
  return problemAnswer(429, "Too Many Requests", { type, retryAfterSeconds, address, isForCodes });
}

/** The hub's answer to a body with one wrong field. */
export function fieldAnswer(pointer: string, detail: string): Response {
  return problemAnswer(400, "Bad Request", { errors: [{ pointer, detail }] });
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

/** The refusal of `WrongCode`, or undefined for any other code. */
function codeRefusal(entry: unknown): Response | undefined {
  const { code, recoveryCode } = entry as { code?: string; recoveryCode?: string };
  if (code === WrongCode) return fieldAnswer("/code", WrongCodeText);
  return recoveryCode === WrongCode
    ? fieldAnswer("/recoveryCode", WrongRecoveryCodeText)
    : undefined;
}

/**
 * A fake hub that is set up, with `signedInUser` signed in and no second factor. Any
 * password is right, and any code but `WrongCode`. A new password may be any but
 * `TemporaryPassword`.
 */
export function createSessionHub(signedInUser?: SignedInUser): SessionHub {
  const doneAnswer = () => new Response(null, { status: 204 });
  /** Uses up what the entry has, if it's right. */
  const useCode = (entry: unknown, answer: () => Response): Response => {
    const refusal = codeRefusal(entry);
    if (refusal !== undefined) return refusal;
    if ("recoveryCode" in (entry as object)) hub.secondFactor.recoveryCodesLeft -= 1;
    return answer();
  };
  /** For an operation of a step that the sign-in isn't at, if there is one at all. */
  const otherStepAnswer = () =>
    hub.unfinishedSignIn === undefined
      ? unauthorizedAnswer()
      : problemAnswer(409, "Conflict", { detail: "Signing in is at another step." });
  /** The code that the unfinished sign-in was given at an earlier step. */
  let givenCode: { usedCode?: "authenticator" | "recoveryCode" } = {};
  const signInAnswer = () => {
    hub.unfinishedSignIn = undefined;
    hub.signedInUser = Maple;
    const { recoveryCodesLeft } = hub.secondFactor;
    return jsonAnswer(201, { ...Maple, ...givenCode, recoveryCodesLeft });
  };
  const stepAnswer = (step: SignInStepAnswer) => {
    hub.unfinishedSignIn = step;
    return jsonAnswer(200, step);
  };
  const ownAnswer = (operation: string, body: unknown): Response => {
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
        hub.secondFactor.isRequired = true;
        hub.unfinishedSignIn = testSetupStep();
        return jsonAnswer(200, hub.unfinishedSignIn);
      case SignInOperation:
        givenCode = {};
        if (hub.secondFactor.isOn) {
          const passwordKind = hub.hasTemporaryPassword ? "temporary" : undefined;
          return stepAnswer(testSignInStep({ passwordKind }));
        }
        if (hub.hasTemporaryPassword) return stepAnswer(testNewPasswordStep());
        if (hub.secondFactor.isRequired) return stepAnswer(testSetupStep());
        hub.signedInUser = Maple;
        return jsonAnswer(201, Maple);
      case AskStepOperation:
        return jsonAnswer(200, { current: hub.unfinishedSignIn });
      case EnterCodeOperation:
        if (hub.unfinishedSignIn?.step !== "code") return otherStepAnswer();
        return useCode(body, () => {
          givenCode = { usedCode: "code" in (body as object) ? "authenticator" : "recoveryCode" };
          return hub.hasTemporaryPassword ? stepAnswer(testNewPasswordStep()) : signInAnswer();
        });
      case ChooseNewPasswordOperation: {
        if (hub.unfinishedSignIn?.step !== "newPassword") return otherStepAnswer();
        const { newPassword } = body as { newPassword: string };
        if (newPassword === TemporaryPassword)
          return fieldAnswer("/newPassword", SameAsTemporaryText);
        hub.hasTemporaryPassword = false;
        return hub.secondFactor.isRequired && !hub.secondFactor.isOn
          ? stepAnswer(testSetupStep({ passwordKind: "new" }))
          : signInAnswer();
      }
      case ReadSignInSetupOperation:
        return hub.unfinishedSignIn?.step === "setup"
          ? jsonAnswer(200, testAuthenticatorSetup())
          : otherStepAnswer();
      case ConfirmSignInSetupOperation:
        if (hub.unfinishedSignIn?.step !== "setup") return otherStepAnswer();
        return useCode(body, () => {
          hub.unfinishedSignIn = undefined;
          hub.signedInUser = Maple;
          hub.secondFactor = { isOn: true, isRequired: true, recoveryCodesLeft: 10 };
          return jsonAnswer(201, { ...Maple, recoveryCodes: testRecoveryCodes() });
        });
      case StartOverOperation:
        if (hub.unfinishedSignIn === undefined) return unauthorizedAnswer();
        hub.unfinishedSignIn = undefined;
        return doneAnswer();
      case ReadSecondFactorOperation:
        return jsonAnswer(200, hub.secondFactor);
      case ReadAuthenticatorSetupOperation:
        return jsonAnswer(200, { current: hub.authenticatorSetup });
      case TurnOnOperation:
        hub.authenticatorSetup = testAuthenticatorSetup();
        return doneAnswer();
      case ReplaceOperation:
        return useCode(body, () => {
          hub.authenticatorSetup = testAuthenticatorSetup();
          return doneAnswer();
        });
      case CancelSetupOperation:
        hub.authenticatorSetup = undefined;
        return doneAnswer();
      case ConfirmOperation:
        return useCode(body, () => {
          const recoveryCodes = hub.secondFactor.isOn ? [] : testRecoveryCodes();
          hub.authenticatorSetup = undefined;
          if (!hub.secondFactor.isOn)
            hub.secondFactor = { ...hub.secondFactor, isOn: true, recoveryCodesLeft: 10 };
          return jsonAnswer(200, { recoveryCodes });
        });
      case RenewOperation:
        return useCode(body, () => {
          hub.secondFactor.recoveryCodesLeft = 10;
          return jsonAnswer(200, { recoveryCodes: testRecoveryCodes() });
        });
      case TurnOffOperation:
        return useCode(body, () => {
          hub.secondFactor = { ...hub.secondFactor, isOn: false, recoveryCodesLeft: 0 };
          return doneAnswer();
        });
      case SignOutOperation:
        hub.signedInUser = undefined;
        return doneAnswer();
      case ChangePasswordOperation:
        return doneAnswer();
      default:
        return problemAnswer(404, "Not Found");
    }
  };
  const hub: SessionHub = {
    isSetUp: true,
    signedInUser,
    secondFactor: { isOn: false, isRequired: false, recoveryCodesLeft: 0 },
    hasTemporaryPassword: false,
    unfinishedSignIn: undefined,
    authenticatorSetup: undefined,
    requests: [],
    answers: new Map(),
    async send(request) {
      const operation = `${request.method} ${new URL(request.url).pathname}`;
      const text = await request.clone().text();
      const body: unknown = text === "" ? undefined : JSON.parse(text);
      hub.requests.push({
        operation,
        body,
        isUserPresent: request.headers.get("Elohim-User-Present") === "true",
        signal: request.signal,
      });
      return (hub.answers.get(operation) ?? (() => ownAnswer(operation, body)))();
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
