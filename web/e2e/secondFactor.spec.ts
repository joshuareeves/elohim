import { type Browser, expect, type Page, test } from "@playwright/test";

import {
  authenticatorCode,
  enterPassword,
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  Maple,
  type PageWatch,
  signInWithRecoveryCode,
  watchPage,
  withSecondFactor,
  withViewer,
  wrongAuthenticatorCode,
} from "./support";

// m2/second-factor, the UI's part of AC-1, 3, 4, 6, 7, 9, 10, 11, 12 and 13, against real hubs.
// A code from the app works once, and the hub has no clock to set: what signs in
// repeatedly uses recovery codes, and at most one code is the app's next one.

const SessionPath = "/api/v1/session";
const EnterCodePath = "/api/v1/session/step/code";
const ChoosePasswordPath = "/api/v1/session/step/password";
const ConfirmSetupPath = "/api/v1/session/step/setup/code";

const ChosenPassword = "a password of maple's own";

const heading = (page: Page, name: string) => page.getByRole("heading", { level: 1, name });
const stepHeading = (page: Page, name: string) => page.getByRole("heading", { level: 3, name });
const codeField = (page: Page) => page.getByRole("textbox", { name: "Code", exact: true });
const recoveryCodeField = (page: Page) => page.getByRole("textbox", { name: "Recovery code" });
const press = (page: Page, name: string) => page.getByRole("button", { name, exact: true }).click();
const setupKey = async (page: Page) =>
  (await page.locator("[data-authenticator-key]").innerText()).trim();

const newPasswordField = (page: Page) => page.getByLabel("New password", { exact: true });

/** Types the new password twice, and submits it. */
async function choosePassword(page: Page, newPassword: string) {
  await newPasswordField(page).fill(newPassword);
  await page.getByLabel("Repeat password").fill(newPassword);
  await press(page, "Save new password");
}

/** Opens the hub without a session, and signs in up to the code. */
async function goToCodeStep(page: Page, address: string, password = Maple.password) {
  await page.context().clearCookies();
  await page.goto(address);
  await enterPassword(page, password);
  await expect(codeField(page)).toBeFocused();
}

/** Opens the hub without a session, and signs in up to the setup of the second factor. */
async function goToSetupStep(page: Page, address: string) {
  await page.context().clearCookies();
  await page.goto(address);
  await enterPassword(page);
  await expect(heading(page, "Set up your second factor")).toBeFocused();
  await expect(codeField(page)).toBeVisible();
}

/** Presses the button of the form, and waits for the hub's answer, whose status it gives. */
async function submitCode(page: Page, buttonName: string, path = EnterCodePath) {
  const answered = page.waitForResponse(
    (response) => response.url().endsWith(path) && response.request().method() === "POST",
  );
  await press(page, buttonName);
  return (await answered).status();
}

/**
 * Signs the user in at a browser of their own too, with a recovery code if one is
 * given, and gives `use` its page, at the hosts.
 */
async function withOtherBrowser(
  browser: Browser,
  origin: string,
  recoveryCode: string | undefined,
  use: (page: Page) => Promise<void>,
) {
  const context = await browser.newContext({ storageState: undefined });
  try {
    const page = await context.newPage();
    await page.goto(`${origin}/hosts`);
    if (recoveryCode === undefined) await enterPassword(page);
    else await signInWithRecoveryCode(page, recoveryCode);
    await expect(heading(page, "Hosts")).toBeVisible();
    await use(page);
  } finally {
    await context.close();
  }
}

/** Has a page ask the hub whether it's still signed in, as it does when its tab shows again. */
const lookAt = (page: Page) =>
  page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));

/** Chromium reports each refusal on the console itself, which no page can prevent. */
function forgetRefusals(watch: PageWatch) {
  watch.consoleErrors = watch.consoleErrors.filter(({ text }) => !text.includes("status of 400"));
}

