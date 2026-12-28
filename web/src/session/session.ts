import type { Client } from "openapi-fetch";
import { inject, type InjectionKey, type Ref, shallowReadonly, shallowRef } from "vue";

import type { components, paths } from "../api/openapi.gen";
import { detailOf } from "../screens/dataSources";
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
  type AuthenticatorSetup,
  type CodeEntry,
  createSecondFactorOperations,
  isTextList,
  type ReadAnswer,
  readAuthenticatorSetup,
  type SecondFactorOperations,
} from "./secondFactor";
import type { UserPresence } from "./userPresence";

/** Who is signed in, as the hub says it. */
export type SignedInUser = components["schemas"]["SignedInUser"];

/**
 * Why the sign-in page shows, where there is a reason to say: a session ended
 * while the app was open, the user signed out here, the hub was set up by
 * someone while the setup page showed, or the time for a step after the password
 * was over, or that sign-in ended in some other way, for which the lost answer to
 * a first code or to a new password may be the reason.
 */
export type SignedOutCause =
  | "ended"
  | "signedOut"
  | "alreadySetUp"
  | "codeTimeOver"
  | "codeTimeOverWithTemporaryPassword"
  | "newPasswordTimeOver"
  | "setupTimeOver"
  | "setupTimeOverWithNewPassword"
  | "stepEnded"
  | "firstCodeAnswerLost"
  | "newPasswordAnswerLost";

/** The step that signing in is at after the right password. */
export interface SignInStep {
  /**
   * What is missing: a code, a password in place of the temporary one, or setting up the
   * second factor that the user's role needs.
   */
  name: "code" | "newPassword" | "setup";
  /** Who is signing in. */
  username: string;
  /** Until when there is time for it, in Unix milliseconds. */
  endsAt: number;
  /** Which password works now, unless it's the one that the user had before. */
  passwordKind?: "temporary" | "new";
  /** The wait that a code would run into, a first one too, if there was one as the hub answered. */
  wait?: AttemptWait;
}

/** What the hub was restored to, as long as that is to be said to whoever signs in. */
export interface RestoredData {
  /** The time that the data is from, in Unix milliseconds. */
  dataFrom: number;
  /** Whether it was the data from before an earlier restore, and no backup. */
  isReplacedData: boolean;
}

/**
 * What came of asking the hub to restore something. "unanswered" says that the answer got
 * lost, so that the restore may have begun.
 */
export type RestoreOutcome =
  { kind: "started" } | { kind: "unanswered"; text: string } | AttemptFailure;

/** What shows for as long as the hub hasn't said who is signed in. */
export type WaitingView = { kind: "connecting" } | { kind: "unreachable"; reason: string };

/** What the app shows by who is signed in. */
export type SessionView =
  /** At the start. A hub that can't be reached later leaves the app as it is. */
  | WaitingView
  | { kind: "needsSetup" }
  | { kind: "signedOut"; cause?: SignedOutCause; restoredData?: RestoredData }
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
       * After setting the second factor up while signing in here: the only copy of the
       * recovery codes, which show in place of the app until `dropRecoveryCodes`.
       */
      recoveryCodes?: readonly string[];
      /** Whether the answer that had the recovery codes got lost. */
      hasLostRecoveryCodes: boolean;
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
  /**
   * Completes the step "code". Resolves with undefined once the user is in or another step
   * is missing, which `view` then has, or with why not.
   */
  enterCode(entry: CodeEntry): Promise<AttemptFailure | undefined>;
  /**
   * Completes the step "newPassword". Resolves with undefined once the user is in, another
   * step is missing, or the sign-in has ended, as `view` then says, or with why the step is
   * still there.
   */
  chooseNewPassword(newPassword: string): Promise<AttemptFailure | undefined>;
  /**
   * The authenticator of the step "setup". Read it as the step comes and with each new
   * `step` in `view`, since another tab may have begun another sign-in, with another secret.
   */
  readSignInSetup(): Promise<ReadAnswer<AuthenticatorSetup>>;
  /**
   * Completes the step "setup" with the first code of the new authenticator. Resolves
   * with undefined once the user is in, with the recovery codes in `view`, or with why not.
   */
  confirmSignInSetup(code: string): Promise<AttemptFailure | undefined>;
  /** Forgets the recovery codes in `view`, for good, and shows the app. */
  dropRecoveryCodes(): void;
  /**
   * Gives up the step after the password, for the hub too. Resolves with undefined, or
   * with why the step is still there, as a sentence.
   */
  startOver(): Promise<string | undefined>;
  /**
   * Makes the first user. Resolves with undefined once a step is missing, which `view`
   * then has, or with why not.
   */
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
  /**
   * Has the hub begin to restore the data called `dataName`, with a code from the
   * authenticator app. It goes on after this resolves: `getBackups` tells how, until the hub
   * restarts, which ends every session. The code is used up once the restore has begun.
   */
  startRestore(dataName: string, code: string): Promise<RestoreOutcome>;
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
const SignInSetupPath = "/api/v1/session/step/setup";
const UnauthorizedStatus = 401;
/** The hub has no data with that name any more, or won't restore it now. */
const RestoreRefusalStatuses = new Set([404, 409]);

