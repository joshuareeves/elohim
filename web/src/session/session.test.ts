import { flushPromises } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { NotFoundError } from "../screens/dataSources";
import {
  AskOperation,
  AskStepOperation,
  ChangePasswordOperation,
  ChooseNewPasswordOperation,
  ConfirmSignInSetupOperation,
  createSessionHub,
  EnterCodeOperation,
  heldAnswer,
  jsonAnswer,
  openTab,
  problemAnswer,
  ReadSignInSetupOperation,
  SameAsTemporaryText,
  type SessionHub,
  SetupOperation,
  SignInOperation,
  SignOutOperation,
  StartOverOperation,
  TemporaryPassword,
  testAuthenticatorSetup,
  testNewPasswordStep,
  testRecoveryCodes,
  testSetupStep,
  testSignInStep,
  type TestTab,
  unauthorizedAnswer,
  unreachable,
  waitAnswer,
  WrongCode,
  WrongCodeText,
  WrongRecoveryCodeText,
} from "../testing/sessionHub";
import { Birch, Maple } from "../testing/users";
import type { AttemptFailure } from "./attempts";
import type { TabSession } from "./session";

// m2/accounts-and-sessions AC-13 and AC-2, with "Settled before building task e":
// what decides who is signed in, and when.

const SetupStatusOperation = "GET /api/v1/setup";
const MinuteMilliseconds = 60_000;

const OpenTabs: TestTab[] = [];

/** Opens a tab, and waits until the hub has said who is signed in. */
async function start(hub: SessionHub): Promise<TestTab> {
  const tab = openTab(hub);
  OpenTabs.push(tab);
  tab.session.start();
  await vi.advanceTimersByTimeAsync(0);
  return tab;
}

function showPageAs(visibilityState: DocumentVisibilityState) {
  vi.spyOn(document, "visibilityState", "get").mockReturnValue(visibilityState);
}

beforeEach(() => {
  vi.useFakeTimers();
  showPageAs("visible");
});

afterEach(() => {
  for (const { session } of OpenTabs) session.stop();
  OpenTabs.length = 0;
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("the start (AC-2, AC-13)", () => {
  it("asks who is signed in, and nothing else if somebody is", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);

    expect(session.view.value).toEqual({
      kind: "signedIn",
      user: Maple,
      entry: 1,
      replacesPage: false,
      hasLostRecoveryCodes: false,
    });
    expect(hub.requests.map(({ operation }) => operation)).toEqual([AskOperation]);
  });

  it("leaves out a permission that it doesn't know, as from a hub updated since", async () => {
    const hub = createSessionHub(Birch);
    hub.answers.set(AskOperation, () =>
      jsonAnswer(200, { ...Birch, permissions: ["read", "toString", "newOne", "ownAccount"] }),
    );
    const { session } = await start(hub);
    expect(session.view.value).toMatchObject({ kind: "signedIn", user: Birch });
  });

  it("asks whether setup is needed only once nobody is", async () => {
    const hub = createSessionHub();
    const { session } = await start(hub);
    expect(session.view.value).toEqual({ kind: "signedOut", cause: undefined });
    expect(hub.requests.map(({ operation }) => operation)).toEqual([
      AskOperation,
      AskStepOperation,
      SetupStatusOperation,
    ]);

    const newHub = createSessionHub();
    newHub.isSetUp = false;
    expect((await start(newHub)).session.view.value).toEqual({ kind: "needsSetup" });
  });

  it.each([
    ["the hub can't be reached", unreachable, "Couldn't reach the hub."],
    // What the dev server's proxy answers with in the hub's place.
    [
      "a proxy answers",
      () => new Response("", { status: 500 }),
      "The hub answered with status 500.",
    ],
    [
      "the answer makes no sense",
      () => jsonAnswer(200, { id: 1 }),
      "The hub answered in a shape the UI can't read.",
    ],
    [
      "a permission of the user isn't a text",
      () => jsonAnswer(200, { ...Maple, permissions: ["read", 7] }),
      "The hub answered in a shape the UI can't read.",
    ],
    [
      "the user's permissions are missing",
      () => jsonAnswer(200, { ...Maple, permissions: undefined }),
      "The hub answered in a shape the UI can't read.",
    ],
    ["the answer isn't JSON", () => new Response("<p>"), "Couldn't reach the hub."],
  ])("says why, and tries again by itself, when %s", async (_, answer, reason) => {
    const hub = createSessionHub(Maple);
    hub.answers.set(AskOperation, answer);
    const { session } = await start(hub);
    expect(session.view.value).toEqual({ kind: "unreachable", reason });

    await vi.advanceTimersByTimeAsync(5_000);
    expect(hub.count(AskOperation)).toBe(2);
    expect(session.view.value.kind).toBe("unreachable");
    hub.answers.clear();
    await vi.advanceTimersByTimeAsync(5_000);
    expect(session.view.value.kind).toBe("signedIn");
    await vi.advanceTimersByTimeAsync(10_000);
    expect(hub.count(AskOperation)).toBe(3);
  });

  it("gives up on a hub that doesn't answer", async () => {
    vi.useRealTimers();
    const timeoutController = new AbortController();
    vi.spyOn(AbortSignal, "timeout").mockReturnValue(timeoutController.signal);
    const hub = createSessionHub(Maple);
    hub.answers.set(
      AskOperation,
      () =>
        new Promise((_, reject) => {
          timeoutController.signal.addEventListener("abort", () => {
            reject(new DOMException("too long", "TimeoutError"));
          });
        }),
    );
    const tab = openTab(hub);
    OpenTabs.push(tab);
    tab.session.start();
    await flushPromises();
    expect(tab.session.view.value.kind).toBe("connecting");
    timeoutController.abort();
    await flushPromises();
    expect(tab.session.view.value.kind).toBe("unreachable");
  });
});