test("a viewer turns the second factor on, with a reload in the middle, and signs in with a code (AC-1, AC-7)", async ({
  page,
  browser,
}) => {
  await withViewer(page, async (hubOrigin) => {
    const watch = await watchPage(page);
    await withOtherBrowser(browser, hubOrigin, undefined, async (otherBrowserPage) => {
      await page.goto(`${hubOrigin}/account`);
      await expect(stepHeading(page, "Your second factor is off")).toBeVisible();
      await press(page, "Turn on the second factor");
      const card = page.locator("[data-second-factor]");
      const password = card.getByLabel("Current password");
      await expect(password).toBeFocused();
      await expectNoAccessibilityViolations(page);
      await password.fill("wrong");
      await press(page, "Continue");
      await expect(password).toHaveAttribute("aria-invalid", "true");
      await password.fill(Maple.password);
      await press(page, "Continue");

      await expect(stepHeading(page, "Scan the QR code")).toBeFocused();
      const image = card.getByRole("img", { name: "QR code for your authenticator app" });
      await expect(image).toBeVisible();
      await expectNoAccessibilityViolations(page);
      const key = await setupKey(page);
      expect(key).toMatch(/^[A-Z2-7]{32}$/);
      const drawing = await image.locator("path").getAttribute("d");
      await page.reload();
      await expect(stepHeading(page, "Scan the QR code")).toBeVisible();
      // The comparison itself, so that a failure doesn't show the key.
      expect((await setupKey(page)) === key, "the key is the same").toBe(true);
      expect((await image.locator("path").getAttribute("d")) === drawing).toBe(true);

      await codeField(page).fill(wrongAuthenticatorCode(key));
      await press(page, "Turn on the second factor");
      await expect(codeField(page)).toHaveAttribute("aria-invalid", "true");
      await expect(codeField(page)).toBeFocused();
      await expect(codeField(page)).toHaveAccessibleDescription(
        "This code is wrong or was used already. Check that the clocks of your phone and of the hub are right.",
      );
      // Nothing has changed until the first code is right.
      await lookAt(otherBrowserPage);
      await otherBrowserPage.reload();
      await expect(heading(otherBrowserPage, "Hosts")).toBeVisible();

      const firstCode = authenticatorCode(key);
      await codeField(page).fill(`${firstCode.slice(0, 3)} ${firstCode.slice(3)}`);
      await press(page, "Turn on the second factor");
      await expect(stepHeading(page, "Save your recovery codes")).toBeFocused();
      await expectNoAccessibilityViolations(page);
      const shownCodes = (await card.locator("pre").innerText()).trim();
      expect(shownCodes.split("\n")).toHaveLength(10);
      const download = page.waitForEvent("download");
      await press(page, "Download recovery codes");
      const file = await download;
      expect(file.suggestedFilename()).toBe("elohim-recovery-codes.txt");
      const savedParts: string[] = [];
      for await (const part of await file.createReadStream()) savedParts.push(String(part));
      expect(savedParts.join("").includes(shownCodes), "the file has the codes").toBe(true);
      await lookAt(otherBrowserPage);
      await expect(heading(otherBrowserPage, "Sign in")).toBeVisible();

      await press(page, "Continue");
      await expect(stepHeading(page, "Your second factor is on")).toBeFocused();
      await expect(card).toContainText("You have 10 recovery codes left.");
      await page.reload();
      await expect(stepHeading(page, "Your second factor is on")).toBeVisible();
      await expect(card.locator("pre")).toHaveCount(0);

      await goToCodeStep(page, `${hubOrigin}/hosts`);
      // The code that set it up is used, and the next one isn't.
      await codeField(page).fill(firstCode);
      expect(await submitCode(page, "Sign in")).toBe(400);
      await codeField(page).fill(authenticatorCode(key, 1));
      await press(page, "Sign in");
      await expect(heading(page, "Hosts")).toBeFocused();
      await expect(page.locator("[data-banner]")).toHaveCount(0);
      forgetRefusals(watch);
      expectPageStayedWithinTheHub(watch, hubOrigin);
    });
  });
});