const WrongCredentialsText = "The username or the password is wrong.";
const LostChangeText =
  "The hub didn't say whether it changed the password, so it may have. If it refuses the current password now, the new one is in place.";
const UnsavedText = "The hub hasn't saved the new password. Try again.";
const LostFirstCodeText =
  "The hub's answer got lost, so your second factor may be on. If it is, make new recovery codes on your account page once you're signed in: the first ones can't be shown again.";

const LostRestoreText = "The hub's answer got lost, so the restore may have begun.";

/** What to say for as long as nobody knows whether the hub saved the new password. */
export const LostNewPasswordText =
  "The hub didn't say whether it saved the new password. If the temporary one is refused now, the new one is in place.";

/** The cause to say when the time for the step is over, by the password to sign in with then. */
function timeOverCause({ name, passwordKind }: SignInStep): SignedOutCause {
  switch (name) {
    case "code":
      return passwordKind === "temporary" ? "codeTimeOverWithTemporaryPassword" : "codeTimeOver";
    case "newPassword":
      return "newPasswordTimeOver";
    case "setup":
      return passwordKind === "new" ? "setupTimeOverWithNewPassword" : "setupTimeOver";
  }
}

/**
 * The step in the hub's answer to a question from `askedAt`, or undefined for one that
 * can't be read. Its time counts from the question, so that it's never over later here
 * than at the hub.
 */
function readStep(data: unknown, askedAt: number): SignInStep | undefined {
  if (!isRecord(data)) return undefined;
  const { step: name, username, remainingSeconds, passwordKind, wait } = data;
  if (
    (name !== "code" && name !== "newPassword" && name !== "setup") ||
    typeof username !== "string" ||
    typeof remainingSeconds !== "number"
  )
    return undefined;
  return {
    name,
    username,
    endsAt: askedAt + remainingSeconds * 1000,
    passwordKind: passwordKind === "temporary" || passwordKind === "new" ? passwordKind : undefined,
    wait: readWait(wait),
  };
}

/** How many recovery codes are left after a sign-in with one, or undefined after any other. */
function readCodesLeft(data: unknown): number | undefined {
  if (!isRecord(data) || data.usedCode !== "recoveryCode") return undefined;
  const { recoveryCodesLeft } = data;
  return typeof recoveryCodesLeft === "number" ? recoveryCodesLeft : undefined;
}

/** What the hub was restored to, in its answer about the step, or undefined if there's nothing to say. */
function readRestoredData(data: unknown): RestoredData | undefined {
  if (!isRecord(data) || typeof data.dataFrom !== "string") return undefined;
  const dataFrom = Date.parse(data.dataFrom);
  return Number.isNaN(dataFrom)
    ? undefined
    : { dataFrom, isReplacedData: data.isReplacedData === true };
}

