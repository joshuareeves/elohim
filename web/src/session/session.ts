import type { Client } from "openapi-fetch";
import { inject, type InjectionKey, type Ref, shallowReadonly, shallowRef } from "vue";

import type { components, paths } from "../api/openapi.gen";
import {
  answerTo,
  type AttemptFailure,
  attemptFailure,
  type HubAnswer,
  isHashingBusy,
  readUser,
  unusableReason,
} from "./attempts";
import type { UserPresence } from "./userPresence";

/** Who is signed in, as the hub says it. */
export type SignedInUser = components["schemas"]["SignedInUser"];

/**
 * Why the sign-in page shows, where there is a reason to say: a session ended
 * while the app was open, the user signed out here, or the hub was set up by
 * someone while the setup page showed.
 */
export type SignedOutCause = "ended" | "signedOut" | "alreadySetUp";

/** What shows for as long as the hub hasn't said who is signed in. */
export type WaitingView = { kind: "connecting" } | { kind: "unreachable"; reason: string };

/** What the app shows by who is signed in. */
export type SessionView =
  /** At the start. A hub that can't be reached later leaves the app as it is. */
  | WaitingView
  | { kind: "needsSetup" }
  | { kind: "signedOut"; cause?: SignedOutCause }
  | {
      kind: "signedIn";
      user: SignedInUser;
      /** Another one for each time that someone gets in: nothing of the app outlives it. */
      entry: number;
      /** Whether another page of the app was there before, whose focus went with it. */
      replacesPage: boolean;
      /**
       * What hides the app: the browser puts the page into its memory ("stored"), or
       * brought it back and the hub has yet to say that it's still this user's.
       */
      cover?: { kind: "stored" } | WaitingView;
    };

/**
 * Who is signed in on this tab, and what can be done about it. Get it with
 * `useSession`.
 */
export interface Session {
  readonly view: Readonly<Ref<SessionView>>;
  /**
   * Asks the hub who is signed in, and shows what follows. It's the only thing
   * that decides that a session has ended. Resolves once an answer is in that
   * the hub gave after the call, or once there is none.
   */
  check(): Promise<void>;
  /** Signs in. Resolves with undefined once the user is in, or with why not. */
  signIn(username: string, password: string): Promise<AttemptFailure | undefined>;
  /** Makes the first user. Resolves with undefined once they're signed in, or with why not. */
  completeSetup(
    token: string,
    username: string,
    password: string,
  ): Promise<AttemptFailure | undefined>;
  /** Signs out. Resolves with undefined, or with why the user is still signed in, as a sentence. */
  signOut(): Promise<string | undefined>;
  /**
   * Changes the password, which also ends the user's other sessions. Resolves
   * with undefined once it's changed, or with why it isn't, or may not be.
   */
  changePassword(currentPassword: string, newPassword: string): Promise<AttemptFailure | undefined>;
}

/** The session of the tab, which its owner starts and tests also stop. */
export interface TabSession extends Session {
  /** Asks for the first time, and from then on whenever it may have changed. */
  start(): void;
  /** Stops asking. */
  stop(): void;
}

/** What the tabs of this browser tell each other: only that somebody signed in or out, never who. */
type TabChannel = Pick<BroadcastChannel, "postMessage" | "addEventListener" | "close">;

const CheckIntervalMilliseconds = 60_000;
const RetryIntervalMilliseconds = 5_000;
/** An answer to who is signed in takes no work, so a hub that takes longer isn't there. */
const CheckTimeoutMilliseconds = 10_000;
/** The hub may have other passwords to check first. */
const AttemptTimeoutMilliseconds = 30_000;

const SessionPath = "/api/v1/session";
const UnauthorizedStatus = 401;

const WrongCredentialsText = "The username or the password is wrong.";
const LostChangeText =
  "The hub didn't say whether it changed the password, so it may have. If it refuses the current password now, the new one is in place.";

/**
 * Makes the tab's session, which `client` is used with: it follows each 401 that
 * the client gets. A read that got one is sent once more if the user is still
 * signed in, as after signing in again in another tab. A write never is: its
 * caller gets the 401, and says that nothing was done.
 */