test("the code step matches its baseline and passes axe, says what is wrong, and can be started over (AC-1)", async ({
  page,
}) => {
  await withSecondFactor(page, async ({ origin, secondFactor }) => {
    const watch = await watchPage(page);
    await goToCodeStep(page, `${origin}/hosts`);
    await expect(heading(page, "Enter a code")).toBeVisible();
    await expect(page).toHaveTitle("Enter a code · Elohim");
    await expect(page).toHaveURL(`${origin}/hosts`);
    await expect(codeField(page)).toHaveAttribute("inputmode", "numeric");
    await expectNoAccessibilityViolations(page);
    await expect(page).toHaveScreenshot("code-step.png");

    await page.reload();
    await expect(codeField(page)).toBeFocused();
    await expect(page.getByText("Signing in as maple")).toBeVisible();

    await codeField(page).fill("12345");
    expect(await submitCode(page, "Sign in")).toBe(400);
    await expect(codeField(page)).toHaveAccessibleDescription("Must be 6 digits.");
    await codeField(page).fill(wrongAuthenticatorCode(secondFactor.key));
    expect(await submitCode(page, "Sign in")).toBe(400);
    await expect(codeField(page)).toHaveAccessibleDescription(/^This code is wrong/);
    await expect(codeField(page)).toBeFocused();
    await expectNoAccessibilityViolations(page);

    await press(page, "Use a recovery code");
    await expect(recoveryCodeField(page)).toBeFocused();
    await recoveryCodeField(page).fill("A".repeat(16));
    expect(await submitCode(page, "Sign in")).toBe(400);
    await expect(recoveryCodeField(page)).toHaveAccessibleDescription(
      "This recovery code is wrong or was used already.",
    );
    await expectNoAccessibilityViolations(page);

    await page.setViewportSize({ width: 390, height: 800 });
    await page.reload();
    await expect(codeField(page)).toBeFocused();
    await expectNoAccessibilityViolations(page);
    await expect(page).toHaveScreenshot("code-step-narrow.png");

    await press(page, "Start over");
    await expect(heading(page, "Sign in")).toBeVisible();
    await expect(page.getByLabel("Username")).toBeFocused();
    await expect(page.locator("[data-entry-note]")).toHaveCount(0);
    // At the hub too.
    await page.reload();
    await expect(heading(page, "Sign in")).toBeVisible();
    forgetRefusals(watch);
    expectPageStayedWithinTheHub(watch, origin);
  });
});

test("a recovery code signs in once, and a banner says how many are left (AC-1, AC-11)", async ({
  page,
}) => {
  await withSecondFactor(page, async ({ origin, secondFactor }) => {
    const [firstCode = "", secondCode = ""] = secondFactor.recoveryCodes;
    await goToCodeStep(page, `${origin}/hosts`);
    await press(page, "Use a recovery code");
    // In any case, with spaces for its dashes.
    await recoveryCodeField(page).fill(firstCode.toLowerCase().replaceAll("-", " "));
    await press(page, "Sign in");
    await expect(heading(page, "Hosts")).toBeFocused();
    const banner = page.locator("[data-banner]");
    await expect(banner).toContainText(
      "You signed in with a recovery code, which left you with 9.",
    );
    await expectNoAccessibilityViolations(page);
    await banner.getByRole("link", { name: "Your account" }).click();
    await expect(heading(page, "Your account")).toBeVisible();
    await expect(page.getByText("You have 9 recovery codes left.")).toBeVisible();
    await expect(banner).toBeVisible();
    await press(page, "Dismiss");
    await expect(banner).toHaveCount(0);
    await expect(page.locator("main")).toBeFocused();

    await goToCodeStep(page, origin);
    await press(page, "Use a recovery code");
    await recoveryCodeField(page).fill(firstCode);
    expect(await submitCode(page, "Sign in")).toBe(400);
    await recoveryCodeField(page).fill(secondCode);
    await press(page, "Sign in");
    await expect(banner).toContainText("left you with 8");
    await page.reload();
    await expect(heading(page, "Overview")).toBeVisible();
    await expect(banner).toHaveCount(0);
  });
});