describe("the end of a session (AC-13)", () => {
  it("is only what the question who is signed in says", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    hub.signedInUser = undefined;
    await session.check();
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "ended" });
  });

  it("isn't a hub that can't be reached", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    for (const answer of [unreachable, () => new Response("", { status: 502 })]) {
      hub.answers.set(AskOperation, answer);
      await session.check();
      expect(session.view.value).toMatchObject({ kind: "signedIn", entry: 1 });
    }
  });

  it("is looked for every minute while the tab shows, and as it shows again", async () => {
    const hub = createSessionHub(Maple);
    await start(hub);
    await vi.advanceTimersByTimeAsync(MinuteMilliseconds);
    expect(hub.count(AskOperation)).toBe(2);

    showPageAs("hidden");
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.advanceTimersByTimeAsync(5 * MinuteMilliseconds);
    expect(hub.count(AskOperation)).toBe(2);

    showPageAs("visible");
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.advanceTimersByTimeAsync(0);
    expect(hub.count(AskOperation)).toBe(3);
  });

  it("is looked for on a page that the browser brings back from its memory, not on one that it loads", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    hub.signedInUser = undefined;
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: false }));
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value.kind).toBe("signedIn");
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }));
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "ended" });
  });

  it("is looked for at the first activity after a minute without a request", async () => {
    const hub = createSessionHub(Maple);
    const { presence } = await start(hub);
    showPageAs("hidden");
    await vi.advanceTimersByTimeAsync(MinuteMilliseconds - 1);
    presence.act();
    expect(hub.count(AskOperation)).toBe(1);
    await vi.advanceTimersByTimeAsync(1);
    presence.act();
    presence.act();
    await vi.advanceTimersByTimeAsync(0);
    expect(hub.count(AskOperation)).toBe(2);
    expect(hub.requests.at(-1)?.isUserPresent).toBe(true);
  });
});

describe("a 401 of another operation", () => {
  const DeleteOperation = "DELETE /api/v1/zones/lab";
  const ReadOperation = "GET /api/v1/zones";
  const readZones = ({ sources }: TestTab) =>
    sources.fetchOperation(
      { operation: "listZones", parameters: {} },
      new AbortController().signal,
    );

  it("ends the session if nobody is signed in any more", async () => {
    const hub = createSessionHub(Maple);
    const tab = await start(hub);
    hub.signedInUser = undefined;
    hub.answers.set(ReadOperation, unauthorizedAnswer);
    await expect(readZones(tab)).rejects.toThrow();
    expect(tab.session.view.value).toEqual({ kind: "signedOut", cause: "ended" });
    expect(hub.count(ReadOperation)).toBe(1);
  });

  it("has a read sent once more if somebody still is", async () => {
    const hub = createSessionHub(Maple);
    const tab = await start(hub);
    const answers = [unauthorizedAnswer(), jsonAnswer(200, { zones: [] })];
    hub.answers.set(ReadOperation, () => answers.shift() ?? unauthorizedAnswer());
    await expect(readZones(tab)).resolves.toEqual({ zones: [] });
    expect(tab.session.view.value).toMatchObject({ kind: "signedIn", entry: 1 });
    expect(hub.count(AskOperation)).toBe(2);

    // Not over and over.
    await expect(readZones(tab)).rejects.toThrow("Your session changed while this was sent");
    expect(hub.count(ReadOperation)).toBe(4);
  });

  it("never has a write sent again: it says that the hub didn't take it", async () => {
    const hub = createSessionHub(Maple);
    const { sources, session } = await start(hub);
    hub.answers.set(DeleteOperation, unauthorizedAnswer);
    const deletion = sources.deleteZone("lab");
    await expect(deletion).rejects.toThrow("so the hub didn't take it. Try again.");
    await expect(deletion).rejects.not.toBeInstanceOf(NotFoundError);
    expect(hub.count(DeleteOperation)).toBe(1);
    expect(session.view.value).toMatchObject({ kind: "signedIn", entry: 1 });
  });

  it("is asked about once with others at the same time, and once more after them", async () => {
    const hub = createSessionHub(Maple);
    const tab = await start(hub);
    hub.answers.set(ReadOperation, unauthorizedAnswer);
    const reads: Promise<unknown>[] = [];
    for (let readCount = 0; readCount < 20; readCount += 1) reads.push(readZones(tab));
    await Promise.allSettled(reads);
    expect(hub.count(AskOperation)).toBe(3);
  });
});

describe("an answer from before", () => {
  it("a sign-in is ignored: the late 401 doesn't end the new session", async () => {
    const hub = createSessionHub();
    const { session } = await start(hub);
    const lateAnswer = heldAnswer();
    hub.answers.set(AskOperation, lateAnswer.answer);
    const check = session.check();
    await session.signIn("maple", "right");
    hub.answers.clear();
    lateAnswer.give(unauthorizedAnswer());
    await check;
    expect(session.view.value).toMatchObject({ kind: "signedIn", user: Maple });
  });

  it("a sign-out is ignored: the late user isn't signed in", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    const lateAnswer = heldAnswer();
    hub.answers.set(AskOperation, lateAnswer.answer);
    const check = session.check();
    await session.signOut();
    hub.answers.clear();
    lateAnswer.give(jsonAnswer(200, Maple));
    await check;
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "signedOut" });
  });

  it("a sign-in in another tab is ignored: the first tab's late 401 doesn't end the session", async () => {
    const hub = createSessionHub(Maple);
    const { session, tabs } = await start(hub);
    const lateAnswer = heldAnswer();
    hub.answers.set(AskOperation, lateAnswer.answer);
    const check = session.check();
    await vi.advanceTimersByTimeAsync(0);
    expect(hub.count(AskOperation)).toBe(2);
    // The other tab signs in, which ended the session that this question was sent with.
    tabs.announce();
    hub.answers.clear();
    lateAnswer.give(unauthorizedAnswer());
    await check;
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toMatchObject({ kind: "signedIn", entry: 1 });
  });
});

describe("a page in the browser's memory", () => {
  const store = () =>
    window.dispatchEvent(new PageTransitionEvent("pagehide", { persisted: true }));
  const bringBack = () =>
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }));

  it("is hidden from when it's put there until the hub has said that it's the same user", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    store();
    expect(session.view.value).toMatchObject({ entry: 1, cover: { kind: "stored" } });
    const answer = heldAnswer();
    hub.answers.set(AskOperation, answer.answer);
    bringBack();
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toMatchObject({ entry: 1, cover: { kind: "connecting" } });
    answer.give(jsonAnswer(200, Maple));
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toMatchObject({ kind: "signedIn", entry: 1, cover: undefined });
  });

  it("isn't hidden if the browser doesn't keep it", async () => {
    const { session } = await start(createSessionHub(Maple));
    window.dispatchEvent(new PageTransitionEvent("pagehide", { persisted: false }));
    expect(session.view.value.kind).toBe("signedIn");
    expect(session.view.value).not.toHaveProperty("cover");
  });

  it("stays hidden for an answer from before it was put there", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    const lateAnswer = heldAnswer();
    hub.answers.set(AskOperation, lateAnswer.answer);
    const check = session.check();
    await vi.advanceTimersByTimeAsync(0);
    store();
    lateAnswer.give(jsonAnswer(200, Maple));
    await check;
    expect(session.view.value).toMatchObject({ cover: { kind: "stored" } });
  });

  it("stays hidden for an answer to a question asked just as it was put there", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    store();
    const lateAnswer = heldAnswer();
    hub.answers.set(AskOperation, lateAnswer.answer);
    const check = session.check();
    await vi.advanceTimersByTimeAsync(0);
    // The session ends while the page is away.
    const nextAnswer = heldAnswer();
    hub.answers.set(AskOperation, nextAnswer.answer);
    bringBack();
    lateAnswer.give(jsonAnswer(200, Maple));
    await check;
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toMatchObject({ entry: 1, cover: { kind: "connecting" } });
    nextAnswer.give(unauthorizedAnswer());
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "ended" });
  });

  it("stays hidden while the hub can't be reached, says why, and tries again by itself", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    store();
    hub.answers.set(AskOperation, unreachable);
    bringBack();
    await vi.advanceTimersByTimeAsync(0);
    const cover = { kind: "unreachable", reason: "Couldn't reach the hub." };
    expect(session.view.value).toMatchObject({ kind: "signedIn", entry: 1, cover });
    hub.answers.clear();
    await vi.advanceTimersByTimeAsync(5_000);
    expect(session.view.value).toMatchObject({ kind: "signedIn", entry: 1, cover: undefined });
  });

  it("starts again as whoever is signed in by then", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    store();
    hub.signedInUser = Birch;
    bringBack();
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toMatchObject({ user: Birch, entry: 2 });
    expect(session.view.value).not.toHaveProperty("cover");
  });
});