export function createSession(
  client: Client<paths>,
  presence: UserPresence,
  tabs: TabChannel = new BroadcastChannel("elohim-session"),
): TabSession {
  const view = shallowRef<SessionView>({ kind: "connecting" });
  let entryCount = 0;
  // How often somebody signed in or out, as far as this tab knows, or may have,
  // while the browser kept the page: an answer to a question from before the last
  // time says nothing any more.
  let changeCount = 0;
  let lastRequestTime = 0;
  let retryTimer: ReturnType<typeof setTimeout> | undefined;
  const stopController = new AbortController();

  function showUser(user: SignedInUser) {
    const shownView = view.value;
    if (shownView.kind === "signedIn" && shownView.user.id === user.id) {
      view.value = { ...shownView, user, cover: undefined };
      return;
    }
    entryCount += 1;
    view.value = {
      kind: "signedIn",
      user,
      entry: entryCount,
      replacesPage: shownView.kind !== "connecting",
    };
  }

  function showUnreachable(answer: HubAnswer) {
    const shownView = view.value;
    const unreachableView: WaitingView = { kind: "unreachable", reason: unusableReason(answer) };
    if (shownView.kind === "connecting" || shownView.kind === "unreachable")
      view.value = unreachableView;
    else if (shownView.kind === "signedIn" && shownView.cover !== undefined)
      view.value = { ...shownView, cover: unreachableView };
    else return;
    clearTimeout(retryTimer);
    if (!stopController.signal.aborted)
      retryTimer = setTimeout(() => void check(), RetryIntervalMilliseconds);
  }

  async function ask() {
    clearTimeout(retryTimer);
    const changeCountBefore = changeCount;
    const answer = await answerTo(CheckTimeoutMilliseconds, (signal) =>
      client.GET(SessionPath, { signal }),
    );
    if (changeCountBefore !== changeCount) return;
    const user = answer?.status === 200 ? readUser(answer.data) : undefined;
    if (user !== undefined) showUser(user);
    else if (answer?.status !== UnauthorizedStatus) showUnreachable(answer);
    else if (view.value.kind === "signedIn") view.value = { kind: "signedOut", cause: "ended" };
    else if (view.value.kind !== "signedOut") await askForSetup(changeCountBefore);
  }

  /** Decides between the setup page and the sign-in page, for a hub that nobody is signed in to. */
  async function askForSetup(changeCountBefore: number) {
    const answer = await answerTo(CheckTimeoutMilliseconds, (signal) =>
      client.GET("/api/v1/setup", { signal }),
    );
    if (changeCountBefore !== changeCount) return;
    const isNeeded = (answer?.data as { isNeeded?: unknown } | undefined)?.isNeeded;
    const wasNeeded = view.value.kind === "needsSetup";
    if (answer?.status !== 200 || typeof isNeeded !== "boolean") showUnreachable(answer);
    else if (!isNeeded)
      view.value = { kind: "signedOut", cause: wasNeeded ? "alreadySetUp" : undefined };
    else if (!wasNeeded) view.value = { kind: "needsSetup" };
  }

  // One question at a time. What asks meanwhile gets the answer to one more, since
  // the hub may have answered the first before what it is about.
  let runningCheck: Promise<void> | undefined;
  let followingCheck: Promise<void> | undefined;
  function check(): Promise<void> {
    if (runningCheck === undefined) {
      runningCheck = ask().finally(() => {
        runningCheck = undefined;
      });
      return runningCheck;
    }
    followingCheck ??= runningCheck.then(() => {
      followingCheck = undefined;
      return check();
    });
    return followingCheck;
  }

  function coverApp(cover: { kind: "stored" } | WaitingView) {
    if (view.value.kind === "signedIn") view.value = { ...view.value, cover };
  }

  /** Shows what the hub answered to a sign-in or a sign-out here, and tells the other tabs. */
  function showChange(show: () => void) {
    changeCount += 1;
    show();
    tabs.postMessage("changed");
  }

  /** Follows an answer that has a new session's user in it. */
  function enter(answer: HubAnswer, fieldNames: readonly string[]): AttemptFailure | undefined {
    const user = answer?.status === 201 ? readUser(answer.data) : undefined;
    if (user === undefined) return attemptFailure(answer, fieldNames);
    showChange(() => {
      showUser(user);
    });
    return undefined;
  }

  client.use({
    onRequest() {
      lastRequestTime = Date.now();
    },
    async onResponse({ request, response, schemaPath, options }) {
      const isTheQuestion = schemaPath === SessionPath && request.method === "GET";
      if (response.status !== UnauthorizedStatus || isTheQuestion) return undefined;
      const entry = entryCount;
      await check();
      const isSameEntry = view.value.kind === "signedIn" && entryCount === entry;
      return request.method === "GET" && isSameEntry ? options.fetch(request) : undefined;
    },
  });

  presence.onActivity(() => {
    // So that somebody at work on a page that sends nothing counts too.
    if (stopController.signal.aborted || Date.now() - lastRequestTime < CheckIntervalMilliseconds)
      return;
    lastRequestTime = Date.now();
    void check();
  });

  return {
    view: shallowReadonly(view),
    check,
    async signIn(username, password) {
      const answer = await answerTo(AttemptTimeoutMilliseconds, (signal) =>
        client.POST(SessionPath, { body: { username, password }, signal }),
      );
      // The hub doesn't say which of the two was wrong.
      return answer?.status === 400
        ? { kind: "fields", errors: new Map([["password", WrongCredentialsText]]) }
        : enter(answer, ["username", "password"]);
    },
    async completeSetup(token, username, password) {
      const answer = await answerTo(AttemptTimeoutMilliseconds, (signal) =>
        client.POST("/api/v1/setup", { body: { token, username, password }, signal }),
      );
      // Somebody else was faster, in another tab or elsewhere: the check finds out which.
      if (answer?.status === 409) await check();
      return enter(answer, ["token", "username", "password"]);
    },
    async signOut() {
      const answer = await answerTo(CheckTimeoutMilliseconds, (signal) =>
        client.DELETE(SessionPath, { signal }),
      );
      if (answer?.status === 204) {
        showChange(() => {
          view.value = { kind: "signedOut", cause: "signedOut" };
        });
        return undefined;
      }
      // It may have worked, and only the answer got lost.
      void check();
      return view.value.kind === "signedIn" ? unusableReason(answer) : undefined;
    },
    async changePassword(currentPassword, newPassword) {
      const answer = await answerTo(AttemptTimeoutMilliseconds, (signal) =>
        client.PUT("/api/v1/account/password", { body: { currentPassword, newPassword }, signal }),
      );
      if (answer?.status === 204) return undefined;
      // A 5xx can be a proxy's, for a hub whose answer got lost.
      const isLost = answer === undefined || (answer.status >= 500 && !isHashingBusy(answer));
      return isLost
        ? { kind: "text", text: LostChangeText }
        : attemptFailure(answer, ["currentPassword", "newPassword"]);
    },
    start() {
      const { signal } = stopController;
      const askIfVisible = () => {
        if (document.visibilityState === "visible") void check();
      };
      const interval = setInterval(askIfVisible, CheckIntervalMilliseconds);
      signal.addEventListener("abort", () => {
        clearInterval(interval);
      });
      document.addEventListener("visibilitychange", askIfVisible, { signal });
      // The browser may keep the page in its memory and bring it back as it was,
      // after a sign-out too. It's hidden from before that, not only as it comes
      // back, when it could show for a moment.
      window.addEventListener(
        "pagehide",
        ({ persisted }) => {
          if (!persisted) return;
          changeCount += 1;
          coverApp({ kind: "stored" });
        },
        { signal },
      );
      window.addEventListener(
        "pageshow",
        ({ persisted }) => {
          if (!persisted) return;
          // Also the answers to what was asked while the page was put away.
          changeCount += 1;
          coverApp({ kind: "connecting" });
          void check();
        },
        { signal },
      );
      tabs.addEventListener("message", () => {
        changeCount += 1;
        void check();
      });
      void check();
    },
    stop() {
      stopController.abort();
      clearTimeout(retryTimer);
      tabs.close();
    },
  };
}

/** Gives the session to every component of the app. */
export const sessionKey: InjectionKey<Session> = Symbol("session");

/** The tab's session. Call it in a component's setup. */
export function useSession(): Session {
  const session = inject(sessionKey);
  if (session === undefined) throw new Error("the app has no session");
  return session;
}
