import { flushPromises } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { stubResizeObserver, testSources } from "./testing/screenTesting";
import {
  type AppTab,
  AskOperation,
  CancelSetupOperation,
  ChooseNewPasswordOperation,
  ConfirmOperation,
  ConfirmSignInSetupOperation,
  createSessionHub,
  EnterCodeOperation,
  heldAnswer,
  jsonAnswer,
  openApp,
  problemAnswer,
  ReadAuthenticatorSetupOperation,
  ReadSecondFactorOperation,
  ReadSignInSetupOperation,
  RenewOperation,
  ReplaceOperation,
  SameAsTemporaryText,
  type SessionHub,
  SignInOperation,
  StartOverOperation,
  stubWebSocket,
  TemporaryPassword,
  testAuthenticatorSetup,
  testNewPasswordStep,
  testRecoveryCodes,
  testSetupStep,
  testSignInStep,
  TurnOffOperation,
  TurnOnOperation,
  unreachable,
  waitAnswer,
  WrongCode,
  WrongCodeText,
  WrongRecoveryCodeText,
} from "./testing/sessionHub";
import { Birch, Maple } from "./testing/users";

// m2/second-factor, the UI's part of AC-1, 3, 4, 6, 7, 9, 10, 11 and 13: the steps after the
// password, the card on the account page, and the banner after a recovery code.

const Code = "123456";
const TypedRecoveryCode = "abcd-efgh";

let tab: AppTab;
let hub: SessionHub;