describe("the step after the password (m2/second-factor AC-1, AC-3)", () => {
  /** A hub at which the right password only leads to the code. */
  function hubWithSecondFactor(): SessionHub {
    const hub = createSessionHub();
    hub.secondFactor = { isOn: true, isRequired: true, recoveryCodesLeft: 7 };
    return hub;
  }
  const stepOf = ({ session }: TestTab) => {
    const view = session.view.value;
    return view.kind === "signInStep" ? view.step : undefined;
  };

  it("shows after the right password, and the right code signs the user in", async () => {
    const hub = hubWithSecondFactor();
    const tab = await start(hub);
    const endsAt = Date.now() + 300_000;
    expect(await tab.session.signIn("maple", "right")).toBeUndefined();
    expect(tab.session.view.value).toEqual({
      kind: "signInStep",
      step: { name: "code", username: "maple", endsAt, wait: undefined },
    });
    expect(await tab.session.enterCode({ code: "123456" })).toBeUndefined();
    expect(hub.requests.at(-1)?.body).toEqual({ code: "123456" });
    expect(tab.session.view.value).toMatchObject({ kind: "signedIn", user: Maple });
    expect(tab.session.view.value).toHaveProperty("recoveryCodesLeft", undefined);
  });

  it("has how many recovery codes are left after a sign-in with one (AC-11)", async () => {
    const hub = hubWithSecondFactor();
    const { session } = await start(hub);
    await session.signIn("maple", "right");
    await session.enterCode({ recoveryCode: "typed" });
    expect(session.view.value).toMatchObject({ kind: "signedIn", recoveryCodesLeft: 6 });
    // For as long as the same user stays signed in.
    await session.check();
    expect(session.view.value).toMatchObject({ entry: 1, recoveryCodesLeft: 6 });
  });

  it("is asked for after the session and before setup, so that a reload stays there", async () => {
    const hub = createSessionHub();
    hub.unfinishedSignIn = testSignInStep({
      remainingSeconds: 100,
      wait: { retryAfterSeconds: 60, isForCodes: true, address: "192.0.2.10" },
    });
    const tab = await start(hub);
    expect(stepOf(tab)).toEqual({
      name: "code",
      username: "maple",
      endsAt: Date.now() + 100_000,
      wait: { seconds: 60, endsAt: Date.now() + 60_000, isForCodes: true, address: "192.0.2.10" },
    });
    expect(hub.requests.map(({ operation }) => operation)).toEqual([
      AskOperation,
      AskStepOperation,
    ]);
  });

  it("gives way to the session of a user who is signed in", async () => {
    const hub = createSessionHub(Maple);
    hub.unfinishedSignIn = testSignInStep();
    const { session } = await start(hub);
    expect(session.view.value.kind).toBe("signedIn");
    expect(hub.count(AskStepOperation)).toBe(0);
  });

  it("goes back to the password when its time is over, also without a hub", async () => {
    const hub = hubWithSecondFactor();
    const { session } = await start(hub);
    await session.signIn("maple", "right");
    hub.answers.set(AskOperation, unreachable);
    await vi.advanceTimersByTimeAsync(299_999);
    expect(session.view.value.kind).toBe("signInStep");
    await vi.advanceTimersByTimeAsync(1);
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "codeTimeOver" });
  });

  it("counts its time from the question, so that it's never over later than at the hub", async () => {
    const hub = hubWithSecondFactor();
    const { session } = await start(hub);
    const answer = heldAnswer();
    hub.answers.set(SignInOperation, answer.answer);
    const askedAt = Date.now();
    const attempt = session.signIn("maple", "right");
    await vi.advanceTimersByTimeAsync(4000);
    answer.give(jsonAnswer(200, testSignInStep()));
    await attempt;
    expect(session.view.value).toMatchObject({ step: { endsAt: askedAt + 300_000 } });
  });

  it("says whether its time was over or it ended in another way, once the hub has none", async () => {
    const hub = hubWithSecondFactor();
    const { session } = await start(hub);
    await session.signIn("maple", "right");
    hub.unfinishedSignIn = undefined;
    await session.check();
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "stepEnded" });

    await session.signIn("maple", "right");
    hub.unfinishedSignIn = undefined;
    // As after a sleep: the clock went on, and no timer ran.
    vi.setSystemTime(Date.now() + 10 * MinuteMilliseconds);
    await session.check();
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "codeTimeOver" });
  });

  it("ends with a code that comes too late, whose 401 has the hub asked", async () => {
    const hub = hubWithSecondFactor();
    const { session } = await start(hub);
    await session.signIn("maple", "right");
    hub.unfinishedSignIn = undefined;
    expect(await session.enterCode({ code: "123456" })).toMatchObject({ kind: "text" });
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "stepEnded" });
  });

  it("stays after a wrong code, and has a wait's reason", async () => {
    const hub = hubWithSecondFactor();
    const { session, tabs } = await start(hub);
    await session.signIn("maple", "right");
    expect(await session.enterCode({ code: WrongCode })).toEqual({
      kind: "fields",
      errors: new Map([["code", WrongCodeText]]),
    });
    expect(await session.enterCode({ recoveryCode: WrongCode })).toEqual({
      kind: "fields",
      errors: new Map([["recoveryCode", WrongRecoveryCodeText]]),
    });
    hub.answers.set(EnterCodeOperation, () => waitAnswer(60, "192.0.2.10", true));
    expect(await session.enterCode({ code: "123456" })).toMatchObject({
      kind: "wait",
      wait: { isForCodes: true, address: "192.0.2.10" },
    });
    expect(session.view.value.kind).toBe("signInStep");
    expect(tabs.announcements()).toBe(1);
  });

  it("signs the user in if only the answer to the code got lost", async () => {
    const hub = hubWithSecondFactor();
    const { session } = await start(hub);
    await session.signIn("maple", "right");
    hub.answers.set(EnterCodeOperation, () => {
      hub.unfinishedSignIn = undefined;
      hub.signedInUser = Maple;
      return unreachable();
    });
    await session.enterCode({ code: "123456" });
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toMatchObject({ kind: "signedIn", user: Maple });
  });

  it("is given up at the hub by starting over, which gives no reason", async () => {
    const hub = hubWithSecondFactor();
    const { session } = await start(hub);
    await session.signIn("maple", "right");
    expect(await session.startOver()).toBeUndefined();
    expect(hub.unfinishedSignIn).toBeUndefined();
    expect(session.view.value).toEqual({ kind: "signedOut" });
  });

  it("stays if starting over didn't reach the hub, and says why", async () => {
    const hub = hubWithSecondFactor();
    const { session } = await start(hub);
    await session.signIn("maple", "right");
    hub.answers.set(StartOverOperation, unreachable);
    expect(await session.startOver()).toBe("Couldn't reach the hub.");
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value.kind).toBe("signInStep");
  });

  it("that a code completes while starting over is under way leaves the user signed in", async () => {
    const hub = hubWithSecondFactor();
    const { session } = await start(hub);
    await session.signIn("maple", "right");
    const answer = heldAnswer();
    hub.answers.set(StartOverOperation, answer.answer);
    const startingOver = session.startOver();
    await session.enterCode({ code: "123456" });
    answer.give(new Response(null, { status: 204 }));
    await startingOver;
    expect(session.view.value).toMatchObject({ kind: "signedIn", user: Maple });
  });

  it("shows in all tabs, and its end too (AC-13 of m2/accounts-and-sessions)", async () => {
    const hub = hubWithSecondFactor();
    const firstTab = await start(hub);
    const secondTab = await start(hub);
    const tellSecond = async () => {
      secondTab.tabs.announce();
      await vi.advanceTimersByTimeAsync(0);
    };
    await firstTab.session.signIn("maple", "right");
    expect(firstTab.tabs.announcements()).toBe(1);
    await tellSecond();
    expect(stepOf(secondTab)?.username).toBe("maple");

    await firstTab.session.startOver();
    expect(firstTab.tabs.announcements()).toBe(2);
    await tellSecond();
    expect(secondTab.session.view.value).toEqual({ kind: "signedOut", cause: "stepEnded" });

    await firstTab.session.signIn("maple", "right");
    await tellSecond();
    await firstTab.session.enterCode({ recoveryCode: "typed" });
    expect(firstTab.tabs.announcements()).toBe(4);
    await tellSecond();
    // Only the tab that signed in says something of the recovery code.
    expect(secondTab.session.view.value).toMatchObject({ kind: "signedIn", user: Maple });
    expect(secondTab.session.view.value).toHaveProperty("recoveryCodesLeft", undefined);
  });

  it("takes an ended session's page away at once, before the hub says whether there is one", async () => {
    const hub = createSessionHub(Maple);
    const tab = await start(hub);
    hub.signedInUser = undefined;
    const answer = heldAnswer();
    hub.answers.set(AskStepOperation, answer.answer);
    const check = tab.session.check();
    await vi.advanceTimersByTimeAsync(0);
    expect(tab.session.view.value).toEqual({ kind: "signedOut", cause: "ended" });
    answer.give(jsonAnswer(200, { current: testSignInStep() }));
    await check;
    expect(stepOf(tab)?.username).toBe("maple");
  });

  it.each([
    ["can't be reached", unreachable],
    ["gives a step that this page doesn't know", () => jsonAnswer(200, { current: { step: "x" } })],
    ["answers with something else", () => jsonAnswer(200, "code")],
  ])("isn't guessed at while the hub %s", async (_, answer) => {
    const hub = createSessionHub();
    hub.answers.set(AskStepOperation, answer);
    const { session } = await start(hub);
    expect(session.view.value.kind).toBe("unreachable");
    hub.answers.clear();
    hub.unfinishedSignIn = testSignInStep();
    await vi.advanceTimersByTimeAsync(5_000);
    expect(session.view.value.kind).toBe("signInStep");
    // Later it leaves the page as it is.
    hub.answers.set(AskStepOperation, answer);
    await session.check();
    expect(session.view.value.kind).toBe("signInStep");
  });
});

