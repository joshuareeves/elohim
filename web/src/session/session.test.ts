import { flushPromises } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { NotFoundError } from "../screens/dataSources";
import {
  AskOperation,
  ChangePasswordOperation,
  createSessionHub,
  heldAnswer,
  jsonAnswer,
  openTab,
  problemAnswer,
  type SessionHub,
  SetupOperation,
  SignInOperation,
  SignOutOperation,
  type TestTab,
  unauthorizedAnswer,
  unreachable,
  waitAnswer,
} from "../testing/sessionHub";
import { Birch, Maple } from "../testing/users";
import type { AttemptFailure } from "./attempts";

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
    await session.signOut();
    expect(tabs.announcements()).toBe(2);
    await session.signIn("maple", "right");
    expect(tabs.announcements()).toBe(3);
  });
});

describe("setup (AC-2)", () => {
  it("signs the new admin in", async () => {
    const hub = createSessionHub();
    hub.isSetUp = false;
    const { session } = await start(hub);
    expect(await session.completeSetup("token", "maple", "right")).toBeUndefined();
    expect(hub.requests.at(-1)?.body).toEqual({
      token: "token",
      username: "maple",
      password: "right",
    });
    expect(session.view.value).toMatchObject({ kind: "signedIn", user: Maple });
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
      wait: { seconds: 90, endsAt, address: "2001:db8::7" },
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