test("too many wrong codes have to wait, which a reload shows at once (AC-4)", async ({
  page,
  context,
}) => {
  await withSecondFactor(page, async ({ origin, secondFactor }) => {
    await goToCodeStep(page, origin);
    const secondTab = await context.newPage();
    await secondTab.goto(origin);
    await expect(codeField(secondTab)).toBeFocused();
    for (let guess = 1; guess <= 5; guess += 1) {
      await codeField(page).fill(wrongAuthenticatorCode(secondFactor.key));
      expect(await submitCode(page, "Sign in")).toBe(400);
      await expect(page.getByRole("button", { name: "Sign in" })).not.toHaveAttribute(
        "aria-disabled",
        "true",
      );
    }
    const waitPattern =
      /^Too many codes were wrong\. Try again in (1 minute|\d+ seconds)\. If you didn't enter them, somebody else may know your password\. The hub sees your address as 127\.0\.0\.1\.$/;
    const failure = page.locator("[data-attempt-failure]");
    expect(await submitCode(page, "Sign in")).toBe(429);
    await expect(failure).toHaveText(waitPattern);
    await page.reload();
    await expect(failure).toHaveText(waitPattern);
    await expectNoAccessibilityViolations(page);
    // Another tab that was at the step before learns of it too.
    await lookAt(secondTab);
    await expect(secondTab.locator("[data-attempt-failure]")).toHaveText(waitPattern);
    // A right one waits too, of either kind.
    await press(page, "Use a recovery code");
    await expect(failure).toHaveText(waitPattern);
    await recoveryCodeField(page).fill(secondFactor.recoveryCodes[0] ?? "");
    expect(await submitCode(page, "Sign in")).toBe(429);
  });
});

test("the code step goes back to the password when its time is over (AC-3)", async ({ page }) => {
  test.setTimeout(90_000);
  await withSecondFactor(page, async ({ origin, passSignInTime }) => {
    await goToCodeStep(page, origin);
    // Of the five minutes 20 seconds are left, which the page counts down itself: time
    // enough for a slow machine to see the step first.
    passSignInTime(280);
    await page.reload();
    await expect(codeField(page)).toBeFocused();
    await expect(heading(page, "Sign in")).toBeVisible({ timeout: 40_000 });
    await expect(page.locator("[data-entry-note]")).toHaveText(
      "The time to enter a code is over. Sign in with your password again.",
    );
    await expect(page.getByLabel("Username")).toBeFocused();
    await expectNoAccessibilityViolations(page);
  });
});

test("the tabs of a browser show the same step (AC-1)", async ({ page, context }) => {
  await withSecondFactor(page, async ({ origin, secondFactor }) => {
    await goToCodeStep(page, `${origin}/hosts`);
    const secondTab = await context.newPage();
    await secondTab.goto(`${origin}/settings`);
    await expect(heading(secondTab, "Enter a code")).toBeVisible();
    await press(secondTab, "Start over");
    await expect(heading(page, "Sign in")).toBeVisible();
    await expect(page.locator("[data-entry-note]")).toHaveText(
      "That sign-in has ended. Sign in with your password again.",
    );
    await enterPassword(page);
    await expect(heading(secondTab, "Enter a code")).toBeVisible();
    await press(page, "Use a recovery code");
    await recoveryCodeField(page).fill(secondFactor.recoveryCodes[0] ?? "");
    await press(page, "Sign in");
    await expect(heading(page, "Hosts")).toBeVisible();
    await expect(heading(secondTab, "Settings")).toBeVisible();
    await expect(secondTab.locator("[data-banner]")).toHaveCount(0);
  });
});