describe("setting the second factor up while signing in (m2/second-factor AC-3, AC-6, AC-7)", () => {
  const Code = "123456";
  const LostText =
    "The hub's answer got lost, so your second factor may be on. If it is, make new recovery codes on your account page once you're signed in: the first ones can't be shown again.";

  /** A tab at the setup, of a user whose role needs a second factor. */
  async function startAtSetup() {
    const hub = createSessionHub();
    hub.secondFactor.isRequired = true;
    const tab = await start(hub);
    expect(await tab.session.signIn("maple", "right")).toBeUndefined();
    return { hub, ...tab };
  }
  /** Answers the first code as `answer` does, after the hub has signed the user in. */
  function confirmThen(hub: SessionHub, answer: () => Response | Promise<Response>) {
    hub.answers.set(ConfirmSignInSetupOperation, () => {
      hub.unfinishedSignIn = undefined;
      hub.signedInUser = Maple;
      return answer();
    });
  }

  it("comes after the right password, for 30 minutes, and gives no session", async () => {
    const { session } = await startAtSetup();
    expect(session.view.value).toEqual({
      kind: "signInStep",
      step: { name: "setup", username: "maple", endsAt: Date.now() + 1_800_000, wait: undefined },
    });
    const { key, qrCode, accountName } = testAuthenticatorSetup();
    expect(await session.readSignInSetup()).toEqual({
      isRead: true,
      answer: { key, qrCode, accountName, endsAt: Date.now() + 1_800_000 },
    });
  });

  it("ends with the recovery codes in this tab, until they're dropped, and the app in the others", async () => {
    const { hub, session, tabs } = await startAtSetup();
    const otherTab = await start(hub);
    expect(otherTab.session.view.value).toMatchObject({ step: { name: "setup" } });
    expect(await session.confirmSignInSetup(Code)).toBeUndefined();
    expect(hub.requests.at(-1)?.body).toEqual({ code: Code });
    expect(tabs.announcements()).toBe(2);
    const recoveryCodes = testRecoveryCodes();
    expect(session.view.value).toMatchObject({ kind: "signedIn", user: Maple, recoveryCodes });
    // The hub's next answers, which have no codes, leave them there.
    await session.check();
    expect(session.view.value).toMatchObject({ entry: 1, recoveryCodes });

    otherTab.tabs.announce();
    await vi.advanceTimersByTimeAsync(0);
    expect(otherTab.session.view.value).toMatchObject({ kind: "signedIn", user: Maple });
    expect(otherTab.session.view.value).toMatchObject({
      recoveryCodes: undefined,
      hasLostRecoveryCodes: false,
    });

    session.dropRecoveryCodes();
    expect(session.view.value).toMatchObject({ kind: "signedIn", recoveryCodes: undefined });
  });

  it("takes the recovery codes away with the session, and for another user", async () => {
    const { hub, session } = await startAtSetup();
    await session.confirmSignInSetup(Code);
    hub.signedInUser = Birch;
    await session.check();
    expect(session.view.value).toMatchObject({ user: Birch, recoveryCodes: undefined });
    hub.signedInUser = undefined;
    await session.check();
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "ended" });
  });

  it("shows the recovery codes too if a check was faster than their answer", async () => {
    const { hub, session } = await startAtSetup();
    const answer = heldAnswer();
    confirmThen(hub, answer.answer);
    const attempt = session.confirmSignInSetup(Code);
    await vi.advanceTimersByTimeAsync(0);
    await session.check();
    expect(session.view.value).toMatchObject({ kind: "signedIn", recoveryCodes: undefined });
    const recoveryCodes = testRecoveryCodes();
    answer.give(jsonAnswer(201, { ...Maple, recoveryCodes }));
    await attempt;
    expect(session.view.value).toMatchObject({ entry: 1, recoveryCodes });
  });

  it("stays after a wrong code", async () => {
    const { session, tabs } = await startAtSetup();
    expect(await session.confirmSignInSetup(WrongCode)).toEqual({
      kind: "fields",
      errors: new Map([["code", WrongCodeText]]),
    });
    expect(session.view.value).toMatchObject({ kind: "signInStep" });
    expect(tabs.announcements()).toBe(1);
  });

  it("goes back to the password when its time is over, with a cause of its own", async () => {
    const { hub, session } = await startAtSetup();
    hub.answers.set(AskOperation, unreachable);
    await vi.advanceTimersByTimeAsync(1_799_999);
    expect(session.view.value.kind).toBe("signInStep");
    await vi.advanceTimersByTimeAsync(1);
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "setupTimeOver" });
  });

  it("says that the time is over also if the clock is a moment behind the timer", async () => {
    const { hub, session } = await startAtSetup();
    hub.answers.set(AskOperation, unreachable);
    await vi.advanceTimersByTimeAsync(1_799_999);
    vi.setSystemTime(Date.now() - 5);
    await vi.advanceTimersByTimeAsync(1);
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "setupTimeOver" });
  });

  it.each([
    ["no answer comes", unreachable],
    ["a proxy answers for the hub", () => new Response("", { status: 502 })],
    ["the answer has no recovery codes", () => jsonAnswer(201, Maple)],
  ])("lets the user in without the recovery codes if %s but the cookie did", async (_, answer) => {
    const { hub, session } = await startAtSetup();
    confirmThen(hub, answer);
    expect(await session.confirmSignInSetup(Code)).toEqual({ kind: "text", text: LostText });
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toMatchObject({
      kind: "signedIn",
      recoveryCodes: undefined,
      hasLostRecoveryCodes: true,
    });
  });

  it("says that the second factor may be on if the cookie got lost with the answer", async () => {
    const { hub, session } = await startAtSetup();
    confirmThen(hub, () => {
      hub.signedInUser = undefined;
      return unreachable();
    });
    await session.confirmSignInSetup(Code);
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "firstCodeAnswerLost" });

    // Also when only the step's end, or the next code, brings it out.
    await session.signIn("maple", "right");
    hub.answers.set(ConfirmSignInSetupOperation, unreachable);
    await session.confirmSignInSetup(Code);
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toMatchObject({ step: { name: "setup" } });
    hub.unfinishedSignIn = undefined;
    hub.answers.clear();
    await session.confirmSignInSetup(Code);
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "firstCodeAnswerLost" });
  });

  it("forgets a lost answer once another tab knows better", async () => {
    const { hub, session, tabs } = await startAtSetup();
    hub.answers.set(ConfirmSignInSetupOperation, unreachable);
    await session.confirmSignInSetup(Code);
    await vi.advanceTimersByTimeAsync(0);
    hub.unfinishedSignIn = undefined;
    hub.signedInUser = Maple;
    tabs.announce();
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toMatchObject({ kind: "signedIn", hasLostRecoveryCodes: false });
  });

  it.each([
    [
      "the first code",
      "setup",
      testSignInStep(),
      (session: TabSession) => session.confirmSignInSetup(Code),
    ],
    ["the setup", "setup", testSignInStep(), (session: TabSession) => session.readSignInSetup()],
    [
      "the code",
      "code",
      testSetupStep(),
      (session: TabSession) => session.enterCode({ code: Code }),
    ],
    [
      "the code of a temporary password",
      "code",
      testNewPasswordStep(),
      (session: TabSession) => session.enterCode({ code: Code }),
    ],
    [
      "the new password",
      "newPassword",
      testSetupStep(),
      (session: TabSession) => session.chooseNewPassword("a password of the user's own"),
    ],
  ] as const)(
    "asks which step it is when the hub is at another one than %s",
    async (_, shownStep, openStep, send) => {
      const hub = createSessionHub();
      hub.unfinishedSignIn = testSignInStep({ step: shownStep });
      const { session } = await start(hub);
      expect(session.view.value).toMatchObject({ step: { name: shownStep } });
      hub.unfinishedSignIn = openStep;
      await send(session);
      await vi.advanceTimersByTimeAsync(0);
      expect(session.view.value).toMatchObject({ step: { name: openStep.step } });
    },
  );

  it("says why the setup can't be read", async () => {
    const { hub, session } = await startAtSetup();
    hub.answers.set(ReadSignInSetupOperation, unreachable);
    expect(await session.readSignInSetup()).toEqual({
      isRead: false,
      reason: "Couldn't reach the hub.",
    });
    hub.answers.set(ReadSignInSetupOperation, () => jsonAnswer(200, { key: "A" }));
    expect(await session.readSignInSetup()).toEqual({
      isRead: false,
      reason: "The hub answered in a shape the UI can't read.",
    });
  });

  it("leaves nothing of the secret to a page in the browser's memory", async () => {
    const { session } = await startAtSetup();
    window.dispatchEvent(new PageTransitionEvent("pagehide", { persisted: true }));
    expect(session.view.value).toEqual({ kind: "connecting" });
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }));
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toMatchObject({ kind: "signInStep", step: { name: "setup" } });
  });
});

