import type { Client } from "openapi-fetch";
import { inject, type InjectionKey, type Ref, shallowReadonly, shallowRef } from "vue";

import type { components, paths } from "../api/openapi.gen";
import {
  answerTo,
  type AttemptFailure,
  attemptFailure,
  type AttemptWait,
  type HubAnswer,
  isAnswerLost,
  isRecord,
  readUser,
  readWait,
  unusableReason,
} from "./attempts";
import {
  type CodeEntry,
  createSecondFactorOperations,
  type SecondFactorOperations,
} from "./secondFactor";
import type { UserPresence } from "./userPresence";

/** Who is signed in, as the hub says it. */
export type SignedInUser = components["schemas"]["SignedInUser"];

/**
 * Why the sign-in page shows, where there is a reason to say: a session ended
 * while the app was open, the user signed out here, the hub was set up by
 * someone while the setup page showed, or the time for the step after the
 * password was over, or that sign-in ended in some other way.
 */
export type SignedOutCause = "ended" | "signedOut" | "alreadySetUp" | "stepTimeOver" | "stepEnded";

/** The step that signing in is at after the right password: a code is missing. */
export interface SignInStep {
  /** Who is signing in. */
  username: string;
  /** Until when there is time for it, in Unix milliseconds. */
  endsAt: number;
  /** The wait that a code would run into, if there was one as the hub answered. */
  wait?: AttemptWait;
}

/** What shows for as long as the hub hasn't said who is signed in. */
export type WaitingView = { kind: "connecting" } | { kind: "unreachable"; reason: string };

/** What the app shows by who is signed in. */
export type SessionView =
  /** At the start. A hub that can't be reached later leaves the app as it is. */
  | WaitingView
  | { kind: "needsSetup" }
  | { kind: "signedOut"; cause?: SignedOutCause }
  | { kind: "signInStep"; step: SignInStep }
  | {
      kind: "signedIn";
      user: SignedInUser;
      /** Another one for each time that someone gets in: nothing of the app outlives it. */
      entry: number;
      /** Whether another page of the app was there before, whose focus went with it. */
      replacesPage: boolean;
      /** After signing in here with a recovery code: how many the user had left then. */
      recoveryCodesLeft?: number;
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
  /**
   * Signs in. Resolves with undefined once the user is in or a step is missing,
   * which `view` then has, or with why not.
   */
  signIn(username: string, password: string): Promise<AttemptFailure | undefined>;
  /** Completes the step after the password. Resolves with undefined once the user is in, or with why not. */
  enterCode(entry: CodeEntry): Promise<AttemptFailure | undefined>;
  /**
   * Gives up the step after the password, for the hub too. Resolves with undefined, or
   * with why the step is still there, as a sentence.
   */
  startOver(): Promise<string | undefined>;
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
  /** What can be done about the second factor of the user who is signed in. */
  readonly secondFactor: SecondFactorOperations;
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
const StepPath = "/api/v1/session/step";
const UnauthorizedStatus = 401;

const WrongCredentialsText = "The username or the password is wrong.";
const LostChangeText =
  "The hub didn't say whether it changed the password, so it may have. If it refuses the current password now, the new one is in place.";

/**
 * The step in the hub's answer to a question from `askedAt`, or undefined for one that
 * can't be read. Its time counts from the question, so that it's never over later here
 * than at the hub.
 */
function readStep(data: unknown, askedAt: number): SignInStep | undefined {
  if (!isRecord(data)) return undefined;
  const { step, username, remainingSeconds, wait } = data;
  if (step !== "code" || typeof username !== "string" || typeof remainingSeconds !== "number")
    return undefined;
  return { username, endsAt: askedAt + remainingSeconds * 1000, wait: readWait(wait) };
}

/** How many recovery codes are left after a sign-in with one, or undefined after any other. */
function readCodesLeft(data: unknown): number | undefined {
  if (!isRecord(data) || data.usedCode !== "recoveryCode") return undefined;
  const { recoveryCodesLeft } = data;
  return typeof recoveryCodesLeft === "number" ? recoveryCodesLeft : undefined;
}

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
  let stepTimer: ReturnType<typeof setTimeout> | undefined;
  const stopController = new AbortController();

  function showUser(user: SignedInUser, recoveryCodesLeft?: number) {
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
      recoveryCodesLeft,
    };
  }

  /** Shows the step until its time is over. The hub needn't be asked then, nor be there. */
  function showStep(step: SignInStep) {
    view.value = { kind: "signInStep", step };
    clearTimeout(stepTimer);
    stepTimer = setTimeout(() => {
      if (view.value.kind === "signInStep")
        view.value = { kind: "signedOut", cause: "stepTimeOver" };
    }, step.endsAt - Date.now());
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
    else {
      // At once: nothing of the user's may show until the next answer.
      if (view.value.kind === "signedIn") view.value = { kind: "signedOut", cause: "ended" };
      await askForStep(changeCountBefore);
    }
  }

  /** Shows the step that signing in is at, or what comes before the password was right. */
  async function askForStep(changeCountBefore: number) {
    const askedAt = Date.now();
    const answer = await answerTo(CheckTimeoutMilliseconds, (signal) =>
      client.GET(StepPath, { signal }),
    );
    if (changeCountBefore !== changeCount) return;
    if (answer?.status !== 200 || !isRecord(answer.data)) {
      showUnreachable(answer);
      return;
    }
    const { current } = answer.data;
    const step = readStep(current, askedAt);
    const shownView = view.value;
    if (step !== undefined) showStep(step);
    else if (current !== undefined) showUnreachable(answer);
    else if (shownView.kind === "signInStep") {
      const isTimeOver = Date.now() >= shownView.step.endsAt;
      view.value = { kind: "signedOut", cause: isTimeOver ? "stepTimeOver" : "stepEnded" };
    } else if (shownView.kind !== "signedOut") await askForSetup(changeCountBefore);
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
      showUser(user, readCodesLeft(answer?.data));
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
    secondFactor: createSecondFactorOperations(client),
    async signIn(username, password) {
      const askedAt = Date.now();
      const answer = await answerTo(AttemptTimeoutMilliseconds, (signal) =>
        client.POST(SessionPath, { body: { username, password }, signal }),
      );
      const step = answer?.status === 200 ? readStep(answer.data, askedAt) : undefined;
      if (step !== undefined) {
        showChange(() => {
          showStep(step);
        });
        return undefined;
      }
      // The hub doesn't say which of the two was wrong.
      return answer?.status === 400
        ? { kind: "fields", errors: new Map([["password", WrongCredentialsText]]) }
        : enter(answer, ["username", "password"]);
    },
    async enterCode(entry) {
      const answer = await answerTo(AttemptTimeoutMilliseconds, (signal) =>
        client.POST("/api/v1/session/step/code", { body: entry, signal }),
      );
      // The code may have worked, and only the answer got lost.
      if (isAnswerLost(answer)) void check();
      return enter(answer, ["code", "recoveryCode"]);
    },
    async startOver() {
      const answer = await answerTo(CheckTimeoutMilliseconds, (signal) =>
        client.DELETE(StepPath, { signal }),
      );
      if (answer?.status === 204) {
        // Unless a code that was under way was faster, and signed the user in.
        if (view.value.kind === "signInStep") {
          showChange(() => {
            view.value = { kind: "signedOut" };
          });
        }
        return undefined;
      }
      // It may have worked, and only the answer got lost.
      void check();
      return view.value.kind === "signInStep" ? unusableReason(answer) : undefined;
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
      return isAnswerLost(answer)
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
      clearTimeout(stepTimer);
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