test("an admin without a second factor sets one up while signing in, and other tabs follow (AC-3, AC-6, AC-7)", async ({
  page,
  context,
}) => {
  await withSecondFactor(page, async ({ origin, removeSecondFactor }) => {
    removeSecondFactor();
    const watch = await watchPage(page);
    await goToSetupStep(page, `${origin}/hosts`);
    await expect(page.getByText("Signing in as maple")).toBeVisible();
    const key = await setupKey(page);
    await page.reload();
    await expect(codeField(page)).toBeVisible();
    // The comparison itself, so that a failure doesn't show the key.
    expect((await setupKey(page)) === key, "the key is the same after a reload").toBe(true);
    const secondTab = await context.newPage();
    await secondTab.goto(`${origin}/settings`);
    await expect(codeField(secondTab)).toBeVisible();
    expect((await setupKey(secondTab)) === key, "the key is the same in another tab").toBe(true);

    // Another sign-in has a secret of its own, which the other tab shows too.
    await press(secondTab, "Start over");
    await expect(heading(page, "Sign in")).toBeVisible();
    await enterPassword(page);
    await expect(codeField(page)).toBeVisible();
    await expect(codeField(secondTab)).toBeVisible();
    const newKey = await setupKey(page);
    expect(newKey === key, "the key is the old one").toBe(false);
    expect((await setupKey(secondTab)) === newKey, "both tabs have the new key").toBe(true);

    await codeField(page).fill(wrongAuthenticatorCode(newKey));
    expect(await submitCode(page, "Turn on and sign in", ConfirmSetupPath)).toBe(400);
    await expect(codeField(page)).toBeFocused();
    await expect(codeField(page)).toHaveAccessibleDescription(/^This code is wrong/);
    await expectNoAccessibilityViolations(page);
    await codeField(page).fill(authenticatorCode(newKey));
    expect(await submitCode(page, "Turn on and sign in", ConfirmSetupPath)).toBe(201);
    await expect(heading(page, "Save your recovery codes")).toBeFocused();
    await expect(heading(secondTab, "Settings")).toBeVisible();
    await expect(secondTab.locator("pre")).toHaveCount(0);
    await lookAt(page);
    const [recoveryCode] = (await page.locator("pre").innerText()).trim().split("\n");
    await press(page, "Continue");
    await expect(heading(page, "Hosts")).toBeFocused();
    await expect(page.locator("[data-banner]")).toHaveCount(0);

    await secondTab.close();
    // Leaves the page first, whose live channel would be refused without the cookie.
    await page.goto("about:blank");
    await page.context().clearCookies();
    await page.goto(`${origin}/hosts`);
    await signInWithRecoveryCode(page, recoveryCode);
    await expect(heading(page, "Hosts")).toBeVisible();
    forgetRefusals(watch);
    expectPageStayedWithinTheHub(watch, origin);
  });
});

test("the setup while signing in goes back to the password when its time is over (AC-3)", async ({
  page,
}) => {
  test.setTimeout(90_000);
  await withSecondFactor(page, async ({ origin, removeSecondFactor, passSignInTime }) => {
    removeSecondFactor();
    await goToSetupStep(page, origin);
    // Of the 30 minutes 20 seconds are left, as at the code step above.
    passSignInTime(1780);
    await page.reload();
    await expect(codeField(page)).toBeVisible();
    await expect(heading(page, "Sign in")).toBeVisible({ timeout: 40_000 });
    await expect(page.locator("[data-entry-note]")).toHaveText(
      "The time to set up your second factor is over. Sign in with your password again.",
    );
    await expect(page.getByLabel("Username")).toBeFocused();
  });
});

test("if the answer with the first recovery codes gets lost, the app says to make new ones (AC-7)", async ({
  page,
}) => {
  await withSecondFactor(page, async ({ origin, removeSecondFactor }) => {
    removeSecondFactor();
    await goToSetupStep(page, origin);
    await page.route(`**${ConfirmSetupPath}`, async (route) => {
      await route.fetch();
      await route.abort();
    });
    await codeField(page).fill(authenticatorCode(await setupKey(page)));
    await press(page, "Turn on and sign in");
    await expect(heading(page, "Overview")).toBeVisible();
    const banner = page.locator("[data-banner]");
    await expect(banner).toContainText("your recovery codes couldn't be shown");
    await expectNoAccessibilityViolations(page);
    await banner.getByRole("link", { name: "Your account" }).click();
    await expect(stepHeading(page, "Your second factor is on")).toBeVisible();
  });
});