describe("choosing a new password while signing in (m2/second-factor AC-3, AC-6, AC-11, AC-13)", () => {
  const ChosenPassword = "a password of the user's own";
  const LostText =
    "The hub didn't say whether it saved the new password. If the temporary one is refused now, the new one is in place.";

  /** A tab at the step, of a user whose role needs a second factor, or not. */
  async function startAtNewPassword(isRequired = false) {
    const hub = createSessionHub();
    hub.hasTemporaryPassword = true;
    hub.secondFactor.isRequired = isRequired;
    const tab = await start(hub);
    expect(await tab.session.signIn("maple", "right")).toBeUndefined();
    return { hub, ...tab };
  }
  /** Answers the new password as `answer` does, after the hub has saved it, which leads to `follow`. */
  function saveThen(
    hub: SessionHub,
    follow: () => void,
    answer: () => Response | Promise<Response> = unreachable,
  ) {
    hub.answers.set(ChooseNewPasswordOperation, () => {
      hub.hasTemporaryPassword = false;
      hub.unfinishedSignIn = undefined;
      follow();
      return answer();
    });
  }

  it("comes after a temporary password, for 30 minutes, and lets a viewer in", async () => {
    const { hub, session, tabs } = await startAtNewPassword();
    expect(session.view.value).toEqual({
      kind: "signInStep",
      step: {
        name: "newPassword",
        username: "maple",
        endsAt: Date.now() + 1_800_000,
        passwordKind: "temporary",
        wait: undefined,
      },
    });
    expect(await session.chooseNewPassword(ChosenPassword)).toBeUndefined();
    expect(hub.requests.at(-1)?.body).toEqual({ newPassword: ChosenPassword });
    expect(session.view.value).toMatchObject({ kind: "signedIn", user: Maple });
    expect(session.view.value).toHaveProperty("recoveryCodesLeft", undefined);
    expect(tabs.announcements()).toBe(2);
  });

  it("leads to setting up a second factor that the role needs", async () => {
    const { session } = await startAtNewPassword(true);
    expect(await session.chooseNewPassword(ChosenPassword)).toBeUndefined();
    expect(session.view.value).toMatchObject({
      kind: "signInStep",
      step: { name: "setup", passwordKind: "new" },
    });
  });

  it.each([
    ["a recovery code", { recoveryCode: "typed" }, 6],
    ["a code from the app", { code: "123456" }, undefined],
  ])("comes after %s, which the app still tells of", async (_, entry, recoveryCodesLeft) => {
    const hub = createSessionHub();
    hub.hasTemporaryPassword = true;
    hub.secondFactor = { isOn: true, isRequired: true, recoveryCodesLeft: 7 };
    const { session, tabs } = await start(hub);
    await session.signIn("maple", "right");
    expect(session.view.value).toMatchObject({ step: { name: "code", passwordKind: "temporary" } });
    expect(await session.enterCode(entry)).toBeUndefined();
    expect(session.view.value).toMatchObject({ step: { name: "newPassword" } });
    expect(tabs.announcements()).toBe(2);
    await session.chooseNewPassword(ChosenPassword);
    expect(session.view.value).toMatchObject({ kind: "signedIn" });
    expect(session.view.value).toHaveProperty("recoveryCodesLeft", recoveryCodesLeft);
  });

  it("stays after a password that the hub refuses, or has no place to hash", async () => {
    const { hub, session } = await startAtNewPassword();
    expect(await session.chooseNewPassword(TemporaryPassword)).toEqual({
      kind: "fields",
      errors: new Map([["newPassword", SameAsTemporaryText]]),
    });
    hub.answers.set(ChooseNewPasswordOperation, () => problemAnswer(503, "Service Unavailable"));
    expect(await session.chooseNewPassword(ChosenPassword)).toEqual({
      kind: "text",
      text: "The hub is busy. Try again in a few seconds.",
    });
    expect(session.view.value).toMatchObject({ step: { name: "newPassword" } });
  });

  it.each([
    [testSignInStep(), "codeTimeOver"],
    [testSignInStep({ passwordKind: "temporary" }), "codeTimeOverWithTemporaryPassword"],
    [testNewPasswordStep(), "newPasswordTimeOver"],
    [testSetupStep(), "setupTimeOver"],
    [testSetupStep({ passwordKind: "new" }), "setupTimeOverWithNewPassword"],
  ])("tells the password that works once the time for %o is over", async (step, cause) => {
    const hub = createSessionHub();
    hub.unfinishedSignIn = step;
    const { session } = await start(hub);
    hub.answers.set(AskOperation, unreachable);
    await vi.advanceTimersByTimeAsync(step.remainingSeconds * 1000 - 1);
    expect(session.view.value.kind).toBe("signInStep");
    await vi.advanceTimersByTimeAsync(1);
    expect(session.view.value).toEqual({ kind: "signedOut", cause });
  });

  it.each([
    ["no answer comes", unreachable],
    ["a proxy answers for the hub", () => new Response("", { status: 502 })],
    ["the answer can't be read", () => jsonAnswer(201, { id: 1 })],
    ["the next step can't be read", () => jsonAnswer(200, { step: "another" })],
  ])("asks the hub again if %s, and shows how it stands", async (_, answer) => {
    const viewer = await startAtNewPassword();
    saveThen(viewer.hub, () => (viewer.hub.signedInUser = Maple), answer);
    expect(await viewer.session.chooseNewPassword(ChosenPassword)).toBeUndefined();
    expect(viewer.session.view.value).toMatchObject({
      kind: "signedIn",
      hasLostRecoveryCodes: false,
    });

    const admin = await startAtNewPassword(true);
    const setupStep = testSetupStep({ passwordKind: "new" });
    saveThen(admin.hub, () => (admin.hub.unfinishedSignIn = setupStep), answer);
    expect(await admin.session.chooseNewPassword(ChosenPassword)).toBeUndefined();
    expect(admin.session.view.value).toMatchObject({ step: { name: "setup" } });
    // It's known by now that it was saved.
    admin.hub.unfinishedSignIn = undefined;
    await admin.session.check();
    expect(admin.session.view.value).toEqual({ kind: "signedOut", cause: "stepEnded" });

    const { hub, session } = await startAtNewPassword();
    hub.answers.set(ChooseNewPasswordOperation, answer);
    expect(await session.chooseNewPassword(ChosenPassword)).toEqual({
      kind: "text",
      text: "The hub hasn't saved the new password. Try again.",
    });
    hub.answers.clear();
    expect(await session.chooseNewPassword(ChosenPassword)).toBeUndefined();
    expect(session.view.value).toMatchObject({ kind: "signedIn" });
  });

  it("says that nobody knows if the hub can't be asked, or the sign-in went with the answer", async () => {
    const { hub, session, tabs } = await startAtNewPassword();
    saveThen(hub, () => undefined);
    hub.answers.set(AskOperation, unreachable);
    expect(await session.chooseNewPassword(ChosenPassword)).toEqual({
      kind: "text",
      text: LostText,
    });
    expect(session.view.value).toMatchObject({ step: { name: "newPassword" } });
    // Also when another tab brings it out.
    hub.answers.clear();
    tabs.announce();
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "newPasswordAnswerLost" });

    // It's about that sign-in only.
    hub.hasTemporaryPassword = true;
    await session.signIn("maple", "right");
    hub.unfinishedSignIn = undefined;
    await session.check();
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "stepEnded" });
  });

  it("ends with a reset meanwhile, whose 401 has the hub asked", async () => {
    const { hub, session } = await startAtNewPassword();
    hub.unfinishedSignIn = undefined;
    await session.chooseNewPassword(ChosenPassword);
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "stepEnded" });
  });
});

