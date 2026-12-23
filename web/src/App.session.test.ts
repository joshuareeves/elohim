import { DOMWrapper, flushPromises } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { keepBundle, keptBundleOf } from "./hosts/enrollment";
import {
  createEnrollmentHub,
  enrollmentSources,
  fakeBundle,
  holdAnswers,
  NewMachineId,
  waitingMachine,
} from "./testing/enrollmentHub";
import { stubResizeObserver, testSources } from "./testing/screenTesting";
import {
  type AppTab,
  AskOperation,
  ChangePasswordOperation,
  createSessionHub,
  heldAnswer,
  jsonAnswer,
  openApp,
  problemAnswer,
  type SessionHub,
  SetupOperation,
  SignInOperation,
  SignOutOperation,
  type StubbedSocket,
  stubWebSocket,
  unreachable,
  waitAnswer,
} from "./testing/sessionHub";
import { Birch, Maple } from "./testing/users";
import { createZoneHub, holdWrites, zoneSources } from "./testing/zoneHub";

// m2/accounts-and-sessions AC-2 (the UI's part), AC-13 and AC-14, with "Settled
// before building task e": the app from the start to the end of a session.

const MinuteMilliseconds = 60_000;
const RightPassword = "a password that is right";

let sockets: StubbedSocket[];
let tab: AppTab;
let hub: SessionHub;