test("an admin replaces the authenticator, makes new recovery codes, and can't turn it off (AC-9, AC-10)", async ({
  page,
  browser,
}) => {
  await withSecondFactor(page, async ({ origin, secondFactor }) => {
    const [proofCode = "", signInCode = "", elsewhereCode = ""] = secondFactor.recoveryCodes;
    await withOtherBrowser(browser, origin, elsewhereCode, async (otherBrowserPage) => {
      await page.goto(`${origin}/account`);
      const card = page.locator("[data-second-factor]");
      await expect(card).toContainText("You have 9 recovery codes left.");
      await expectNoAccessibilityViolations(page);
      await expect(card).toHaveScreenshot("second-factor-on.png");
      await expect(
        card.getByRole("button", { name: "Turn off the second factor" }),
      ).toHaveAttribute("aria-disabled", "true");

      await press(page, "Replace the authenticator");
      await expect(codeField(page)).toBeFocused();
      await expectNoAccessibilityViolations(page);
      await press(page, "Use a recovery code");
      await recoveryCodeField(page).fill(proofCode);
      await press(page, "Continue");
      await expect(stepHeading(page, "Scan the QR code")).toBeFocused();
      await expect(card).toContainText(/called Elohim, maple \d{4}-\d{2}-\d{2}\./);
      const newKey = await setupKey(page);
      expect(newKey === secondFactor.key, "the key is the old one").toBe(false);
      // Until the first code is right, the old one isn't gone, and nobody is signed out.
      await otherBrowserPage.reload();
      await expect(heading(otherBrowserPage, "Hosts")).toBeVisible();
      await codeField(page).fill(authenticatorCode(newKey));
      await press(page, "Replace the authenticator");
      await expect(stepHeading(page, "Your second factor is on")).toBeFocused();
      await expect(card.locator("[data-change-note]")).toContainText("replaced the old one");
      await expect(card).toContainText("You have 8 recovery codes left.");
      await expect(card.locator("pre")).toHaveCount(0);
      await lookAt(otherBrowserPage);
      await expect(heading(otherBrowserPage, "Sign in")).toBeVisible();

      // The old app's next code, which would have worked, is refused, and the new one's works.
      await press(page, "Make new recovery codes");
      await codeField(page).fill(authenticatorCode(secondFactor.key, 1));
      const renewPath = "/api/v1/account/second-factor/recovery-codes";
      expect(await submitCode(page, "Make new recovery codes", renewPath)).toBe(400);
      await codeField(page).fill(authenticatorCode(newKey, 1));
      expect(await submitCode(page, "Make new recovery codes", renewPath)).toBe(200);
      await expect(stepHeading(page, "Save your recovery codes")).toBeFocused();
      const [newCode = ""] = (await card.locator("pre").innerText()).trim().split("\n");
      await press(page, "Continue");
      await expect(card).toContainText("You have 10 recovery codes left.");

      await goToCodeStep(page, origin);
      await press(page, "Use a recovery code");
      await recoveryCodeField(page).fill(signInCode);
      expect(await submitCode(page, "Sign in")).toBe(400);
      await recoveryCodeField(page).fill(newCode);
      await press(page, "Sign in");
      await expect(heading(page, "Overview")).toBeVisible();
    });
  });
});

test("Cancel ends a setup in the hub, for every tab, and says so if it can't (AC-9)", async ({
  page,
  context,
}) => {
  await withSecondFactor(page, async ({ origin, secondFactor }) => {
    await page.goto(`${origin}/account`);
    await press(page, "Replace the authenticator");
    await press(page, "Use a recovery code");
    await recoveryCodeField(page).fill(secondFactor.recoveryCodes[0] ?? "");
    await press(page, "Continue");
    await expect(stepHeading(page, "Scan the QR code")).toBeVisible();
    const secondTab = await context.newPage();
    await secondTab.goto(`${origin}/account`);
    await expect(stepHeading(secondTab, "Scan the QR code")).toBeVisible();
    const newKey = await setupKey(secondTab);

    await page.route("**/api/v1/account/second-factor/setup", (route) => route.abort());
    await press(page, "Cancel");
    const note = page.locator("[data-change-note]");
    await expect(note).toHaveText(
      "Couldn't end the setup, so it may still be open. Couldn't reach the hub.",
    );
    await expect(stepHeading(page, "Scan the QR code")).toBeVisible();
    await expect(page.getByRole("button", { name: "Cancel" })).toBeFocused();
    await expectNoAccessibilityViolations(page);
    await page.unroute("**/api/v1/account/second-factor/setup");

    await press(page, "Cancel");
    await expect(stepHeading(page, "Your second factor is on")).toBeFocused();
    await page.reload();
    await expect(stepHeading(page, "Your second factor is on")).toBeVisible();
    await codeField(secondTab).fill(authenticatorCode(newKey));
    await press(secondTab, "Replace the authenticator");
    await expect(secondTab.locator("[data-change-note]")).toHaveText(
      "No authenticator is being set up, or the time for it is over. Start again.",
    );
    await expect(stepHeading(secondTab, "Your second factor is on")).toBeFocused();
  });
});