describe("another tab", () => {
  it("that signs out signs this one out, and one that signs in takes it along", async () => {
    const hub = createSessionHub(Maple);
    const { session, tabs } = await start(hub);
    hub.signedInUser = undefined;
    tabs.announce();
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "ended" });

    hub.signedInUser = Maple;
    tabs.announce();
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toMatchObject({ kind: "signedIn", entry: 2, replacesPage: true });
  });

  it("with another user starts this one again, and with the same doesn't", async () => {
    const hub = createSessionHub(Maple);
    const { session, tabs } = await start(hub);
    tabs.announce();
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toMatchObject({ kind: "signedIn", user: Maple, entry: 1 });

    hub.signedInUser = Birch;
    tabs.announce();
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toMatchObject({ kind: "signedIn", user: Birch, entry: 2 });
  });

  it("hears of a sign-in, a sign-out and a setup here", async () => {
    const hub = createSessionHub();
    hub.isSetUp = false;
    const { session, tabs } = await start(hub);
    await session.completeSetup("token", "maple", "right");
    expect(tabs.announcements()).toBe(1);
    await session.confirmSignInSetup("123456");
    expect(tabs.announcements()).toBe(2);
    await session.signOut();
    expect(tabs.announcements()).toBe(3);
    await session.signIn("maple", "right");
    expect(tabs.announcements()).toBe(4);
  });
});