beforeEach(() => {
  vi.useFakeTimers({
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
  stubResizeObserver();
  sockets = stubWebSocket();
  localStorage.clear();
});

afterEach(() => {
  tab.close();
  document.body.innerHTML = "";
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

async function pass(milliseconds: number) {
  await vi.advanceTimersByTimeAsync(milliseconds);
  await flushPromises();
}

async function open(signedInUser = hub.signedInUser, path = "/", sources = testSources()) {
  hub.signedInUser = signedInUser;
  tab = await openApp(hub, path, sources);
}

const heading = () => tab.wrapper.get("h1").text();
const field = (name: string) => tab.wrapper.get<HTMLInputElement>(`input[name=${name}]`);
const submitButton = () => tab.wrapper.get("form button[type=submit]");
const failureText = () => tab.wrapper.get("[data-attempt-failure]").text();
const announcedTexts = () => {
  const texts: string[] = [];
  for (const region of tab.wrapper.findAll("[role=status]"))
    if (region.text() !== "") texts.push(region.text());
  return texts;
};
const hasShell = () => tab.wrapper.find("nav[aria-label=Main]").exists();

function errorOf(name: string): string | undefined {
  if (field(name).attributes("aria-invalid") !== "true") return undefined;
  return tab.wrapper.get(`[id="${field(name).attributes("aria-describedby") ?? ""}"]`).text();
}

async function submit(fieldValues: Record<string, string>) {
  for (const [name, value] of Object.entries(fieldValues)) await field(name).setValue(value);
  await tab.wrapper.get("form").trigger("submit");
  await flushPromises();
}
const signIn = (password = RightPassword) => submit({ username: "maple", password });

/** A button or link of what floats above the page, such as a menu or a dialog. */
function floating(text: string): HTMLElement {
  for (const candidate of document.body.querySelectorAll<HTMLElement>("button, a"))
    if (candidate.textContent.trim() === text) return candidate;
  throw new Error(`nothing says "${text}"`);
}
const accountButton = () => tab.wrapper.get("nav[aria-label=Main] [aria-haspopup=dialog]");
async function chooseInAccountMenu(text: string) {
  await accountButton().trigger("click");
  await flushPromises();
  floating(text).click();
  await flushPromises();
}

describe("without a session (AC-13)", () => {
  beforeEach(() => {
    hub = createSessionHub();
  });

  it.each(["/", "/hosts", "/settings?section=zones", "/account", "/no/such/page"])(
    "shows the sign-in page at %s, and goes on to it",
    async (path) => {
      await open(undefined, path);
      expect(heading()).toBe("Sign in");
      expect(hasShell()).toBe(false);
      expect(document.title).toBe("Sign in · Elohim");
      expect(announcedTexts()).toEqual([]);
      expect(sockets).toEqual([]);

      await signIn();
      const signInRequest = hub.requests.find(({ operation }) => operation === SignInOperation);
      expect(signInRequest?.body).toEqual({ username: "maple", password: RightPassword });
      expect(hasShell()).toBe(true);
      expect(tab.router.currentRoute.value.fullPath).toBe(path);
    },
  );

  it("has a form that password managers know, with the focus on its first field", async () => {
    await open();
    expect(document.activeElement).toBe(field("username").element);
    expect(field("username").attributes()).toMatchObject({
      autocomplete: "username",
      type: "text",
    });
    expect(field("password").attributes()).toMatchObject({
      autocomplete: "current-password",
      type: "password",
    });
    expect(field("password").attributes("maxlength")).toBeUndefined();
    expect(submitButton().text()).toBe("Sign in");
  });

  it("puts the focus on the page's heading after signing in, also on one that comes later", async () => {
    await open(undefined, "/account");
    await signIn();
    expect(document.activeElement).toBe(tab.wrapper.get("h1").element);
    expect(heading()).toBe("Your account");
  });

  it("follows the heading of a page that replaces it as it loads, until the user does something", async () => {
    const enrollmentHub = createEnrollmentHub();
    enrollmentHub.machine = waitingMachine({ displayName: "birch" });
    await open(undefined, `/hosts/${NewMachineId}`, enrollmentSources(enrollmentHub));
    await signIn();
    await pass(0);
    expect(heading()).toBe("birch");
    expect(document.activeElement).toBe(tab.wrapper.get("h1").element);

    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab" }));
    (document.activeElement as HTMLElement).blur();
    await tab.router.push("/account");
    await flushPromises();
    expect(document.activeElement).toBe(document.body);
  });

  it("leaves the focus alone on a page that opens with somebody signed in", async () => {
    await open(Maple, "/account");
    expect(document.activeElement).toBe(document.body);
  });

  it("says what is empty, with the focus there, and sends nothing", async () => {
    await open();
    await submit({ username: "maple" });
    expect(errorOf("password")).toBe("Enter your password.");
    expect(errorOf("username")).toBeUndefined();
    expect(document.activeElement).toBe(field("password").element);
    expect(hub.count(SignInOperation)).toBe(0);
    await field("password").setValue("x");
    expect(errorOf("password")).toBeUndefined();
  });

  it("says that the username or the password is wrong, under the password, which has the focus", async () => {
    await open();
    hub.answers.set(SignInOperation, () => problemAnswer(400, "Bad Request"));
    await signIn("wrong");
    expect(errorOf("password")).toBe("The username or the password is wrong.");
    expect(errorOf("username")).toBeUndefined();
    expect(document.activeElement).toBe(field("password").element);
    expect(field("username").element.value).toBe("maple");

    // With the focus there already, a screen reader wouldn't say it by itself.
    expect(announcedTexts()).toEqual([]);
    await signIn("wrong again");
    expect(announcedTexts()).toEqual(["The username or the password is wrong."]);
  });

  it("says that the hub is busy or can't be reached, keeps what was typed, and lets the user try again", async () => {
    await open();
    hub.answers.set(SignInOperation, () => problemAnswer(503, "Service Unavailable"));
    await signIn();
    expect(failureText()).toBe("The hub is busy. Try again in a few seconds.");
    expect(announcedTexts()).toEqual([failureText()]);
    hub.answers.set(SignInOperation, unreachable);
    await signIn();
    expect(failureText()).toBe("Couldn't reach the hub.");
    expect(field("password").element.value).toBe(RightPassword);
    hub.answers.clear();
    await signIn();
    expect(hasShell()).toBe(true);
  });

  it("sends one sign-in at a time", async () => {
    await open();
    const answer = heldAnswer();
    hub.answers.set(SignInOperation, answer.answer);
    await signIn();
    expect(submitButton().attributes("aria-disabled")).toBe("true");
    await tab.wrapper.get("form").trigger("submit");
    answer.give(jsonAnswer(201, Maple));
    await flushPromises();
    expect(hub.count(SignInOperation)).toBe(1);
    expect(hasShell()).toBe(true);
  });

  it("goes on by itself once another tab signed in", async () => {
    await open(undefined, "/account");
    hub.signedInUser = Maple;
    tab.tabs.announce();
    await flushPromises();
    expect(heading()).toBe("Your account");
  });
});

describe("a sign-in that has to wait (AC-13)", () => {
  beforeEach(async () => {
    hub = createSessionHub();
    await open();
    hub.answers.set(SignInOperation, () => waitAnswer(62, "192.0.2.10"));
    await signIn();
  });

  const waitFor = (duration: string) =>
    `Too many attempts have failed. Try again in ${duration}. The hub sees your address as 192.0.2.10.`;

  it("counts down under the password, and announces only the start and the end", async () => {
    expect(failureText()).toBe(waitFor("1 minute 2 seconds"));
    expect(announcedTexts()).toEqual([waitFor("1 minute 2 seconds")]);
    await pass(1000);
    expect(failureText()).toBe(waitFor("1 minute 1 second"));
    expect(announcedTexts()).toEqual([waitFor("1 minute 2 seconds")]);
    await pass(1000);
    expect(failureText()).toBe(waitFor("1 minute"));
    await pass(59_000);
    expect(failureText()).toBe(waitFor("1 second"));
    await pass(1000);
    expect(failureText()).toBe("You can try again now.");
    expect(announcedTexts()).toEqual(["You can try again now."]);
    // Nothing is sent by itself, and what was typed stays.
    await pass(MinuteMilliseconds / 2);
    expect(hub.count(SignInOperation)).toBe(1);
    expect(field("password").element.value).toBe(RightPassword);
  });

  it("is over at once for a laptop that slept through it", async () => {
    vi.setSystemTime(Date.now() + 10 * MinuteMilliseconds);
    await pass(1000);
    expect(failureText()).toBe("You can try again now.");
  });

  it("doesn't keep the user from trying, with this username or another", async () => {
    expect(submitButton().attributes("aria-disabled")).toBeUndefined();
    await field("username").setValue("birch");
    expect(failureText()).toBe(waitFor("1 minute 2 seconds"));
    hub.answers.clear();
    await tab.wrapper.get("form").trigger("submit");
    await flushPromises();
    expect(
      hub.requests.some(
        ({ body }) => (body as { username?: string } | undefined)?.username === "birch",
      ),
    ).toBe(true);
    expect(hasShell()).toBe(true);
  });

  it("gives way to what the hub says next, a new wait included", async () => {
    await pass(30_000);
    hub.answers.set(SignInOperation, () => waitAnswer(120, "192.0.2.10"));
    await signIn();
    expect(failureText()).toBe(waitFor("2 minutes"));
    await pass(1000);
    expect(failureText()).toBe(waitFor("1 minute 59 seconds"));
    hub.answers.set(SignInOperation, () => problemAnswer(400, "Bad Request"));
    await signIn();
    expect(tab.wrapper.find("[data-attempt-failure]").exists()).toBe(false);
    expect(errorOf("password")).toBe("The username or the password is wrong.");
  });
});

describe("setup (AC-2)", () => {
  const FieldValues = {
    token: "the-setup-token",
    username: "maple",
    password: "fifteen letters",
    repeatPassword: "fifteen letters",
  };

  beforeEach(async () => {
    hub = createSessionHub();
    hub.isSetUp = false;
    await open(undefined, "/hosts");
  });

  it("is all that shows while there are no users, and goes on to the new admin's second factor", async () => {
    expect(heading()).toBe("Set up this hub");
    expect(hasShell()).toBe(false);
    expect(document.activeElement).toBe(field("token").element);
    const page = tab.wrapper.text();
    expect(page).toContain(
      "It's in the hub's log, and valid for an hour. Restarting the hub gives a new one.",
    );
    expect(page).toContain("15 to 128 characters.");
    expect(field("password").attributes("autocomplete")).toBe("new-password");
    expect(field("repeatPassword").attributes("autocomplete")).toBe("new-password");

    await submit(FieldValues);
    const request = hub.requests.find(({ operation }) => operation === SetupOperation);
    expect(request?.body).toEqual({
      token: FieldValues.token,
      username: FieldValues.username,
      password: FieldValues.password,
    });
    // m2/second-factor AC-6: no session yet.
    expect(heading()).toBe("Set up your second factor");
    expect(hasShell()).toBe(false);
    expect(tab.router.currentRoute.value.path).toBe("/hosts");
  });

  it("wants the password twice, and of the right length, before it sends anything", async () => {
    await submit({ ...FieldValues, repeatPassword: "fifteen letterz" });
    expect(errorOf("repeatPassword")).toBe("This isn't the same password.");
    expect(document.activeElement).toBe(field("repeatPassword").element);
    await submit({ ...FieldValues, password: "fourteen signs", repeatPassword: "fourteen signs" });
    expect(errorOf("password")).toBe("Must be at least 15 characters.");
    const tooLong = "x".repeat(129);
    await submit({ ...FieldValues, password: tooLong, repeatPassword: tooLong });
    expect(errorOf("password")).toBe("Must be at most 128 characters.");
    expect(hub.count(SetupOperation)).toBe(0);
  });

  it("puts what the hub refuses at its field", async () => {
    hub.answers.set(SetupOperation, () =>
      problemAnswer(400, "Bad Request", {
        errors: [{ pointer: "/token", detail: "This setup token is wrong or has expired." }],
      }),
    );
    await submit(FieldValues);
    expect(errorOf("token")).toBe("This setup token is wrong or has expired.");
    expect(document.activeElement).toBe(field("token").element);
  });

  it("that was done elsewhere shows the sign-in page, which says so", async () => {
    hub.isSetUp = true;
    await submit(FieldValues);
    expect(heading()).toBe("Sign in");
    const note = tab.wrapper.get("[data-entry-note]").text();
    expect(note).toBe(
      "This hub is set up already. If that wasn't you, somebody else did it, with the setup token from its log.",
    );
    expect(announcedTexts()).toEqual([note]);
  });
});

describe("a hub that can't be reached", () => {
  it("at the start has a page of its own, with the reason and Retry", async () => {
    hub = createSessionHub(Maple);
    hub.answers.set(AskOperation, unreachable);
    await open();
    expect(heading()).toBe("The hub isn't available");
    expect(tab.wrapper.text()).toContain("Couldn't reach the hub.");
    expect(hasShell()).toBe(false);
    hub.answers.clear();
    await tab.wrapper.get("button").trigger("click");
    await flushPromises();
    expect(hasShell()).toBe(true);
  });

  it("later leaves the page as it is", async () => {
    hub = createSessionHub(Maple);
    await open(Maple, "/account");
    await field("newPassword").setValue("typed");
    hub.answers.set(AskOperation, unreachable);
    await pass(5 * MinuteMilliseconds);
    expect(hub.count(AskOperation)).toBe(6);
    expect(field("newPassword").element.value).toBe("typed");
  });

  it("that takes long shows that the app connects, and not before", async () => {
    hub = createSessionHub(Maple);
    const answer = heldAnswer();
    hub.answers.set(AskOperation, answer.answer);
    await open();
    expect(tab.wrapper.find("h1").exists()).toBe(false);
    await pass(1000);
    expect(heading()).toBe("Connecting to the hub…");
    answer.give(jsonAnswer(200, Maple));
    await flushPromises();
    expect(hasShell()).toBe(true);
  });
});

describe("the end of a session while a page is open (AC-13)", () => {
  beforeEach(() => {
    hub = createSessionHub(Maple);
  });

  async function endSession() {
    hub.signedInUser = undefined;
    await tab.session.check();
    await flushPromises();
  }
  const EndedNote = "Your session has ended. Anything that wasn't saved is lost.";

  it("takes the page away, unsaved changes and all, without a question", async () => {
    await open(Maple, "/settings/zones/new", zoneSources(createZoneHub()));
    await tab.wrapper.get("[data-panel=new-zone] input").setValue("Lab");
    expect(tab.wrapper.find("[data-save-bar]").exists()).toBe(true);
    await endSession();
    expect(heading()).toBe("Sign in");
    expect(tab.wrapper.get("[data-entry-note]").text()).toBe(EndedNote);
    expect(announcedTexts()).toEqual([EndedNote]);
    expect(document.body.querySelector("[role=alertdialog]")).toBeNull();
    expect(tab.router.currentRoute.value.path).toBe("/settings/zones/new");
    // Closing the tab asks nothing either.
    expect(window.dispatchEvent(new Event("beforeunload", { cancelable: true }))).toBe(true);

    await signIn();
    expect(heading()).toBe("New zone");
    expect(tab.wrapper.get<HTMLInputElement>("[data-panel=new-zone] input").element.value).toBe("");
  });

  /** The settings section Zones, whose reads the test can follow. */
  async function openZones() {
    const sources = zoneSources(
      createZoneHub([{ id: NewMachineId, name: "Lab", exposed: false, machineCount: 0 }]),
    );
    const fetchOperation = vi.spyOn(sources, "fetchOperation");
    await open(Maple, "/settings?section=zones", sources);
    expect(tab.wrapper.text()).toContain("Lab");
    expect(sockets).toHaveLength(1);
    return fetchOperation;
  }

  it("closes the live channel, and reads nothing any more", async () => {
    const fetchOperation = await openZones();
    const readCount = fetchOperation.mock.calls.length;
    await endSession();
    expect(sockets[0]?.isClosedByPage).toBe(true);
    await pass(10 * MinuteMilliseconds);
    expect(fetchOperation).toHaveBeenCalledTimes(readCount);
    expect(sockets).toHaveLength(1);
    await signIn();
    expect(sockets).toHaveLength(2);
  });

  it("forgets what was read: nothing of it shows to whoever signs in next", async () => {
    const fetchOperation = await openZones();
    await endSession();
    fetchOperation.mockReturnValue(new Promise(() => undefined));
    // At once: what nobody looks at would be gone after five minutes in any case.
    await signIn();
    expect(heading()).toBe("Settings");
    expect(tab.wrapper.text()).not.toContain("Lab");
  });

  it("lets a save that is under way go on, whose answer moves nobody", async () => {
    const zoneHub = createZoneHub();
    const release = holdWrites(zoneHub);
    await open(Maple, "/settings/zones/new", zoneSources(zoneHub));
    await tab.wrapper.get("[data-panel=new-zone] input").setValue("Lab");
    for (const button of tab.wrapper.findAll("[data-save-bar] button"))
      if (button.text() === "Save") await button.trigger("click");
    await endSession();
    expect(heading()).toBe("Sign in");
    release();
    await flushPromises();
    expect(zoneHub.zones).toHaveLength(1);
    expect(tab.router.currentRoute.value.path).toBe("/settings/zones/new");
    expect(heading()).toBe("Sign in");
  });

  it("never aborts a write", async () => {
    await open(Maple, "/account");
    const answer = heldAnswer();
    hub.answers.set(ChangePasswordOperation, answer.answer);
    await submit({
      currentPassword: "the current one",
      newPassword: RightPassword,
      repeatPassword: RightPassword,
    });
    await endSession();
    for (const { operation, signal } of hub.requests)
      if (operation === ChangePasswordOperation) expect(signal.aborted).toBe(false);
    answer.give(new Response(null, { status: 204 }));
    await flushPromises();
    expect(heading()).toBe("Sign in");
  });

  it("takes an open dialog with it, and leaves the sign-in page usable", async () => {
    await open(Maple, "/settings/zones/new", zoneSources(createZoneHub()));
    await tab.wrapper.get("[data-panel=new-zone] input").setValue("Lab");
    const navigation = tab.router.push("/hosts");
    await flushPromises();
    expect(document.body.querySelector("[role=alertdialog]")).not.toBeNull();
    await endSession();
    await navigation;
    await pass(0);
    expect(document.body.querySelector("[role=alertdialog]")).toBeNull();
    expect(document.body.style.pointerEvents).not.toBe("none");
    expect(tab.router.currentRoute.value.path).toBe("/settings/zones/new");
    expect(document.activeElement).toBe(field("username").element);
  });

  async function addHost(enrollmentHub = createEnrollmentHub()) {
    await open(Maple, "/hosts/new", enrollmentSources(enrollmentHub));
    const inputs = tab.wrapper.findAll("[data-panel=add-host] input[type=text]");
    await inputs[0]?.setValue("birch");
    await inputs[1]?.setValue("192.0.2.20");
    for (const button of tab.wrapper.findAll("[data-save-bar] button"))
      if (button.text() === "Save") await button.trigger("click");
    await flushPromises();
  }

  it("takes an install bundle with it", async () => {
    await addHost();
    expect(tab.wrapper.text()).toContain(fakeBundle("linux", 8475).split("\n")[1]);
    await endSession();
    expect(tab.wrapper.text()).not.toContain("ELOHIM_AGENT_TOKEN");
    expect(keptBundleOf(NewMachineId)).toBeUndefined();
    await signIn();
    await pass(0);
    expect(tab.wrapper.text()).not.toContain("ELOHIM_AGENT_TOKEN");
  });

  it("takes a bundle with it that Add host has just kept, before the host's page is there to drop it", async () => {
    await open(Maple, "/hosts/new", enrollmentSources(createEnrollmentHub()));
    keepBundle(
      {
        machineId: NewMachineId,
        bundle: fakeBundle("linux", 8475),
        tokenExpiresAt: Date.now() + MinuteMilliseconds,
      },
      8475,
      "linux",
      false,
    );
    await endSession();
    expect(keptBundleOf(NewMachineId)).toBeUndefined();
  });

  it("keeps no bundle that comes afterwards", async () => {
    const enrollmentHub = createEnrollmentHub();
    const release = holdAnswers(enrollmentHub);
    await addHost(enrollmentHub);
    await endSession();
    release();
    await flushPromises();
    expect(enrollmentHub.machine).toBeDefined();
    expect(keptBundleOf(NewMachineId)).toBeUndefined();
  });

  it("is noticed when the live channel drops", async () => {
    await open(Maple, "/hosts", zoneSources(createZoneHub()));
    expect(sockets).toHaveLength(1);
    hub.signedInUser = undefined;
    sockets[0]?.drop();
    await flushPromises();
    expect(heading()).toBe("Sign in");
  });

  it("with another user signed in in another tab starts the page again as that user, without a question", async () => {
    await open(Maple, "/settings/zones/new", zoneSources(createZoneHub()));
    await tab.wrapper.get("[data-panel=new-zone] input").setValue("Lab");
    hub.signedInUser = { ...Maple, id: Birch.id, username: Birch.username };
    tab.tabs.announce();
    await flushPromises();
    expect(accountButton().text()).toContain("birch");
    expect(heading()).toBe("New zone");
    expect(tab.wrapper.get<HTMLInputElement>("[data-panel=new-zone] input").element.value).toBe("");
  });

  it("with the same user signed in in another tab carries on, what was typed included", async () => {
    await open(Maple, "/settings/zones/new", zoneSources(createZoneHub()));
    await tab.wrapper.get("[data-panel=new-zone] input").setValue("Lab");
    tab.tabs.announce();
    await flushPromises();
    expect(tab.wrapper.get<HTMLInputElement>("[data-panel=new-zone] input").element.value).toBe(
      "Lab",
    );
  });
});

describe("a page that the browser brings back from its memory", () => {
  const isPageHidden = () => document.body.hasAttribute("data-covered");
  const cover = () => {
    const element = document.body.querySelector<HTMLElement>("[data-page-cover]");
    if (element === null) throw new Error("nothing covers the page");
    return new DOMWrapper(element);
  };

  /** Opens the account page with something typed, leaves it, and comes back while the hub's answer is due. */
  async function comeBack() {
    await open(Maple, "/account");
    await field("newPassword").setValue("typed");
    field("newPassword").element.focus();
    window.dispatchEvent(new PageTransitionEvent("pagehide", { persisted: true }));
    await flushPromises();
    expect(isPageHidden()).toBe(true);
    expect(cover().text()).toBe("");
    const answer = heldAnswer();
    hub.answers.set(AskOperation, answer.answer);
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }));
    await flushPromises();
    // As a browser does with what is hidden.
    field("newPassword").element.blur();
    expect(isPageHidden()).toBe(true);
    return answer.give;
  }

  beforeEach(() => {
    hub = createSessionHub(Maple);
  });

  it("shows again as it was for the same user: what was typed, the focus and the tab's title", async () => {
    const give = await comeBack();
    expect(document.title).toBe("Elohim");
    give(jsonAnswer(200, Maple));
    await flushPromises();
    expect(isPageHidden()).toBe(false);
    expect(document.body.querySelector("[data-page-cover]")).toBeNull();
    expect(field("newPassword").element.value).toBe("typed");
    expect(document.activeElement).toBe(field("newPassword").element);
    expect(document.title).toBe("Your account · Elohim");
  });

  it("shows the sign-in page, and never the old one, if nobody is signed in any more", async () => {
    const give = await comeBack();
    give(problemAnswer(401, "Unauthorized"));
    await flushPromises();
    expect(isPageHidden()).toBe(false);
    expect(heading()).toBe("Sign in");
    expect(hasShell()).toBe(false);
    expect(document.activeElement).toBe(field("username").element);
    expect(document.title).toBe("Sign in · Elohim");
  });

  it("says after a second that it connects, then why it can't, and offers Retry", async () => {
    const give = await comeBack();
    await pass(999);
    expect(cover().text()).toBe("");
    await pass(1);
    expect(cover().get("h1").text()).toBe("Connecting to the hub…");
    give(new Response("", { status: 502 }));
    await flushPromises();
    expect(isPageHidden()).toBe(true);
    expect(cover().get("h1").text()).toBe("The hub isn't available");
    expect(cover().text()).toContain("The hub answered with status 502.");
    expect(document.title).toBe("The hub isn't available · Elohim");
    hub.answers.clear();
    await cover().get("button").trigger("click");
    await flushPromises();
    expect(isPageHidden()).toBe(false);
    expect(field("newPassword").element.value).toBe("typed");
    expect(document.title).toBe("Your account · Elohim");
  });
});

describe("the user in the app shell (AC-14)", () => {
  beforeEach(() => {
    hub = createSessionHub(Maple);
  });

  it("shows the name and the role in the rail, and in its menu", async () => {
    await open();
    expect(accountButton().text()).toBe("Account:mapleAdmin");
    expect(accountButton().find("span.sr-only > span").text()).toBe("maple");
    await tab.wrapper.get("button[aria-expanded=false]:not([aria-haspopup])").trigger("click");
    expect(accountButton().find("span.sr-only > span").exists()).toBe(false);

    await accountButton().trigger("click");
    await flushPromises();
    const menu = document.body.querySelector("[role=dialog][aria-label=Account]");
    expect(menu?.textContent).toContain("maple");
    expect(menu?.textContent).toContain("Admin");
    expect(menu?.querySelector("a")?.getAttribute("href")).toBe("/account");
  });

  it("leads to the user's account", async () => {
    await open();
    await chooseInAccountMenu("Your account");
    expect(heading()).toBe("Your account");
    expect(tab.router.currentRoute.value.path).toBe("/account");
    expect(document.title).toBe("Your account · Elohim");
  });

  it("signs out, from the Overview", async () => {
    await open(Maple, "/account");
    await chooseInAccountMenu("Sign out");
    expect(hub.count(SignOutOperation)).toBe(1);
    expect(tab.router.currentRoute.value.path).toBe("/");
    expect(heading()).toBe("Sign in");
    expect(tab.wrapper.get("[data-entry-note]").text()).toBe("You're signed out.");
  });

  it("asks about unsaved changes before it signs out", async () => {
    await open(Maple, "/settings/zones/new", zoneSources(createZoneHub()));
    await tab.wrapper.get("[data-panel=new-zone] input").setValue("Lab");
    await chooseInAccountMenu("Sign out");
    floating("Keep editing").click();
    await pass(0);
    expect(hub.count(SignOutOperation)).toBe(0);
    expect(heading()).toBe("New zone");

    await chooseInAccountMenu("Sign out");
    floating("Discard changes and leave").click();
    await pass(0);
    expect(hub.count(SignOutOperation)).toBe(1);
    expect(heading()).toBe("Sign in");
  });

  it("says that the user is still signed in when the hub can't be reached", async () => {
    await open();
    hub.answers.set(SignOutOperation, unreachable);
    await chooseInAccountMenu("Sign out");
    const banner = () => tab.wrapper.find("[data-banner]");
    expect(banner().text()).toContain("You're still signed in.");
    expect(banner().text()).toContain("Couldn't reach the hub.");
    expect(hasShell()).toBe(true);
    await tab.router.push("/account");
    await flushPromises();
    expect(banner().exists()).toBe(false);
    await chooseInAccountMenu("Sign out");
    hub.answers.clear();
    await banner().get("button").trigger("click");
    await flushPromises();
    expect(heading()).toBe("Sign in");
  });
});

describe("changing the password (AC-14)", () => {
  const FieldValues = {
    currentPassword: "the current one",
    newPassword: RightPassword,
    repeatPassword: RightPassword,
  };
  const ChangedText = "Your password was changed, and your other sessions were signed out.";

  beforeEach(async () => {
    hub = createSessionHub(Maple);
    await open(Maple, "/account");
  });

  it("empties the fields, and says that the other sessions were signed out", async () => {
    await submit(FieldValues);
    expect(hub.requests.at(-1)?.body).toEqual({
      currentPassword: FieldValues.currentPassword,
      newPassword: FieldValues.newPassword,
    });
    for (const name of Object.keys(FieldValues)) expect(field(name).element.value, name).toBe("");
    expect(announcedTexts()).toEqual([ChangedText]);
    expect(hasShell()).toBe(true);
    await field("currentPassword").setValue("x");
    expect(announcedTexts()).toEqual([]);
  });

  it("has the names that password managers go by, and whose password it is", () => {
    expect(field("username").element.value).toBe("maple");
    expect(field("username").attributes()).toMatchObject({ autocomplete: "username" });
    expect(field("currentPassword").attributes("autocomplete")).toBe("current-password");
    expect(field("newPassword").attributes("autocomplete")).toBe("new-password");
    expect(tab.wrapper.find("[data-save-bar]").exists()).toBe(false);
  });

  it("wants the new password twice", async () => {
    await submit({ ...FieldValues, repeatPassword: `${RightPassword}.` });
    expect(errorOf("repeatPassword")).toBe("This isn't the same password.");
    expect(hub.count(ChangePasswordOperation)).toBe(0);
  });

  it("says that it may have been changed when no answer came, and keeps the fields", async () => {
    hub.answers.set(ChangePasswordOperation, unreachable);
    await submit(FieldValues);
    expect(failureText()).toBe(
      "The hub didn't say whether it changed the password, so it may have. If it refuses the current password now, the new one is in place.",
    );
    expect(field("newPassword").element.value).toBe(RightPassword);
    expect(announcedTexts()).not.toContain(ChangedText);
  });

  it("names a wrong current password, and a wait without an address", async () => {
    hub.answers.set(ChangePasswordOperation, () =>
      problemAnswer(400, "Bad Request", {
        errors: [{ pointer: "/currentPassword", detail: "This isn't the current password." }],
      }),
    );
    await submit(FieldValues);
    expect(errorOf("currentPassword")).toBe("This isn't the current password.");
    expect(document.activeElement).toBe(field("currentPassword").element);
    hub.answers.set(ChangePasswordOperation, () => waitAnswer(60));
    await submit(FieldValues);
    expect(failureText()).toBe("Too many attempts have failed. Try again in 1 minute.");
  });
});