test("a viewer turns the second factor off, and signs in with the password alone (AC-9)", async ({
  page,
}) => {
  await withSecondFactor(page, async ({ origin, secondFactor, changeRole }) => {
    changeRole("viewer");
    await page.goto(`${origin}/account`);
    await press(page, "Turn off the second factor");
    await press(page, "Use a recovery code");
    await recoveryCodeField(page).fill(secondFactor.recoveryCodes[0] ?? "");
    await press(page, "Turn off");
    await expect(stepHeading(page, "Your second factor is off")).toBeFocused();
    await expect(page.locator("[data-change-note]")).toHaveText(
      "Your second factor was turned off, and your other sessions were signed out.",
    );
    await expectNoAccessibilityViolations(page);
    await page.context().clearCookies();
    await page.goto(origin);
    const answered = page.waitForResponse(
      (response) => response.url().endsWith(SessionPath) && response.request().method() === "POST",
    );
    await enterPassword(page);
    expect((await answered).status()).toBe(201);
    await expect(heading(page, "Overview")).toBeVisible();
  });
});

test("an admin who lost both gets back in with the two commands (AC-6, AC-12, AC-13)", async ({
  page,
}) => {
  await withSecondFactor(page, async ({ origin, resetPassword, resetSecondFactor }) => {
    const watch = await watchPage(page);
    const temporaryPassword = resetPassword();
    resetSecondFactor();
    await page.context().clearCookies();
    await page.goto(`${origin}/hosts`);
    await enterPassword(page);
    await expect(page.getByLabel("Password")).toHaveAccessibleDescription(
      "The username or the password is wrong.",
    );
    await enterPassword(page, temporaryPassword);
    await expect(heading(page, "Choose a new password")).toBeVisible();
    await expect(page).toHaveTitle("Choose a new password · Elohim");
    await expect(page.getByText("Signing in as maple")).toBeVisible();
    await expect(newPasswordField(page)).toBeFocused();
    await expectNoAccessibilityViolations(page);
    await expect(page).toHaveScreenshot("new-password-step.png");

    await choosePassword(page, temporaryPassword);
    await expect(newPasswordField(page)).toHaveAccessibleDescription(
      "Must be different from the temporary password.",
    );
    await expect(newPasswordField(page)).toBeFocused();
    await expectNoAccessibilityViolations(page);
    await page.setViewportSize({ width: 390, height: 800 });
    await page.reload();
    await expect(newPasswordField(page)).toBeFocused();
    await expectNoAccessibilityViolations(page);
    await expect(page).toHaveScreenshot("new-password-step-narrow.png");

    await choosePassword(page, ChosenPassword);
    await expect(heading(page, "Set up your second factor")).toBeFocused();
    await codeField(page).fill(authenticatorCode(await setupKey(page)));
    await press(page, "Turn on and sign in");
    await expect(heading(page, "Save your recovery codes")).toBeFocused();
    const [recoveryCode] = (await page.locator("pre").innerText()).trim().split("\n");
    await press(page, "Continue");
    await expect(heading(page, "Hosts")).toBeFocused();

    // Leaves the page first, whose live channel would be refused without the cookie.
    await page.goto("about:blank");
    await page.context().clearCookies();
    await page.goto(`${origin}/hosts`);
    await signInWithRecoveryCode(page, recoveryCode, ChosenPassword);
    await expect(heading(page, "Hosts")).toBeVisible();
    forgetRefusals(watch);
    expectPageStayedWithinTheHub(watch, origin);
  });
});