describe("restoring the hub (m2/backup AC-12, AC-13)", () => {
  const RestoreOperation = "POST /api/v1/backups/restore";
  const LostText = "The hub's answer got lost, so the restore may have begun.";
  const RestoredStep = {
    restored: { dataFrom: "2026-12-20T18:40:00Z", isReplacedData: false },
  };
  const RestoredData = { dataFrom: Date.parse("2026-12-20T18:40:00Z"), isReplacedData: false };

  it("sends what to restore and the code, in the body alone, and signs nobody out itself", async () => {
    const hub = createSessionHub(Maple);
    hub.answers.set(RestoreOperation, () => new Response(null, { status: 202 }));
    const { session } = await start(hub);
    await expect(session.startRestore("replaced-data", "123456")).resolves.toEqual({
      kind: "started",
    });
    expect(hub.requests.at(-1)).toMatchObject({
      operation: RestoreOperation,
      body: { name: "replaced-data", code: "123456" },
    });
    expect(session.view.value.kind).toBe("signedIn");
  });

  it.each([
    ["no answer", unreachable],
    ["an error of the hub's own", () => problemAnswer(500, "Internal Server Error")],
    ["an error of a proxy", () => new Response("<html>", { status: 502 })],
  ])("may have begun after %s", async (_, answer) => {
    const hub = createSessionHub(Maple);
    hub.answers.set(RestoreOperation, answer);
    const { session } = await start(hub);
    await expect(session.startRestore("a", "123456")).resolves.toEqual({
      kind: "unanswered",
      text: LostText,
    });
  });

  it.each([
    ["none has the name", () => problemAnswer(404, "Not Found", { detail: "It's gone." })],
    ["it won't now", () => problemAnswer(409, "Conflict", { detail: "It's gone." })],
  ])("says in the hub's words that %s", async (_, answer) => {
    const hub = createSessionHub(Maple);
    hub.answers.set(RestoreOperation, answer);
    const { session } = await start(hub);
    await expect(session.startRestore("a", "123456")).resolves.toEqual({
      kind: "text",
      text: "It's gone.",
    });
  });

  it("says what the hub was restored to with every sign-in page, until the hub doesn't any more", async () => {
    const hub = createSessionHub(Maple);
    const { session, tabs } = await start(hub);
    hub.signedInUser = undefined;
    hub.answers.set(AskStepOperation, () => jsonAnswer(200, RestoredStep));
    await session.check();
    expect(session.view.value).toEqual({
      kind: "signedOut",
      cause: "ended",
      restoredData: RestoredData,
    });
    hub.answers.delete(AskStepOperation);
    tabs.announce();
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "ended" });
  });

  it("says it at the start, and again after starting over at the code", async () => {
    const hub = createSessionHub();
    hub.secondFactor.isOn = true;
    hub.answers.set(AskStepOperation, () => jsonAnswer(200, RestoredStep));
    const { session } = await start(hub);
    expect(session.view.value).toEqual({ kind: "signedOut", restoredData: RestoredData });
    await session.signIn("maple", "right");
    expect(session.view.value.kind).toBe("signInStep");
    await session.startOver();
    expect(session.view.value).toEqual({ kind: "signedOut", restoredData: RestoredData });
  });

  it.each([{}, { dataFrom: "soon" }, { dataFrom: 7 }, null, "yes"])(
    "says nothing of %j, which can't be read",
    async (restored) => {
      const hub = createSessionHub();
      hub.answers.set(AskStepOperation, () => jsonAnswer(200, { restored }));
      const { session } = await start(hub);
      expect(session.view.value).toEqual({ kind: "signedOut" });
    },
  );
});