beforeEach(() => {
  vi.useFakeTimers({
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
  stubResizeObserver();
  stubWebSocket();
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

const heading = () => tab.wrapper.get("h1").text();
const field = (name: string) => tab.wrapper.get<HTMLInputElement>(`input[name=${name}]`);
const hasField = (name: string) => tab.wrapper.find(`input[name=${name}]`).exists();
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

function button(text: string) {
  for (const candidate of tab.wrapper.findAll("button"))
    if (candidate.text() === text) return candidate;
  throw new Error(`no button says "${text}"`);
}
async function press(text: string) {
  await button(text).trigger("click");
  await flushPromises();
}

/** Types into the field, and submits its form. */
async function submit(name: string, value: string) {
  await field(name).setValue(value);
  await field(name).trigger("submit");
  await flushPromises();
}

const lastBodyOf = (operation: string) => {
  const request = hub.requests.findLast((received) => received.operation === operation);
  return request?.body;
};

describe("the step after the password", () => {
  beforeEach(async () => {
    hub = createSessionHub();
    hub.secondFactor = { isOn: true, isRequired: true, recoveryCodesLeft: 7 };
    tab = await openApp(hub, "/account", testSources());
  });

  async function signIn() {
    await field("username").setValue("maple");
    await submit("password", "a password that is right");
  }

  it("asks for the code, says who is signing in, and goes on to the address (AC-1)", async () => {
    await signIn();
    expect(heading()).toBe("Enter a code");
    expect(document.title).toBe("Enter a code · Elohim");
    expect(hasShell()).toBe(false);
    expect(tab.wrapper.get("main").text()).toContain("Signing in as maple");
    expect(document.activeElement).toBe(field("code").element);
    expect(field("code").attributes()).toMatchObject({
      autocomplete: "one-time-code",
      inputmode: "numeric",
      type: "text",
    });

    await submit("code", Code);
    expect(lastBodyOf(EnterCodeOperation)).toEqual({ code: Code });
    expect(heading()).toBe("Your account");
    expect(document.activeElement).toBe(tab.wrapper.get("h1").element);
    expect(tab.wrapper.find("[data-banner]").exists()).toBe(false);
  });

  it("removes the spaces of what was typed", async () => {
    await signIn();
    await submit("code", " 123 456\u00a0");
    expect(lastBodyOf(EnterCodeOperation)).toEqual({ code: Code });
  });

  it("wants a code before it sends anything", async () => {
    await signIn();
    await field("code").trigger("submit");
    await flushPromises();
    expect(errorOf("code")).toBe("Enter the code from your authenticator app.");
    expect(hub.count(EnterCodeOperation)).toBe(0);
  });

  it("says at the field that the code is wrong, and announces it", async () => {
    await signIn();
    await submit("code", WrongCode);
    expect(errorOf("code")).toBe(WrongCodeText);
    expect(document.activeElement).toBe(field("code").element);
    expect(announcedTexts()).toEqual([WrongCodeText]);
  });

  it("has a field of its own for a recovery code, whose error doesn't speak of clocks", async () => {
    await signIn();
    await submit("code", WrongCode);
    await press("Use a recovery code");
    expect(hasField("code")).toBe(false);
    expect(document.activeElement).toBe(field("recoveryCode").element);
    expect(field("recoveryCode").attributes()).toMatchObject({
      autocomplete: "off",
      autocapitalize: "none",
      spellcheck: "false",
    });
    expect(field("recoveryCode").attributes("inputmode")).toBeUndefined();
    expect(errorOf("recoveryCode")).toBeUndefined();

    await submit("recoveryCode", WrongCode);
    expect(errorOf("recoveryCode")).toBe(WrongRecoveryCodeText);
    await press("Use a code from the app");
    expect(document.activeElement).toBe(field("code").element);
    expect(field("code").element.value).toBe("");
    expect(errorOf("code")).toBeUndefined();
  });

  const waitFor = (duration: string) =>
    `Too many codes were wrong. Try again in ${duration}. If you didn't enter them, somebody else may know your password. The hub sees your address as 192.0.2.10.`;

  it("says from the start that a code has to wait, with the address (AC-4)", async () => {
    tab.close();
    hub.unfinishedSignIn = testSignInStep({
      wait: { retryAfterSeconds: 62, isForCodes: true, address: "192.0.2.10" },
    });
    tab = await openApp(hub, "/", testSources());
    expect(failureText()).toBe(waitFor("1 minute 2 seconds"));
    expect(announcedTexts()).toEqual([failureText()]);
    await pass(2000);
    expect(failureText()).toBe(waitFor("1 minute"));

    // The wait is for both kinds, and trying isn't kept from anyone.
    await press("Use a recovery code");
    expect(failureText()).toBe(waitFor("1 minute"));
    hub.unfinishedSignIn = testSignInStep();
    await pass(60_000);
    expect(failureText()).toBe("You can try again now.");
    await press("Use a code from the app");
    expect(tab.wrapper.find("[data-attempt-failure]").exists()).toBe(false);
  });

  it("follows a wait that another tab's codes begin, change or end (AC-4)", async () => {
    await signIn();
    await field("code").setValue("123");
    const askAgain = async (wait?: { retryAfterSeconds: number; isForCodes: boolean }) => {
      hub.unfinishedSignIn = testSignInStep({ wait });
      await tab.session.check();
      await flushPromises();
    };
    const codesWait = (minutes: string) =>
      `Too many codes were wrong. Try again in ${minutes}. If you didn't enter them, somebody else may know your password.`;
    await askAgain();
    expect(tab.wrapper.find("[data-attempt-failure]").exists()).toBe(false);
    await askAgain({ retryAfterSeconds: 120, isForCodes: true });
    expect(failureText()).toBe(codesWait("2 minutes"));
    expect(announcedTexts()).toEqual([codesWait("2 minutes")]);

    // The same one isn't said again.
    await pass(30_500);
    await askAgain({ retryAfterSeconds: 90, isForCodes: true });
    expect(announcedTexts()).toEqual([codesWait("2 minutes")]);
    await askAgain({ retryAfterSeconds: 240, isForCodes: true });
    expect(announcedTexts()).toEqual([codesWait("4 minutes")]);
    await askAgain({ retryAfterSeconds: 60, isForCodes: true });
    expect(failureText()).toBe(codesWait("1 minute"));
    await askAgain({ retryAfterSeconds: 60, isForCodes: false });
    expect(failureText()).toBe("Too many attempts have failed. Try again in 1 minute.");
    await askAgain();
    expect(failureText()).toBe("You can try again now.");
    await askAgain({ retryAfterSeconds: 60, isForCodes: true });
    expect(failureText()).toBe(codesWait("1 minute"));
    expect(field("code").element.value).toBe("123");
  });

  it("says that a code has to wait once one ran into it, also for the other kind", async () => {
    await signIn();
    hub.answers.set(EnterCodeOperation, () => waitAnswer(60, "192.0.2.10", true));
    await submit("code", Code);
    expect(failureText()).toBe(waitFor("1 minute"));
    await press("Use a recovery code");
    expect(failureText()).toBe(waitFor("1 minute"));
  });

  it("doesn't blame wrong codes for a wait of the address", async () => {
    await signIn();
    hub.answers.set(EnterCodeOperation, () => waitAnswer(60, "192.0.2.10"));
    await submit("code", Code);
    expect(failureText()).toBe(
      "Too many attempts have failed. Try again in 1 minute. The hub sees your address as 192.0.2.10.",
    );
  });

  it("goes back to the password with a note when the time is over (AC-3)", async () => {
    await signIn();
    await field("code").setValue("123");
    // The fake hub's time doesn't run, so it mustn't be asked for the step again.
    hub.answers.set(AskOperation, unreachable);
    await pass(300_000);
    expect(heading()).toBe("Sign in");
    const note = tab.wrapper.get("[data-entry-note]").text();
    expect(note).toBe("The time to enter a code is over. Sign in with your password again.");
    expect(announcedTexts()).toEqual([note]);
    expect(document.activeElement).toBe(field("username").element);
  });

  it("goes back to the password with Start over, without a note", async () => {
    await signIn();
    await press("Start over");
    expect(hub.count(StartOverOperation)).toBe(1);
    expect(heading()).toBe("Sign in");
    expect(tab.wrapper.find("[data-entry-note]").exists()).toBe(false);
    expect(document.activeElement).toBe(field("username").element);
  });

  it("says why when starting over fails, and stays", async () => {
    await signIn();
    hub.answers.set(StartOverOperation, unreachable);
    await press("Start over");
    expect(heading()).toBe("Enter a code");
    expect(announcedTexts()).toEqual(["Couldn't start over. Couldn't reach the hub."]);
  });

  it("follows what another tab does, with a note where the step ended", async () => {
    hub.unfinishedSignIn = testSignInStep();
    tab.tabs.announce();
    await flushPromises();
    expect(heading()).toBe("Enter a code");
    hub.unfinishedSignIn = undefined;
    tab.tabs.announce();
    await flushPromises();
    expect(heading()).toBe("Sign in");
    expect(tab.wrapper.get("[data-entry-note]").text()).toBe(
      "That sign-in has ended. Sign in with your password again.",
    );
  });

  it("keeps what was typed while the same user signs in, and not for another", async () => {
    await signIn();
    await field("code").setValue("123");
    await tab.session.check();
    await flushPromises();
    expect(field("code").element.value).toBe("123");
    hub.unfinishedSignIn = testSignInStep({ username: "birch" });
    tab.tabs.announce();
    await flushPromises();
    expect(tab.wrapper.get("main").text()).toContain("Signing in as birch");
    expect(field("code").element.value).toBe("");
  });
});

describe("setting the second factor up while signing in (AC-6, AC-7)", () => {
  const { key: shownKey } = testAuthenticatorSetup();
  const shownText = () => tab.wrapper.get("main").text();
  const hasSetup = () => tab.wrapper.find("[data-authenticator-key]").exists();

  beforeEach(async () => {
    hub = createSessionHub();
    hub.secondFactor.isRequired = true;
    tab = await openApp(hub, "/hosts", testSources());
    await field("username").setValue("maple");
    await submit("password", "a password that is right");
  });

  /** Reloads the page: only what the hub has is there afterwards. */
  async function reload() {
    tab.close();
    tab = await openApp(hub, "/hosts", testSources());
  }

  it("shows the QR code, the key and the field, in place of the app", async () => {
    expect(heading()).toBe("Set up your second factor");
    expect(document.title).toBe("Set up your second factor · Elohim");
    expect(document.activeElement).toBe(tab.wrapper.get("h1").element);
    expect(hasShell()).toBe(false);
    expect(shownText()).toContain("Signing in as maple");
    expect(shownText()).toContain("Your role needs a second factor.");
    expect(tab.wrapper.find("svg[aria-label='QR code for your authenticator app']").exists()).toBe(
      true,
    );
    expect(tab.wrapper.get("[data-authenticator-key]").text()).toBe(shownKey);

    // The same after a reload (AC-3).
    await reload();
    expect(heading()).toBe("Set up your second factor");
    expect(tab.wrapper.get("[data-authenticator-key]").text()).toBe(shownKey);
  });

  it("then shows the recovery codes, once, and Continue leads into the app", async () => {
    await submit("code", " 123 456");
    expect(lastBodyOf(ConfirmSignInSetupOperation)).toEqual({ code: Code });
    expect(heading()).toBe("Save your recovery codes");
    expect(document.activeElement).toBe(tab.wrapper.get("h1").element);
    expect(hasShell()).toBe(false);
    expect(tab.wrapper.get("pre").text()).toBe(testRecoveryCodes().join("\n"));
    expect(shownText()).toContain("They won't be shown again.");
    expect(hasSetup()).toBe(false);
    // Changing tabs to save them has the hub asked, which leaves them there.
    document.dispatchEvent(new Event("visibilitychange"));
    await flushPromises();
    expect(tab.wrapper.find("pre").exists()).toBe(true);

    await press("Continue");
    expect(hasShell()).toBe(true);
    expect(tab.router.currentRoute.value.path).toBe("/hosts");
    expect(document.activeElement).toBe(tab.wrapper.get("h1").element);
    expect(tab.wrapper.find("[data-banner]").exists()).toBe(false);
    for (const code of testRecoveryCodes()) expect(document.body.innerHTML).not.toContain(code);
  });

  it("has them no more after a reload, which leads into the app", async () => {
    await submit("code", Code);
    await reload();
    expect(hasShell()).toBe(true);
    expect(tab.wrapper.find("pre").exists()).toBe(false);
  });

  it("says at the field that the first code is wrong, and stays", async () => {
    await submit("code", WrongCode);
    expect(errorOf("code")).toBe(WrongCodeText);
    expect(hasSetup()).toBe(true);
  });

  it("shows a wait of the address from the start, and follows it (AC-4)", async () => {
    const wait = (retryAfterSeconds: number) => ({
      retryAfterSeconds,
      isForCodes: false,
      address: "192.0.2.10",
    });
    hub.unfinishedSignIn = testSetupStep({ wait: wait(60) });
    await reload();
    expect(failureText()).toBe(
      "Too many attempts have failed. Try again in 1 minute. The hub sees your address as 192.0.2.10.",
    );
    hub.unfinishedSignIn = testSetupStep();
    await tab.session.check();
    await flushPromises();
    expect(failureText()).toBe("You can try again now.");
    hub.answers.set(ConfirmSignInSetupOperation, () => waitAnswer(120, "192.0.2.10"));
    await submit("code", Code);
    expect(failureText()).toContain("Try again in 2 minutes.");
  });

  it("goes back to the password with a note when the time is over (AC-3)", async () => {
    // The fake hub's time doesn't run, so it mustn't be asked for the step again.
    hub.answers.set(AskOperation, unreachable);
    await pass(1_800_000);
    expect(heading()).toBe("Sign in");
    const note = tab.wrapper.get("[data-entry-note]").text();
    expect(note).toBe(
      "The time to set up your second factor is over. Sign in with your password again.",
    );
    expect(announcedTexts()).toEqual([note]);
    expect(document.body.innerHTML).not.toContain(shownKey.slice(0, 4));
  });

  it("goes back to the password with Start over", async () => {
    await press("Start over");
    expect(hub.count(StartOverOperation)).toBe(1);
    expect(heading()).toBe("Sign in");
  });

  it("shows the secret of the sign-in that another tab has begun meanwhile", async () => {
    await field("code").setValue("123");
    await tab.session.check();
    await flushPromises();
    expect(field("code").element.value).toBe("123");

    const newKey = "HGFEDCBA".repeat(4);
    hub.answers.set(ReadSignInSetupOperation, () =>
      jsonAnswer(200, { ...testAuthenticatorSetup(), key: newKey }),
    );
    tab.tabs.announce();
    await flushPromises();
    expect(tab.wrapper.get("[data-authenticator-key]").text()).toBe(newKey);
    expect(field("code").element.value).toBe("");
  });

  it("goes into the app when another tab completes it, without the recovery codes", async () => {
    hub.unfinishedSignIn = undefined;
    hub.signedInUser = Maple;
    tab.tabs.announce();
    await flushPromises();
    expect(hasShell()).toBe(true);
    expect(tab.wrapper.find("[data-banner]").exists()).toBe(false);
  });

  it("goes on to the code when another tab has got there, whose 409 says so", async () => {
    hub.unfinishedSignIn = testSignInStep();
    await submit("code", Code);
    expect(heading()).toBe("Enter a code");
    expect(field("code").element.value).toBe("");
    expect(document.activeElement).toBe(field("code").element);
  });

  it("says why the QR code can't be loaded, and tries again", async () => {
    hub.answers.set(ReadSignInSetupOperation, unreachable);
    await reload();
    const text = "Couldn't load the QR code. Couldn't reach the hub.";
    expect(tab.wrapper.get("[data-setup-failure]").text()).toBe(text);
    expect(announcedTexts()).toEqual([text]);
    expect(hasField("code")).toBe(false);
    hub.answers.clear();
    await press("Retry");
    expect(hasSetup()).toBe(true);
    expect(document.activeElement).toBe(field("code").element);
    expect(announcedTexts()).toEqual([]);

    // One that shows stays.
    hub.answers.set(ReadSignInSetupOperation, unreachable);
    await tab.session.check();
    await flushPromises();
    expect(hasSetup()).toBe(true);
    expect(announcedTexts()).toEqual([]);
  });

  describe("if the answer with the recovery codes doesn't arrive", () => {
    it("says so in the app, with the way to new ones", async () => {
      hub.answers.set(ConfirmSignInSetupOperation, () => {
        hub.unfinishedSignIn = undefined;
        hub.signedInUser = Maple;
        return unreachable();
      });
      await submit("code", Code);
      expect(hasShell()).toBe(true);
      const banner = tab.wrapper.get("[data-banner]");
      expect(banner.text()).toContain(
        "Your second factor is on, but your recovery codes couldn't be shown.",
      );
      expect(banner.text()).toContain("Make new recovery codes on your account page.");
      expect(banner.get("a").attributes("href")).toBe("/account");
      expect(announcedTexts().join()).toContain("couldn't be shown");
    });

    it("says so on the sign-in page, if the sign-in went with it", async () => {
      hub.answers.set(ConfirmSignInSetupOperation, () => {
        hub.unfinishedSignIn = undefined;
        return unreachable();
      });
      await submit("code", Code);
      expect(heading()).toBe("Sign in");
      expect(tab.wrapper.get("[data-entry-note]").text()).toBe(
        "The hub's answer got lost, so your second factor may be on. Sign in with your password again. If you're asked for a code, make new recovery codes on your account page afterwards: the first ones can't be shown again.",
      );
    });

    it("says so above the button while the hub can't be reached", async () => {
      for (const operation of [ConfirmSignInSetupOperation, AskOperation])
        hub.answers.set(operation, unreachable);
      await submit("code", Code);
      expect(failureText()).toBe(
        "The hub's answer got lost, so your second factor may be on. If it is, make new recovery codes on your account page once you're signed in: the first ones can't be shown again.",
      );
    });
  });
});

describe("choosing a new password while signing in (AC-3, AC-6, AC-13)", () => {
  const ChosenPassword = "a password of the user's own";
  const ReasonText = "You signed in with a temporary password. Choose a new one to go on.";
  const LostText =
    "The hub didn't say whether it saved the new password. If the temporary one is refused now, the new one is in place.";
  const noteText = () => tab.wrapper.get("[data-entry-note]").text();

  async function openAt(step = testNewPasswordStep()) {
    hub = createSessionHub();
    hub.hasTemporaryPassword = true;
    hub.unfinishedSignIn = step;
    tab = await openApp(hub, "/hosts", testSources());
  }

  /** Types the password twice, the second time as `repeatedPassword`, and submits it. */
  async function choose(newPassword: string, repeatedPassword = newPassword) {
    await field("newPassword").setValue(newPassword);
    await submit("repeatPassword", repeatedPassword);
  }

  it("says why and who, takes the password twice, and goes on to the address", async () => {
    await openAt();
    expect(heading()).toBe("Choose a new password");
    expect(document.title).toBe("Choose a new password · Elohim");
    expect(hasShell()).toBe(false);
    expect(tab.wrapper.get("main").text()).toContain("Signing in as maple");
    expect(noteText()).toBe(ReasonText);
    expect(announcedTexts()).toEqual([ReasonText]);
    expect(document.activeElement).toBe(field("newPassword").element);
    for (const name of ["newPassword", "repeatPassword"]) {
      expect(field(name).attributes()).toMatchObject({
        type: "password",
        autocomplete: "new-password",
      });
    }
    expect(field("username").element.value).toBe("maple");
    expect(field("username").attributes("hidden")).toBeDefined();
    expect(tab.wrapper.get("main").text()).toContain("15 to 128 characters.");

    await choose(ChosenPassword);
    expect(lastBodyOf(ChooseNewPasswordOperation)).toEqual({ newPassword: ChosenPassword });
    expect(hasShell()).toBe(true);
    expect(tab.router.currentRoute.value.path).toBe("/hosts");
  });

  it("says at the field what is wrong, and stays", async () => {
    await openAt();
    await choose("too short");
    expect(errorOf("newPassword")).toBe("Must be at least 15 characters.");
    await choose(ChosenPassword, "another password");
    expect(errorOf("repeatPassword")).toBe("This isn't the same password.");
    expect(hub.count(ChooseNewPasswordOperation)).toBe(0);
    await choose(TemporaryPassword);
    expect(errorOf("newPassword")).toBe(SameAsTemporaryText);
    expect(document.activeElement).toBe(field("newPassword").element);
  });

  it("is there again after a reload, and gone with Start over", async () => {
    await openAt();
    tab.close();
    tab = await openApp(hub, "/hosts", testSources());
    expect(heading()).toBe("Choose a new password");
    await press("Start over");
    expect(hub.count(StartOverOperation)).toBe(1);
    expect(heading()).toBe("Sign in");
    expect(tab.wrapper.find("[data-entry-note]").exists()).toBe(false);
  });

  it.each([
    [
      testSignInStep({ passwordKind: "temporary" }),
      "The time to enter a code is over. Sign in with the temporary password again. It works for one hour after it was made.",
    ],
    [
      testNewPasswordStep(),
      "The time to choose a new password is over. Sign in with the temporary password again. It works for one hour after it was made.",
    ],
    [
      testSetupStep({ passwordKind: "new" }),
      "The time to set up your second factor is over. Sign in with your new password.",
    ],
  ])("says which password to use when the time for %o is over", async (step, note) => {
    await openAt(step);
    // The fake hub's time doesn't run, so it mustn't be asked for the step again.
    hub.answers.set(AskOperation, unreachable);
    await pass(step.remainingSeconds * 1000);
    expect(heading()).toBe("Sign in");
    expect(noteText()).toBe(note);
    expect(announcedTexts()).toEqual([note]);
  });

  it("says above the button, or on the sign-in page, that the answer got lost", async () => {
    await openAt();
    for (const operation of [ChooseNewPasswordOperation, AskOperation])
      hub.answers.set(operation, unreachable);
    await choose(ChosenPassword);
    expect(failureText()).toBe(LostText);
    expect(field("newPassword").element.value).toBe(ChosenPassword);
    hub.unfinishedSignIn = undefined;
    hub.answers.clear();
    await tab.session.check();
    await flushPromises();
    expect(heading()).toBe("Sign in");
    expect(noteText()).toBe(LostText);
  });
});

describe("the banner after a sign-in with a recovery code (AC-11)", () => {
  async function signInWithRecoveryCode(recoveryCodesLeft: number) {
    hub = createSessionHub();
    hub.secondFactor = { isOn: true, isRequired: true, recoveryCodesLeft };
    hub.unfinishedSignIn = testSignInStep();
    tab = await openApp(hub, "/", testSources());
    await press("Use a recovery code");
    await submit("recoveryCode", TypedRecoveryCode);
    expect(lastBodyOf(EnterCodeOperation)).toEqual({ recoveryCode: TypedRecoveryCode });
  }
  const banner = () => tab.wrapper.find("[data-banner]");

  it("says how many are left, leads to the account page, and stays until it's dismissed", async () => {
    await signInWithRecoveryCode(8);
    expect(banner().text()).toContain("You signed in with a recovery code, which left you with 7.");
    expect(banner().text()).toContain(
      "If you no longer have your authenticator app, replace the authenticator.",
    );
    expect(banner().classes()).toContain("bg-card");
    expect(announcedTexts().join()).toContain("which left you with 7");
    expect(banner().get("a").attributes("href")).toBe("/account");
    await tab.router.push("/account");
    await flushPromises();
    expect(banner().exists()).toBe(true);

    // After signing in the heading gets the focus until the user does something.
    window.dispatchEvent(new Event("pointerdown"));
    await press("Dismiss");
    expect(banner().exists()).toBe(false);
    expect(document.activeElement).toBe(tab.wrapper.get("main").element);
  });

  it("comes too when a new password had to follow the code", async () => {
    hub = createSessionHub();
    hub.secondFactor = { isOn: true, isRequired: true, recoveryCodesLeft: 8 };
    hub.hasTemporaryPassword = true;
    hub.unfinishedSignIn = testSignInStep({ passwordKind: "temporary" });
    tab = await openApp(hub, "/", testSources());
    await press("Use a recovery code");
    await submit("recoveryCode", TypedRecoveryCode);
    expect(heading()).toBe("Choose a new password");
    expect(banner().exists()).toBe(false);
    await field("newPassword").setValue("a password of the user's own");
    await submit("repeatPassword", "a password of the user's own");
    expect(banner().text()).toContain("You signed in with a recovery code, which left you with 7.");
  });

  it("says so of the last one", async () => {
    await signInWithRecoveryCode(1);
    expect(banner().text()).toContain("You signed in with your last recovery code.");
  });

  it("is gone after a reload", async () => {
    await signInWithRecoveryCode(8);
    tab.close();
    tab = await openApp(hub, "/", testSources());
    expect(hasShell()).toBe(true);
    expect(banner().exists()).toBe(false);
  });
});

describe("the second factor on the account page", () => {
  const card = () => tab.wrapper.get("[data-second-factor]");
  const stepHeading = () => card().get("h3");
  const changeNote = () => card().get("[data-change-note]").text();
  const { key: shownKey } = testAuthenticatorSetup();

  async function open(state: Partial<SessionHub["secondFactor"]> = {}, user = Birch) {
    hub = createSessionHub(user);
    hub.secondFactor = { isOn: false, isRequired: false, recoveryCodesLeft: 0, ...state };
    tab = await openApp(hub, "/account", testSources());
  }
  const openWithOneOn = (recoveryCodesLeft = 10) => open({ isOn: true, recoveryCodesLeft });

  /** Reloads the page: only what the hub has is there afterwards. */
  async function reload() {
    tab.close();
    tab = await openApp(hub, "/account", testSources());
  }

  describe("says how it stands (AC-11)", () => {
    it("off, with only the offer to turn it on", async () => {
      await open();
      expect(stepHeading().text()).toBe("Your second factor is off");
      expect(card().findAll("button")).toHaveLength(1);
      expect(card().text()).toContain("Needs your current password and an authenticator app.");
      expect(card().text()).not.toContain("recovery codes left");
      // Nothing of a page that was opened takes the focus.
      expect(document.activeElement).toBe(document.body);
    });

    it.each([
      [10, "You have 10 recovery codes left."],
      [4, "You have 4 recovery codes left."],
      [3, "You have only 3 recovery codes left. Make new ones before you run out."],
      [1, "You have only 1 recovery code left. Make new ones before you run out."],
      [
        0,
        "You have no recovery codes left. Make new ones: without them you can't sign in if you lose your authenticator app.",
      ],
    ])("on, with %i recovery codes left, in words and without a color", async (count, text) => {
      await openWithOneOn(count);
      expect(stepHeading().text()).toBe("Your second factor is on");
      const line = card().get("[data-recovery-codes-left]");
      expect(line.text()).toBe(text);
      expect(line.attributes("class")).toBeUndefined();
    });

    it("with the reason why it can't be turned off, by what the hub says and not by the role (AC-9)", async () => {
      await open({ isOn: true, isRequired: true, recoveryCodesLeft: 10 }, Birch);
      expect(button("Turn off the second factor").attributes("aria-disabled")).toBe("true");
      expect(card().text()).toContain(
        "Your role needs a second factor, so you can only replace it.",
      );
      await press("Turn off the second factor");
      expect(hasField("code")).toBe(false);
      tab.close();
      await open({ isOn: true, isRequired: false, recoveryCodesLeft: 10 }, Maple);
      expect(button("Turn off the second factor").attributes("aria-disabled")).toBeUndefined();
    });

    it.each([ReadSecondFactorOperation, ReadAuthenticatorSetupOperation])(
      "or why it can't, with Retry (%s)",
      async (operation) => {
        await open();
        hub.answers.set(operation, unreachable);
        await reload();
        expect(card().text()).toContain("Couldn't load. Couldn't reach the hub.");
        hub.answers.clear();
        await press("Retry");
        expect(stepHeading().text()).toBe("Your second factor is off");
        expect(document.activeElement).toBe(stepHeading().element);
      },
    );
  });

  describe("turning it on (AC-7, AC-9)", () => {
    beforeEach(() => open());

    async function enterPassword() {
      await press("Turn on the second factor");
      await card().get("input[name=currentPassword]").setValue("the current one");
      await card().get("form").trigger("submit");
      await flushPromises();
    }

    it("asks for the password, then shows the QR code and the key, then the recovery codes", async () => {
      await press("Turn on the second factor");
      const password = card().get<HTMLInputElement>("input[name=currentPassword]");
      expect(document.activeElement).toBe(password.element);
      expect(password.attributes("autocomplete")).toBe("current-password");
      expect(card().get<HTMLInputElement>("input[name=username]").element.value).toBe("birch");
      expect(card().find("svg[role=img]").exists()).toBe(false);
      await password.setValue("the current one");
      await password.trigger("submit");
      await flushPromises();
      expect(lastBodyOf(TurnOnOperation)).toEqual({ currentPassword: "the current one" });

      expect(stepHeading().text()).toBe("Scan the QR code");
      expect(document.activeElement).toBe(stepHeading().element);
      expect(card().get("svg[role=img]").attributes("aria-label")).toBe(
        "QR code for your authenticator app",
      );
      const key = card().get("[data-authenticator-key]");
      expect(key.text()).toBe(shownKey);
      const groups: string[] = [];
      for (const group of key.findAll("span")) groups.push(group.text());
      expect(groups).toEqual(shownKey.match(/.{4}/g));
      expect(card().text()).toContain("The entry in the app is called Elohim, maple.");

      await submit("code", "123 456");
      expect(lastBodyOf(ConfirmOperation)).toEqual({ code: Code });
      expect(stepHeading().text()).toBe("Save your recovery codes");
      expect(document.activeElement).toBe(stepHeading().element);
      expect(card().text()).toContain(
        "Your second factor is on, and your other sessions were signed out.",
      );
      expect(card().get("pre").text()).toBe(testRecoveryCodes().join("\n"));
      expect(card().text()).toContain(
        "They won't be shown again. If you lose them, you have to make new ones.",
      );
      expect(card().find("input").exists()).toBe(false);
      expect(card().find("[data-authenticator-key]").exists()).toBe(false);

      await press("Continue");
      expect(stepHeading().text()).toBe("Your second factor is on");
      expect(document.activeElement).toBe(stepHeading().element);
      expect(card().text()).toContain("You have 10 recovery codes left.");
      expect(card().text()).not.toContain(testRecoveryCodes()[0]);
    });

    it("says at the password that it's wrong, and starts nothing", async () => {
      hub.answers.set(TurnOnOperation, () =>
        problemAnswer(400, "Bad Request", {
          errors: [{ pointer: "/currentPassword", detail: "This isn't the current password." }],
        }),
      );
      await enterPassword();
      const password = card().get("input[name=currentPassword]");
      expect(password.attributes("aria-invalid")).toBe("true");
      expect(card().text()).toContain("This isn't the current password.");
      expect(hub.count(ConfirmOperation)).toBe(0);
    });

    it("shows the same setup after a reload, and nothing takes the focus then", async () => {
      await enterPassword();
      await reload();
      expect(stepHeading().text()).toBe("Scan the QR code");
      expect(card().get("[data-authenticator-key]").text()).toBe(shownKey);
      expect(document.activeElement).toBe(document.body);
      await submit("code", Code);
      expect(stepHeading().text()).toBe("Save your recovery codes");
    });

    it("stays at the setup after a wrong first code", async () => {
      await enterPassword();
      await submit("code", WrongCode);
      expect(errorOf("code")).toBe(WrongCodeText);
      expect(card().find("[data-authenticator-key]").exists()).toBe(true);
    });

    it("takes the key away when the time for it is over, and says so", async () => {
      await enterPassword();
      await pass(1_799_999);
      expect(card().find("[data-authenticator-key]").exists()).toBe(true);
      await pass(1);
      expect(card().find("[data-authenticator-key]").exists()).toBe(false);
      expect(changeNote()).toBe("The time to set up the authenticator is over. Start again.");
      expect(stepHeading().text()).toBe("Your second factor is off");
    });

    it("says what the hub does if it has no setup any more", async () => {
      await enterPassword();
      hub.authenticatorSetup = undefined;
      const detail = "No authenticator is being set up, or the time for it is over. Start again.";
      hub.answers.set(ConfirmOperation, () => problemAnswer(409, "Conflict", { detail }));
      await submit("code", Code);
      expect(changeNote()).toBe(detail);
      expect(stepHeading().text()).toBe("Your second factor is off");
    });

    it("keeps the recovery codes on the screen until Continue, whatever is read meanwhile", async () => {
      await enterPassword();
      hub.answers.set(ReadSecondFactorOperation, unreachable);
      await submit("code", Code);
      document.dispatchEvent(new Event("visibilitychange"));
      window.dispatchEvent(new Event("focus"));
      await pass(10 * 60_000);
      expect(card().get("pre").text()).toBe(testRecoveryCodes().join("\n"));
      await press("Continue");
      expect(card().text()).toContain("Couldn't load.");
      hub.answers.clear();
      await press("Retry");
      expect(stepHeading().text()).toBe("Your second factor is on");
    });

    it("loses the recovery codes with the session, and with the page without a question", async () => {
      await enterPassword();
      await submit("code", Code);
      hub.signedInUser = undefined;
      await tab.session.check();
      await flushPromises();
      expect(heading()).toBe("Sign in");
      expect(document.body.textContent).not.toContain(testRecoveryCodes()[0]);

      tab.close();
      await open();
      await enterPassword();
      await submit("code", Code);
      await tab.router.push("/hosts");
      await flushPromises();
      expect(document.body.querySelector("[role=alertdialog]")).toBeNull();
      await tab.router.push("/account");
      await flushPromises();
      expect(stepHeading().text()).toBe("Your second factor is on");
    });

    it("says what may have happened if the answer with the codes doesn't arrive", async () => {
      await enterPassword();
      hub.answers.set(ConfirmOperation, () => {
        hub.secondFactor = { isOn: true, isRequired: false, recoveryCodesLeft: 10 };
        hub.authenticatorSetup = undefined;
        return unreachable();
      });
      await submit("code", Code);
      expect(changeNote()).toBe(
        "The hub's answer got lost, so your second factor may be on. If it is, make new recovery codes here: the first ones can't be shown again.",
      );
      expect(announcedTexts()).toEqual([changeNote()]);
      expect(stepHeading().text()).toBe("Your second factor is on");
      expect(document.activeElement).toBe(stepHeading().element);
      await press("Make new recovery codes");
      expect(changeNote()).toBe("");
    });

    it("is given up with Cancel, in the hub too, whose answer it waits for", async () => {
      await enterPassword();
      const answer = heldAnswer();
      hub.answers.set(CancelSetupOperation, answer.answer);
      await press("Cancel");
      await press("Cancel");
      expect(hub.count(CancelSetupOperation)).toBe(1);
      expect(stepHeading().text()).toBe("Scan the QR code");
      expect(button("Cancel").attributes("aria-disabled")).toBe("true");
      expect(card().text()).toContain("Ending the setup…");
      hub.authenticatorSetup = undefined;
      answer.give(new Response(null, { status: 204 }));
      await flushPromises();
      expect(card().find("[data-authenticator-key]").exists()).toBe(false);
      expect(stepHeading().text()).toBe("Your second factor is off");
      expect(document.activeElement).toBe(stepHeading().element);
      expect(changeNote()).toBe("");
    });

    it("stays at the setup if Cancel doesn't reach the hub, and says so", async () => {
      await enterPassword();
      hub.answers.set(CancelSetupOperation, unreachable);
      await press("Cancel");
      expect(stepHeading().text()).toBe("Scan the QR code");
      const text = "Couldn't end the setup, so it may still be open. Couldn't reach the hub.";
      expect(changeNote()).toBe(text);
      expect(announcedTexts()).toEqual([text]);
      hub.answers.clear();
      await press("Cancel");
      expect(changeNote()).toBe("");
      expect(stepHeading().text()).toBe("Your second factor is off");
      await reload();
      expect(stepHeading().text()).toBe("Your second factor is off");
    });

    it("shows the recovery codes if the first code was faster than Cancel", async () => {
      await enterPassword();
      const answer = heldAnswer();
      hub.answers.set(CancelSetupOperation, answer.answer);
      await press("Cancel");
      await submit("code", Code);
      answer.give(new Response(null, { status: 204 }));
      await flushPromises();
      expect(card().get("pre").text()).toBe(testRecoveryCodes().join("\n"));
    });

    it("shows how it stands after Cancel, if another tab was faster", async () => {
      await enterPassword();
      hub.authenticatorSetup = undefined;
      hub.secondFactor = { isOn: true, isRequired: false, recoveryCodesLeft: 10 };
      await press("Cancel");
      expect(stepHeading().text()).toBe("Your second factor is on");
    });

    it("shows a setup that may have started though the answer got lost", async () => {
      const text =
        "The hub's answer got lost, so the setup may have started. If no QR code shows, start again.";
      hub.answers.set(TurnOnOperation, unreachable);
      await enterPassword();
      expect(changeNote()).toBe(text);
      expect(stepHeading().text()).toBe("Your second factor is off");
      hub.answers.set(TurnOnOperation, () => {
        hub.authenticatorSetup = testAuthenticatorSetup();
        return unreachable();
      });
      await enterPassword();
      expect(changeNote()).toBe(text);
      expect(stepHeading().text()).toBe("Scan the QR code");
    });

    it("goes back from the password with Cancel, but not while the hub is at it", async () => {
      await press("Turn on the second factor");
      await press("Cancel");
      expect(stepHeading().text()).toBe("Your second factor is off");
      expect(hub.count(CancelSetupOperation)).toBe(0);
      const answer = heldAnswer();
      hub.answers.set(TurnOnOperation, answer.answer);
      await enterPassword();
      await press("Cancel");
      expect(stepHeading().text()).toBe("Turn on the second factor");
      expect(card().text()).toContain("Wait for the hub's answer first.");
      hub.authenticatorSetup = testAuthenticatorSetup();
      answer.give(new Response(null, { status: 204 }));
      await flushPromises();
      expect(stepHeading().text()).toBe("Scan the QR code");
      expect(button("Cancel").attributes("aria-disabled")).toBeUndefined();
    });

    it("that was done elsewhere says so, and shows how it stands now", async () => {
      hub.secondFactor = { isOn: true, isRequired: false, recoveryCodesLeft: 10 };
      const detail = "Your second factor is on already.";
      hub.answers.set(TurnOnOperation, () => problemAnswer(409, "Conflict", { detail }));
      await enterPassword();
      expect(changeNote()).toBe(detail);
      expect(stepHeading().text()).toBe("Your second factor is on");
    });
  });

  describe("replacing the authenticator (AC-9, AC-10)", () => {
    beforeEach(() => openWithOneOn(10));

    it("asks for a code, then for the first one of the new app, and shows no recovery codes", async () => {
      await press("Replace the authenticator");
      expect(document.activeElement).toBe(field("code").element);
      expect(card().text()).toContain("The old authenticator works until the new one is set up.");
      await press("Use a recovery code");
      await submit("recoveryCode", TypedRecoveryCode);
      expect(lastBodyOf(ReplaceOperation)).toEqual({ recoveryCode: TypedRecoveryCode });
      expect(stepHeading().text()).toBe("Scan the QR code");
      await submit("code", Code);
      expect(stepHeading().text()).toBe("Your second factor is on");
      expect(changeNote()).toBe(
        "The new authenticator replaced the old one, and your other sessions were signed out. You can delete the old entry in the app.",
      );
      expect(card().find("pre").exists()).toBe(false);
      expect(card().text()).toContain("You have 9 recovery codes left.");
    });

    it("says where a wrong code or a wait stands in the way", async () => {
      await press("Replace the authenticator");
      await submit("code", WrongCode);
      expect(errorOf("code")).toBe(WrongCodeText);
      hub.answers.set(ReplaceOperation, () => waitAnswer(60, undefined, true));
      await submit("code", Code);
      expect(failureText()).toBe(
        "Too many codes were wrong. Try again in 1 minute. If you didn't enter them, somebody else may know your password.",
      );
      await press("Cancel");
      expect(stepHeading().text()).toBe("Your second factor is on");
    });

    it("says what may have happened if the answer got lost", async () => {
      await press("Replace the authenticator");
      await submit("code", Code);
      hub.answers.set(ConfirmOperation, () => new Response("", { status: 502 }));
      await submit("code", Code);
      expect(changeNote()).toBe(
        "The hub's answer got lost, so the new authenticator may have replaced the old one. If it has, only codes from the new one work.",
      );
    });
  });

  describe("making new recovery codes (AC-9)", () => {
    beforeEach(() => openWithOneOn(2));

    it("asks for a code, and shows the ten new ones once", async () => {
      await press("Make new recovery codes");
      await submit("code", Code);
      expect(lastBodyOf(RenewOperation)).toEqual({ code: Code });
      expect(stepHeading().text()).toBe("Save your recovery codes");
      expect(card().text()).toContain("Your old recovery codes don't work any more.");
      expect(card().get("pre").text()).toBe(testRecoveryCodes().join("\n"));
      await press("Continue");
      expect(card().text()).toContain("You have 10 recovery codes left.");
      expect(card().find("pre").exists()).toBe(false);
    });

    it("says what may have happened if the answer got lost, or can't be read", async () => {
      for (const answer of [unreachable, () => jsonAnswer(200, { recoveryCodes: [1] })]) {
        hub.answers.set(RenewOperation, answer);
        await press("Make new recovery codes");
        await submit("code", Code);
        expect(changeNote()).toBe(
          "The hub's answer got lost, so your old recovery codes may not work any more. Make new ones again.",
        );
      }
    });

    it("can't be cancelled once the code is sent: the new ones are in place then", async () => {
      const answer = heldAnswer();
      hub.answers.set(RenewOperation, answer.answer);
      await press("Make new recovery codes");
      await submit("code", Code);
      expect(button("Cancel").attributes("aria-disabled")).toBe("true");
      await press("Cancel");
      expect(stepHeading().text()).toBe("Make new recovery codes");
      answer.give(jsonAnswer(200, { recoveryCodes: testRecoveryCodes() }));
      await flushPromises();
      expect(card().get("pre").text()).toBe(testRecoveryCodes().join("\n"));
    });
  });

  describe("turning it off (AC-9)", () => {
    beforeEach(() => openWithOneOn());

    it("asks for a code, and says what it did", async () => {
      await press("Turn off the second factor");
      await submit("code", Code);
      expect(lastBodyOf(TurnOffOperation)).toEqual({ code: Code });
      expect(stepHeading().text()).toBe("Your second factor is off");
      expect(changeNote()).toBe(
        "Your second factor was turned off, and your other sessions were signed out.",
      );
      expect(announcedTexts()).toEqual([changeNote()]);
    });

    it("says what may have happened if the answer got lost", async () => {
      hub.answers.set(TurnOffOperation, unreachable);
      await press("Turn off the second factor");
      await submit("code", Code);
      expect(changeNote()).toBe("The hub's answer got lost, so your second factor may be off.");
    });
  });

  describe("the recovery codes' Copy and Download", () => {
    const addresses = { made: 0, dropped: [] as string[] };
    let savedFile: Blob | undefined;
    let clickedLink: HTMLAnchorElement | undefined;

    beforeEach(async () => {
      Object.assign(addresses, { made: 0, dropped: [] });
      vi.spyOn(URL, "createObjectURL").mockImplementation((file) => {
        savedFile = file as Blob;
        addresses.made += 1;
        return `blob:test-${String(addresses.made)}`;
      });
      vi.spyOn(URL, "revokeObjectURL").mockImplementation((address) => {
        addresses.dropped.push(address);
      });
      const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {
        clickedLink = click.mock.contexts.at(-1) as HTMLAnchorElement;
      });
      await openWithOneOn();
      await press("Make new recovery codes");
      await submit("code", Code);
    });

    it("copies all ten", async () => {
      const writeText = vi.fn(() => Promise.resolve());
      vi.stubGlobal("navigator", { clipboard: { writeText } });
      await press("Copy");
      expect(writeText).toHaveBeenCalledWith(testRecoveryCodes().join("\n"));
      expect(card().text()).toContain("Copied.");
    });

    it("saves them as a text file, whose address is dropped once they're gone", async () => {
      await press("Download");
      expect(clickedLink?.download).toBe("elohim-recovery-codes.txt");
      expect(await savedFile?.text()).toBe(
        `Elohim recovery codes for birch. Each works once.\n\n${testRecoveryCodes().join("\n")}\n`,
      );
      await press("Download");
      expect(addresses.dropped).toEqual(["blob:test-1"]);
      await press("Continue");
      expect(addresses.dropped).toEqual(["blob:test-1", "blob:test-2"]);
    });
  });
});

describe("the QR code (AC-7)", () => {
  it("draws the hub's modules, dark on a light tile, with a margin of four", async () => {
    hub = createSessionHub(Maple);
    hub.authenticatorSetup = testAuthenticatorSetup();
    tab = await openApp(hub, "/account", testSources());
    const image = tab.wrapper.get("svg[role=img]");
    const { qrCode } = testAuthenticatorSetup();
    const size = qrCode.length + 8;
    expect(image.attributes("viewBox")).toBe(`0 0 ${String(size)} ${String(size)}`);
    expect(image.get("rect").classes()).toContain("fill-qr-tile");
    expect(image.get("path").classes()).toContain("fill-qr-module");

    // Paints the path's rectangles, each one row high, and compares module by module.
    const painted = Array.from({ length: size }, () => "0".repeat(size));
    const drawing = image.get("path").attributes("d") ?? "";
    for (const [, x, y, length] of drawing.matchAll(/M(\d+) (\d+)h(\d+)v1h-\3z/g)) {
      const row = painted[Number(y)] ?? "";
      const end = Number(x) + Number(length);
      painted[Number(y)] = row.slice(0, Number(x)) + "1".repeat(Number(length)) + row.slice(end);
    }
    const margin = "0".repeat(4);
    const expected: string[] = Array.from({ length: 4 }, () => "0".repeat(size));
    for (const row of qrCode) expected.push(margin + row + margin);
    for (let row = 0; row < 4; row += 1) expected.push("0".repeat(size));
    expect(painted).toEqual(expected);
  });
});

describe("a password that is wrong", () => {
  it("never shows the step", async () => {
    hub = createSessionHub();
    hub.secondFactor = { isOn: true, isRequired: true, recoveryCodesLeft: 7 };
    hub.answers.set(SignInOperation, () => problemAnswer(400, "Bad Request"));
    tab = await openApp(hub, "/", testSources());
    await field("username").setValue("maple");
    await submit("password", "wrong");
    expect(heading()).toBe("Sign in");
    expect(errorOf("password")).toBe("The username or the password is wrong.");
  });
});