/** The recovery codes in the answer to a first code, or undefined in any other. */
function readRecoveryCodes(data: unknown): string[] | undefined {
  return isRecord(data) && isTextList(data.recoveryCodes) ? data.recoveryCodes : undefined;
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
  // What the hub's answer got lost to, if it did: a first code, so that the second factor
  // may be on without its recovery codes having shown, or a new password, which may be in
  // place. Until this sign-in has ended, or gone on.
  let lostAnswer: "firstCode" | "newPassword" | undefined;
  // As the hub said it last. It only says so while nobody is signed in here.
  let restoredData: RestoredData | undefined;
  let lastRequestTime = 0;
  let retryTimer: ReturnType<typeof setTimeout> | undefined;
  let stepTimer: ReturnType<typeof setTimeout> | undefined;
  const stopController = new AbortController();

  /** Shows the app to the user. `signInAnswer` is what a sign-in here was answered with. */
  function showUser(user: SignedInUser, signInAnswer?: unknown) {
    const shownView = view.value;
    const recoveryCodes = readRecoveryCodes(signInAnswer);
    if (shownView.kind === "signedIn" && shownView.user.id === user.id) {
      view.value = { ...shownView, user, cover: undefined };
      // A check that was faster than the answer to the first code may have shown the app.
      if (recoveryCodes !== undefined)
        view.value = { ...view.value, recoveryCodes, hasLostRecoveryCodes: false };
      return;
    }
    entryCount += 1;
    view.value = {
      kind: "signedIn",
      user,
      entry: entryCount,
      replacesPage: shownView.kind !== "connecting",
      recoveryCodesLeft: readCodesLeft(signInAnswer),
      recoveryCodes,
      hasLostRecoveryCodes: lostAnswer === "firstCode",
    };
    lostAnswer = undefined;
  }

  function showSignedOut(cause?: SignedOutCause) {
    view.value = { kind: "signedOut", cause, restoredData };
  }

  /** Goes back to the password from a step that isn't there any more. */
  function showStepEnded(step: SignInStep, isTimeOver: boolean) {
    let cause = isTimeOver ? timeOverCause(step) : "stepEnded";
    if (lostAnswer === "firstCode") cause = "firstCodeAnswerLost";
    else if (lostAnswer === "newPassword") cause = "newPasswordAnswerLost";
    showSignedOut(cause);
    lostAnswer = undefined;
  }

  /** Shows the step until its time is over. The hub needn't be asked then, nor be there. */
  function showStep(step: SignInStep) {
    // The hub saved it, if signing in is past it.
    if (lostAnswer === "newPassword" && step.name !== "newPassword") lostAnswer = undefined;
    view.value = { kind: "signInStep", step };
    clearTimeout(stepTimer);
    stepTimer = setTimeout(() => {
      // Without a look at the clock, which can be a moment behind the timer.
      if (view.value.kind === "signInStep") showStepEnded(view.value.step, true);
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
      if (view.value.kind === "signedIn") showSignedOut("ended");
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
    const { current, restored } = answer.data;
    restoredData = readRestoredData(restored);
    const step = readStep(current, askedAt);
    const shownView = view.value;
    if (step !== undefined) showStep(step);
    else if (current !== undefined) showUnreachable(answer);
    else if (shownView.kind === "signInStep")
      showStepEnded(shownView.step, Date.now() >= shownView.step.endsAt);
    else if (shownView.kind === "signedOut") showSignedOut(shownView.cause);
    else await askForSetup(changeCountBefore);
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
    else if (!isNeeded) showSignedOut(wasNeeded ? "alreadySetUp" : undefined);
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
    lostAnswer = undefined;
    show();
    tabs.postMessage("changed");
  }

  /** Follows an answer that has a new session's user in it. */
  function enter(answer: HubAnswer, fieldNames: readonly string[]): AttemptFailure | undefined {
    const user = answer?.status === 201 ? readUser(answer.data) : undefined;
    if (user === undefined) return attemptFailure(answer, fieldNames);
    showChange(() => {
      showUser(user, answer?.data);
    });
    return undefined;
  }

  /** Follows an answer that has the next step in it, to a question from `askedAt`, or a new session's user. */
  function advance(
    answer: HubAnswer,
    askedAt: number,
    fieldNames: readonly string[],
  ): AttemptFailure | undefined {
    const step = answer?.status === 200 ? readStep(answer.data, askedAt) : undefined;
    if (step === undefined) return enter(answer, fieldNames);
    showChange(() => {
      showStep(step);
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
      // The hub doesn't say which of the two was wrong.
      return answer?.status === 400
        ? { kind: "fields", errors: new Map([["password", WrongCredentialsText]]) }
        : advance(answer, askedAt, ["username", "password"]);
    },
    async enterCode(entry) {
      const askedAt = Date.now();
      const answer = await answerTo(AttemptTimeoutMilliseconds, (signal) =>
        client.POST("/api/v1/session/step/code", { body: entry, signal }),
      );
      // The code may have worked, and only the answer got lost.
      if (isAnswerLost(answer)) void check();
      // Another tab went on to another step: the check finds out which.
      if (answer?.status === 409) await check();
      return advance(answer, askedAt, ["code", "recoveryCode"]);
    },
    async chooseNewPassword(newPassword) {
      const askedAt = Date.now();
      const answer = await answerTo(AttemptTimeoutMilliseconds, (signal) =>
        client.POST("/api/v1/session/step/password", { body: { newPassword }, signal }),
      );
      const isUnreadable =
        (answer?.status === 200 && readStep(answer.data, askedAt) === undefined) ||
        (answer?.status === 201 && readUser(answer.data) === undefined);
      if (isAnswerLost(answer) || isUnreadable) {
        lostAnswer = "newPassword";
        const viewBefore = view.value;
        await check();
        const shownView = view.value;
        if (shownView.kind !== "signInStep" || shownView.step.name !== "newPassword")
          return undefined;
        // Each answer of the hub gives another view, also if the step is the same.
        return { kind: "text", text: shownView === viewBefore ? LostNewPasswordText : UnsavedText };
      }
      if (answer?.status === 409) await check();
      return advance(answer, askedAt, ["newPassword"]);
    },
    async readSignInSetup() {
      const askedAt = Date.now();
      const answer = await answerTo(CheckTimeoutMilliseconds, (signal) =>
        client.GET(SignInSetupPath, { signal }),
      );
      const setup =
        answer?.status === 200 ? readAuthenticatorSetup(answer.data, askedAt) : undefined;
      if (setup !== undefined) return { isRead: true, answer: setup };
      if (answer?.status === 409) void check();
      return { isRead: false, reason: unusableReason(answer) };
    },
    async confirmSignInSetup(code) {
      const answer = await answerTo(AttemptTimeoutMilliseconds, (signal) =>
        client.POST("/api/v1/session/step/setup/code", { body: { code }, signal }),
      );
      const isUnreadable =
        answer?.status === 201 &&
        (readUser(answer.data) === undefined || readRecoveryCodes(answer.data) === undefined);
      if (isAnswerLost(answer) || isUnreadable) {
        lostAnswer = "firstCode";
        void check();
        return { kind: "text", text: LostFirstCodeText };
      }
      if (answer?.status === 409) await check();
      return enter(answer, ["code"]);
    },
    dropRecoveryCodes() {
      if (view.value.kind === "signedIn") view.value = { ...view.value, recoveryCodes: undefined };
    },
    async startOver() {
      const answer = await answerTo(CheckTimeoutMilliseconds, (signal) =>
        client.DELETE(StepPath, { signal }),
      );
      if (answer?.status === 204) {
        // Unless a code that was under way was faster, and signed the user in.
        if (view.value.kind === "signInStep") showChange(showSignedOut);
        return undefined;
      }
      // It may have worked, and only the answer got lost.
      void check();
      return view.value.kind === "signInStep" ? unusableReason(answer) : undefined;
    },
    async completeSetup(token, username, password) {
      const askedAt = Date.now();
      const answer = await answerTo(AttemptTimeoutMilliseconds, (signal) =>
        client.POST("/api/v1/setup", { body: { token, username, password }, signal }),
      );
      // Somebody else was faster, in another tab or elsewhere: the check finds out which.
      if (answer?.status === 409) await check();
      return advance(answer, askedAt, ["token", "username", "password"]);
    },
    async signOut() {
      const answer = await answerTo(CheckTimeoutMilliseconds, (signal) =>
        client.DELETE(SessionPath, { signal }),
      );
      if (answer?.status === 204) {
        showChange(() => {
          showSignedOut("signedOut");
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
    async startRestore(dataName, code) {
      const answer = await answerTo(AttemptTimeoutMilliseconds, (signal) =>
        client.POST("/api/v1/backups/restore", { body: { name: dataName, code }, signal }),
      );
      if (answer?.status === 202) return { kind: "started" };
      if (isAnswerLost(answer)) return { kind: "unanswered", text: LostRestoreText };
      const detail = detailOf(answer?.problem);
      return answer !== undefined &&
        RestoreRefusalStatuses.has(answer.status) &&
        detail !== undefined
        ? { kind: "text", text: detail }
        : attemptFailure(answer, ["code"]);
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
          // Its page has a secret, and is made again from what the hub says.
          if (view.value.kind === "signInStep" && view.value.step.name === "setup")
            view.value = { kind: "connecting" };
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
        // If the second factor was turned on over there, its recovery codes showed there.
        if (lostAnswer === "firstCode") lostAnswer = undefined;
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