describe("setup (AC-2)", () => {
  it("goes on to the second factor of the new admin (m2/second-factor AC-6)", async () => {
    const hub = createSessionHub();
    hub.isSetUp = false;
    const { session } = await start(hub);
    expect(await session.completeSetup("token", "maple", "right")).toBeUndefined();
    expect(hub.requests.at(-1)?.body).toEqual({
      token: "token",
      username: "maple",
      password: "right",
    });
    expect(session.view.value).toEqual({
      kind: "signInStep",
      step: { name: "setup", username: "maple", endsAt: Date.now() + 1_800_000, wait: undefined },
    });
  });

  it("that somebody else finished leads to the sign-in page, which says so", async () => {
    const hub = createSessionHub();
    hub.isSetUp = false;
    const { session } = await start(hub);
    hub.isSetUp = true;
    await session.completeSetup("token", "maple", "right");
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "alreadySetUp" });
  });

  it("that another tab of this browser finished leads into the app", async () => {
    const hub = createSessionHub();
    hub.isSetUp = false;
    const { session } = await start(hub);
    hub.isSetUp = true;
    hub.signedInUser = Maple;
    await session.completeSetup("token", "maple", "right");
    expect(session.view.value).toMatchObject({ kind: "signedIn", user: Maple });
  });

  it("puts what the hub refuses at its field", async () => {
    const hub = createSessionHub();
    hub.isSetUp = false;
    const { session } = await start(hub);
    hub.answers.set(SetupOperation, () =>
      problemAnswer(400, "Bad Request", {
        errors: [{ pointer: "/token", detail: "This setup token is wrong or has expired." }],
      }),
    );
    expect(await session.completeSetup("old", "maple", "right")).toEqual({
      kind: "fields",
      errors: new Map([["token", "This setup token is wrong or has expired."]]),
    });
    expect(session.view.value).toEqual({ kind: "needsSetup" });
  });
});

const textOf = (failure: AttemptFailure | undefined) =>
  failure?.kind === "text" ? failure.text : failure;

describe("a sign-in that fails", () => {
  it.each([
    [
      "with a wrong username or password",
      () => problemAnswer(400, "Bad Request", { detail: "The username or the password is wrong." }),
      { kind: "fields", errors: new Map([["password", "The username or the password is wrong."]]) },
    ],
    [
      "at a busy hub",
      () => problemAnswer(503, "Service Unavailable"),
      { kind: "text", text: "The hub is busy. Try again in a few seconds." },
    ],
    ["without a hub", unreachable, { kind: "text", text: "Couldn't reach the hub." }],
    [
      "at a proxy",
      () => new Response("", { status: 503 }),
      { kind: "text", text: "The hub answered with status 503." },
    ],
  ])("%s says so, and nobody is signed in", async (_, answer, failure) => {
    const hub = createSessionHub();
    const { session, tabs } = await start(hub);
    hub.answers.set(SignInOperation, answer);
    expect(await session.signIn("maple", "wrong")).toEqual(failure);
    expect(session.view.value).toEqual({ kind: "signedOut", cause: undefined });
    expect(tabs.announcements()).toBe(0);
  });

  it("during a wait has its end, and the address if it is one", async () => {
    const hub = createSessionHub();
    const { session } = await start(hub);
    const endsAt = Date.now() + 90_000;
    hub.answers.set(SignInOperation, () => waitAnswer(90, "2001:db8::7"));
    expect(await session.signIn("maple", "right")).toEqual({
      kind: "wait",
      wait: { seconds: 90, endsAt, address: "2001:db8::7", isForCodes: false },
    });
    for (const address of ["evil.example", "192.0.2.1 <b>", "a".repeat(46), "1", undefined]) {
      hub.answers.set(SignInOperation, () => waitAnswer(90, address));
      expect(await session.signIn("maple", "right")).toMatchObject({
        wait: { seconds: 90, address: undefined },
      });
    }
    // A wait that isn't one is any other failure.
    hub.answers.set(SignInOperation, () => waitAnswer(-1, "192.0.2.1"));
    expect(await session.signIn("maple", "right")).toMatchObject({ kind: "text" });
  });
});

describe("signing out (AC-14)", () => {
  it("says that the user is still signed in if the hub didn't do it, and asks", async () => {
    const hub = createSessionHub(Maple);
    const { session, tabs } = await start(hub);
    hub.answers.set(SignOutOperation, unreachable);
    expect(await session.signOut()).toBe("Couldn't reach the hub.");
    expect(session.view.value).toMatchObject({ kind: "signedIn", entry: 1 });
    expect(tabs.announcements()).toBe(0);
    await vi.advanceTimersByTimeAsync(0);
    expect(hub.count(AskOperation)).toBe(2);
  });

  it("is done if the hub did it and only its answer got lost", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    hub.answers.set(SignOutOperation, () => {
      hub.signedInUser = undefined;
      return unreachable();
    });
    await session.signOut();
    await vi.advanceTimersByTimeAsync(0);
    expect(session.view.value.kind).toBe("signedOut");
  });

  it("is done if the session had ended already", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    hub.signedInUser = undefined;
    hub.answers.set(SignOutOperation, unauthorizedAnswer);
    expect(await session.signOut()).toBeUndefined();
    expect(session.view.value).toEqual({ kind: "signedOut", cause: "ended" });
  });
});

describe("changing the password (AC-14)", () => {
  it("sends the current and the new one, and the user stays signed in", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    expect(await session.changePassword("current", "new")).toBeUndefined();
    expect(hub.requests.at(-1)?.body).toEqual({ currentPassword: "current", newPassword: "new" });
    expect(session.view.value).toMatchObject({ kind: "signedIn", entry: 1 });
  });

  it.each([
    ["no answer", unreachable],
    ["a proxy's", () => new Response("", { status: 500 })],
    ["a proxy's 503", () => new Response("", { status: 503 })],
  ])("says that it may have been changed after %s", async (_, answer) => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    hub.answers.set(ChangePasswordOperation, answer);
    expect(textOf(await session.changePassword("current", "new"))).toContain("it may have");
  });

  it("doesn't say so of a hub that is busy, a wait or a wrong password", async () => {
    const hub = createSessionHub(Maple);
    const { session } = await start(hub);
    hub.answers.set(ChangePasswordOperation, () => problemAnswer(503, "Service Unavailable"));
    expect(textOf(await session.changePassword("current", "new"))).toBe(
      "The hub is busy. Try again in a few seconds.",
    );
    hub.answers.set(ChangePasswordOperation, () => waitAnswer(60));
    expect(await session.changePassword("current", "new")).toMatchObject({ kind: "wait" });
    hub.answers.set(ChangePasswordOperation, () =>
      problemAnswer(400, "Bad Request", {
        errors: [{ pointer: "/currentPassword", detail: "This isn't the current password." }],
      }),
    );
    expect(await session.changePassword("current", "new")).toEqual({
      kind: "fields",
      errors: new Map([["currentPassword", "This isn't the current password."]]),
    });
  });
});