test("a reset password still takes a code, then a new password in any tab, and signs out other browsers (AC-3, AC-11, AC-12, AC-13)", async ({
  page,
  context,
  browser,
}) => {
  await withSecondFactor(page, async ({ origin, secondFactor, resetPassword }) => {
    const [otherCode, recoveryCode = ""] = secondFactor.recoveryCodes;
    await withOtherBrowser(browser, origin, otherCode, async (otherBrowserPage) => {
      const temporaryPassword = resetPassword();
      await lookAt(otherBrowserPage);
      await expect(heading(otherBrowserPage, "Sign in")).toBeVisible();

      await goToCodeStep(page, `${origin}/hosts`, temporaryPassword);
      await press(page, "Use a recovery code");
      await recoveryCodeField(page).fill(recoveryCode);
      await press(page, "Sign in");
      await expect(newPasswordField(page)).toBeFocused();
      await expect(page.locator("[data-banner]")).toHaveCount(0);
      const secondTab = await context.newPage();
      await secondTab.goto(`${origin}/settings`);
      await expect(newPasswordField(secondTab)).toBeFocused();

      await choosePassword(page, ChosenPassword);
      await expect(heading(page, "Hosts")).toBeFocused();
      await expect(page.locator("[data-banner]")).toContainText(
        "You signed in with a recovery code, which left you with 8.",
      );
      await expect(heading(secondTab, "Settings")).toBeVisible();
      await expect(secondTab.locator("[data-banner]")).toHaveCount(0);

      await enterPassword(otherBrowserPage, temporaryPassword);
      await expect(otherBrowserPage.getByLabel("Password")).toHaveAccessibleDescription(
        "The username or the password is wrong.",
      );
    });
  });
});

test("the step for a new password ends with its time or a reset (AC-3, AC-6)", async ({ page }) => {
  test.setTimeout(90_000);
  await withSecondFactor(page, async (hub) => {
    const { origin, resetPassword, resetSecondFactor, passSignInTime } = hub;
    const note = page.locator("[data-entry-note]");
    resetSecondFactor();
    const temporaryPassword = resetPassword();
    await page.context().clearCookies();
    await page.goto(origin);
    await enterPassword(page, temporaryPassword);
    await expect(newPasswordField(page)).toBeFocused();
    // Of the 30 minutes 20 seconds are left, as at the code step above.
    passSignInTime(1780);
    await page.reload();
    await expect(newPasswordField(page)).toBeFocused();
    await expect(heading(page, "Sign in")).toBeVisible({ timeout: 40_000 });
    await expect(note).toHaveText(
      "The time to choose a new password is over. Sign in with the temporary password again. It works for one hour after it was made.",
    );

    await enterPassword(page, temporaryPassword);
    await expect(newPasswordField(page)).toBeFocused();
    const newestPassword = resetPassword();
    await choosePassword(page, ChosenPassword);
    await expect(note).toHaveText("That sign-in has ended. Sign in with your password again.");
    await enterPassword(page, newestPassword);
    await expect(newPasswordField(page)).toBeFocused();
  });
});

test("if the answer to the new password gets lost, the page asks the hub, and says so if it can't (AC-3)", async ({
  page,
}) => {
  await withSecondFactor(page, async (hub) => {
    const { origin, changeRole, resetPassword, resetSecondFactor } = hub;
    changeRole("viewer");
    resetSecondFactor();
    const goToStep = async () => {
      const temporaryPassword = resetPassword();
      await page.context().clearCookies();
      await page.goto(`${origin}/hosts`);
      await enterPassword(page, temporaryPassword);
      await expect(newPasswordField(page)).toBeFocused();
    };
    await goToStep();
    await page.route(`**${ChoosePasswordPath}`, async (route) => {
      await route.fetch();
      await route.abort();
    });
    await choosePassword(page, ChosenPassword);
    // The page's own cookie didn't get lost with the answer.
    await expect(heading(page, "Hosts")).toBeVisible();

    await page.goto("about:blank");
    await goToStep();
    await page.route(`**${SessionPath}`, (route) => route.abort());
    await choosePassword(page, ChosenPassword);
    await expect(page.locator("[data-attempt-failure]")).toHaveText(
      "The hub didn't say whether it saved the new password. If the temporary one is refused now, the new one is in place.",
    );
    await expectNoAccessibilityViolations(page);
  });
});
