import { type Browser, expect, type Page, test } from "@playwright/test";

import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  enterPassword,
  Maple,
  authenticatorCode,
  signInWithRecoveryCode,
  watchPage,
  withHubWithoutUsers,
  withOwnHub,
  withSecondFactor,
} from "./support";

// m2/accounts-and-sessions AC-2 (the UI's part), AC-13 and AC-14, against real
// hubs. Every hub here is a test's own, but for the tests that only look.

const NewPassword = "another horse, another battery";

const heading = (page: Page, name: string) => page.getByRole("heading", { level: 1, name });
const accountButton = (page: Page) => page.getByRole("button", { name: "Account: maple Admin" });

async function signOut(page: Page) {
  await accountButton(page).click();
  await page.getByRole("button", { name: "Sign out" }).click();
}

/** Opens a page as another browser has it: without this one's cookie. */
async function openInAnotherBrowser(browser: Browser, address: string): Promise<Page> {
  const context = await browser.newContext({ storageState: undefined });
  const page = await context.newPage();
  await page.goto(address);
  return page;
}

/** Where the one element that `selector` finds is on the page, and its size. */
const boxOf = async (page: Page, selector: string) => {
  const box = await page.locator(selector).boundingBox();
  if (box === null) throw new Error(`${selector} doesn't show`);
  return box;
};

test("a new hub is set up at any address, and its admin is signed in with a second factor (AC-2, m2/second-factor AC-6, AC-7)", async ({
  page,
  browser,
}) => {
  await withHubWithoutUsers(async ({ origin, setupToken }) => {
    const watch = await watchPage(page);
    await page.goto(`${origin}/settings?section=agent-distribution`);
    await expect(heading(page, "Set up this hub")).toBeVisible();
    await expect(page.getByLabel("Setup token")).toBeFocused();
    await expect(page.getByRole("navigation")).toHaveCount(0);
    await expectNoAccessibilityViolations(page);
    await expect(page).toHaveScreenshot("setup.png");

    const otherBrowserPage = await openInAnotherBrowser(browser, origin);
    await expect(heading(otherBrowserPage, "Set up this hub")).toBeVisible();

    const submitSetup = async (target: Page, token: string) => {
      await target.getByLabel("Setup token").fill(token);
      await target.getByLabel("Username").fill(Maple.username);
      await target.getByLabel("Password", { exact: true }).fill(Maple.password);
      await target.getByLabel("Repeat password").fill(Maple.password);
      await target.getByRole("button", { name: "Create admin" }).click();
    };
    await submitSetup(page, "0".repeat(64));
    await expect(page.getByLabel("Setup token")).toHaveAttribute("aria-invalid", "true");
    await expect(page.getByLabel("Setup token")).toBeFocused();
    await expect(page.getByText("This setup token is wrong or has expired.")).toBeVisible();
    await submitSetup(page, setupToken);

    // The account is made, and nobody is signed in before the first code is right.
    await expect(heading(page, "Set up your second factor")).toBeFocused();
    await expect(page).toHaveURL(`${origin}/settings?section=agent-distribution`);
    await expect(page.getByRole("navigation")).toHaveCount(0);
    expect((await page.request.get(`${origin}/api/v1/session`)).status()).toBe(401);
    const keyElement = page.locator("[data-authenticator-key]");
    const image = page.getByRole("img", { name: "QR code for your authenticator app" });
    await expect(image).toBeVisible();
    await expectNoAccessibilityViolations(page);
    const newEachTime = [image, keyElement];
    await expect(page).toHaveScreenshot("second-factor-setup.png", { mask: newEachTime });
    await page.setViewportSize({ width: 390, height: 844 });
    await expectNoAccessibilityViolations(page);
    await expect(page).toHaveScreenshot("second-factor-setup-narrow.png", { mask: newEachTime });
    const key = (await keyElement.innerText()).trim();
    await page.getByRole("textbox", { name: "Code", exact: true }).fill(authenticatorCode(key));
    await page.getByRole("button", { name: "Turn on and sign in" }).click();
    await expect(heading(page, "Save your recovery codes")).toBeFocused();
    await expect(page.getByRole("navigation")).toHaveCount(0);
    const codesElement = page.locator("pre");
    expect((await codesElement.innerText()).trim().split("\n")).toHaveLength(10);
    await expectNoAccessibilityViolations(page);
    await expect(page).toHaveScreenshot("recovery-codes-narrow.png", { mask: [codesElement] });
    await page.setViewportSize({ width: 1280, height: 720 });
    await expect(page).toHaveScreenshot("recovery-codes.png", { mask: [codesElement] });
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(heading(page, "Settings")).toBeFocused();
    await expect(codesElement).toHaveCount(0);
    await expect(page).toHaveURL(`${origin}/settings?section=agent-distribution`);
    await expect(accountButton(page)).toBeVisible();

    // Whoever is late reads that it was done.
    await submitSetup(otherBrowserPage, setupToken);
    await expect(heading(otherBrowserPage, "Sign in")).toBeVisible();
    await expect(otherBrowserPage.locator("[data-entry-note]")).toContainText("is set up already");
    await otherBrowserPage.context().close();

    // Chromium reports the refusal on the console itself, which no page can prevent.
    watch.consoleErrors = watch.consoleErrors.filter(
      ({ text, url }) => !text.includes("status of 400") || !url.endsWith("/api/v1/setup"),
    );
    expectPageStayedWithinTheHub(watch, origin);
  });
});

test.describe("without a session (AC-13)", () => {
  test.use({ storageState: { cookies: [], origins: [] } });

  test("the sign-in page shows at any address, and reads nothing else from the hub", async ({
    page,
    baseURL,
  }) => {
    const watch = await watchPage(page);
    for (const path of ["/", "/hosts", "/settings?section=zones", "/no/such/page"]) {
      watch.requestedUrls = [];
      await page.goto(path);
      await expect(heading(page, "Sign in")).toBeVisible();
      await expect(page).toHaveURL(path);
      await expect(page).toHaveTitle("Sign in · Elohim");
      const readPaths = new Set<string>();
      for (const url of watch.requestedUrls) {
        const { pathname } = new URL(url);
        if (pathname.startsWith("/api/")) readPaths.add(pathname);
      }
      expect([...readPaths].sort()).toEqual([
        "/api/v1/session",
        "/api/v1/session/step",
        "/api/v1/setup",
      ]);
    }
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("the sign-in page matches its baseline and passes axe, wide and narrow", async ({
    page,
  }) => {
    await page.goto("/hosts");
    await expect(page.getByLabel("Username")).toBeFocused();
    await expectNoAccessibilityViolations(page);
    await expect(page).toHaveScreenshot("sign-in.png");
    const mainBox = await boxOf(page, "main");
    expect(mainBox.x).toBeCloseTo((page.viewportSize()?.width ?? 0) * 0.4, 0);
    expect((await boxOf(page, "form")).width).toBe(280);

    // Below 768px the strip is a bar above the form.
    await page.setViewportSize({ width: 767, height: 800 });
    expect((await boxOf(page, "main")).x).toBe(0);
    await page.setViewportSize({ width: 390, height: 800 });
    await expectNoAccessibilityViolations(page);
    await expect(page).toHaveScreenshot("sign-in-narrow.png");
  });

  test("a hub that can't be reached at the start has a page of its own, which goes on by itself", async ({
    page,
  }) => {
    await page.route("**/api/v1/session", (route) => route.abort());
    await page.goto("/hosts");
    await expect(heading(page, "The hub isn't available")).toBeVisible();
    await expect(page.getByText("Couldn't reach the hub.")).toBeVisible();
    await expectNoAccessibilityViolations(page);
    await expect(page).toHaveScreenshot("hub-unreachable.png");
    await page.unroute("**/api/v1/session");
    await expect(heading(page, "Sign in")).toBeVisible({ timeout: 10_000 });
  });
});

test("signing in goes on to the address that was opened, never to another site (AC-13)", async ({
  page,
}) => {
  await withSecondFactor(page, async ({ origin: hubOrigin, secondFactor }) => {
    const { recoveryCodes } = secondFactor;
    const watch = await watchPage(page);
    const paths = [
      "/settings?section=zones",
      "/hosts?next=https://evil.example/&redirect=//evil.example",
      "/%5Cevil.example/hosts",
      // Clean, so it goes through the sign-in though it looks like another site.
      "/https:/evil.example",
      "/hosts#https://evil.example",
    ];
    for (const path of paths) {
      // Leaves the page first: without its cookie, the live channel of a page
      // that is still open is refused, which Firefox logs as an error.
      await page.goto("about:blank");
      await page.context().clearCookies();
      await page.goto(`${hubOrigin}${path}`);
      await expect(heading(page, "Sign in")).toBeVisible();
      const address = page.url();
      expect(new URL(address).origin).toBe(hubOrigin);
      await signInWithRecoveryCode(page, recoveryCodes.pop());
      await expect(accountButton(page)).toBeVisible();
      expect(page.url()).toBe(address);
    }

    expectPageStayedWithinTheHub(watch, hubOrigin);
  });
});

test("a path that isn't in its plain form gets a 404 and never reaches the sign-in page (AC-13)", async ({
  page,
}) => {
  await withOwnHub(page, async (hubOrigin) => {
    const watch = await watchPage(page);
    // Start on a page of the hub, so "stayed on the hub" is about these paths.
    await page.context().clearCookies();
    await page.goto(`${hubOrigin}/`);
    await expect(heading(page, "Sign in")).toBeVisible();
    // "//", "/./" and "/../" aren't addresses in the app; the hub answers 404 and
    // doesn't lead to the sign-in page, so none of these can be an open redirect
    // to another site. Firefox shows an error page of its own for a problem+json
    // 404, and page.goto fails, so the answer is caught with waitForResponse.
    for (const path of ["//evil.example/hosts", "/https://evil.example"]) {
      const answered = page.waitForResponse(`${hubOrigin}${path}`);
      await page.goto(`${hubOrigin}${path}`).catch(() => undefined);
      expect((await answered).status()).toBe(404);
      expect(new URL(page.url()).origin).toBe(hubOrigin);
    }
    // Nothing was requested from another site. The browser's own console error
    // about the 404 is expected, so expectPageStayedWithinTheHub isn't used here.
    for (const requested of watch.requestedUrls) expect(new URL(requested).origin).toBe(hubOrigin);
    expect(watch.contentSecurityPolicyViolations).toEqual([]);
  });
});

test("after signing in the focus is on the page's heading, and reload and Back need no sign-in", async ({
  page,
}) => {
  await withSecondFactor(page, async ({ origin: hubOrigin, secondFactor }) => {
    const { recoveryCodes } = secondFactor;
    await page.context().clearCookies();
    await page.goto(`${hubOrigin}/hosts`);
    await signInWithRecoveryCode(page, recoveryCodes.pop());
    await expect(heading(page, "Hosts")).toBeFocused();
    await page.getByRole("link", { name: "Settings" }).click();
    await expect(heading(page, "Settings")).toBeVisible();
    await page.goBack();
    await expect(heading(page, "Hosts")).toBeVisible();
    await page.reload();
    await expect(heading(page, "Hosts")).toBeVisible();

    // After signing out, Back and a reload show no page of the app.
    await page.getByRole("link", { name: "Settings" }).click();
    await signOut(page);
    await expect(heading(page, "Sign in")).toBeVisible();
    await expect(page.locator("[data-entry-note]")).toHaveText("You're signed out.");
    await expect(page).toHaveURL(`${hubOrigin}/`);
    await page.goBack();
    await expect(page).toHaveURL(/\/settings/);
    await expect(heading(page, "Sign in")).toBeVisible();
    await page.reload();
    await expect(heading(page, "Sign in")).toBeVisible();
    await expect(page.getByRole("navigation")).toHaveCount(0);
  });
});

test("a wrong password says so, and too many of them have to wait (AC-13)", async ({ page }) => {
  await withOwnHub(page, async (hubOrigin) => {
    await page.context().clearCookies();
    await page.goto(hubOrigin);
    await enterPassword(page, "wrong");
    const password = page.getByLabel("Password");
    await expect(password).toHaveAttribute("aria-invalid", "true");
    await expect(password).toBeFocused();
    await expect(password).toHaveAccessibleDescription("The username or the password is wrong.");
    await expectNoAccessibilityViolations(page);

    // The fifth failure begins the wait, which the sixth attempt runs into.
    const failure = page.locator("[data-attempt-failure]");
    for (let attempt = 2; attempt <= 5; attempt += 1) {
      const answered = page.waitForResponse(
        (response) =>
          response.url().endsWith("/api/v1/session") && response.request().method() === "POST",
      );
      await page.getByRole("button", { name: "Sign in" }).click();
      expect((await answered).status()).toBe(400);
      await expect(page.getByRole("button", { name: "Sign in" })).not.toHaveAttribute(
        "aria-disabled",
        "true",
      );
    }
    await enterPassword(page);
    await expect(failure).toHaveText(
      /^Too many attempts have failed\. Try again in (1 minute|\d+ seconds)\. The hub sees your address as 127\.0\.0\.1\.$/,
    );
    // It counts down. Compared, since a look now and then can miss any one second.
    const secondsLeft = async () => {
      const [, count, unit] =
        /Try again in (\d+) (minute|second)/.exec(await failure.innerText()) ?? [];
      return Number(count) * (unit === "minute" ? 60 : 1);
    };
    const firstSecondsLeft = await secondsLeft();
    await expect.poll(secondsLeft).toBeLessThan(firstSecondsLeft);
    await expect(page.getByText("login allow")).toHaveCount(0);
    await expectNoAccessibilityViolations(page);
    await expect(password).toHaveValue(Maple.password);
  });
});

test("the tabs of a browser are signed in and out together (AC-13)", async ({ page, context }) => {
  await withSecondFactor(page, async ({ origin: hubOrigin, secondFactor }) => {
    const { recoveryCodes } = secondFactor;
    await page.goto(`${hubOrigin}/settings/zones/new`);
    await page.getByLabel("Name").fill("Lab");
    const dialogs: string[] = [];
    page.on("dialog", (dialog) => {
      dialogs.push(dialog.type());
      void dialog.dismiss();
    });
    // The question before leaving is open when the session ends.
    await page.getByRole("link", { name: "Overview" }).click();
    await expect(page.getByRole("alertdialog")).toBeVisible();

    const secondTab = await context.newPage();
    await secondTab.goto(`${hubOrigin}/account`);
    await signOut(secondTab);
    await expect(heading(secondTab, "Sign in")).toBeVisible();
    await expect(heading(page, "Sign in")).toBeVisible();
    await expect(page.getByRole("alertdialog")).toHaveCount(0);
    await expect(page.locator("[data-entry-note]")).toHaveText(
      "Your session has ended. Anything that wasn't saved is lost.",
    );
    await expect(page).toHaveURL(`${hubOrigin}/settings/zones/new`);
    // The dialog has left nothing in the way of the page.
    await expect(page.getByLabel("Username")).toBeFocused();
    await expectNoAccessibilityViolations(page);

    await signInWithRecoveryCode(page, recoveryCodes.pop());
    await expect(heading(page, "New zone")).toBeVisible();
    await expect(page.getByLabel("Name")).toHaveValue("");
    await expect(heading(secondTab, "Overview")).toBeVisible();
    expect(dialogs).toEqual([]);
  });
});

test("the user's account has the password change, which signs the other sessions out (AC-14)", async ({
  page,
  context,
  browser,
}) => {
  await withSecondFactor(page, async ({ origin: hubOrigin, secondFactor }) => {
    const { recoveryCodes } = secondFactor;
    const watch = await watchPage(page);
    const otherBrowserPage = await openInAnotherBrowser(browser, `${hubOrigin}/hosts`);
    await signInWithRecoveryCode(otherBrowserPage, recoveryCodes.pop());
    await expect(heading(otherBrowserPage, "Hosts")).toBeVisible();
    const secondTab = await context.newPage();
    await secondTab.goto(`${hubOrigin}/hosts`);
    await expect(heading(secondTab, "Hosts")).toBeVisible();

    await page.goto(hubOrigin);
    await accountButton(page).click();
    await page.getByRole("link", { name: "Your account" }).click();
    await expect(heading(page, "Your account")).toBeVisible();
    await expectNoAccessibilityViolations(page);
    await expect(page.locator("main")).toHaveScreenshot("account.png");
    await page.getByLabel("Current password").fill(Maple.password);
    await page.getByLabel("New password").fill(NewPassword);
    await page.getByLabel("Repeat password").fill(NewPassword);
    await page.getByRole("button", { name: "Change password" }).click();
    await expect(
      page.getByText("Your password was changed, and your other sessions were signed out."),
    ).toBeVisible();
    for (const label of ["Current password", "New password", "Repeat password"])
      await expect(page.getByLabel(label)).toHaveValue("");
    await expectNoAccessibilityViolations(page);

    // The other browser learns of it as soon as its tab is looked at; this one's tabs carry on.
    await otherBrowserPage.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
    await expect(heading(otherBrowserPage, "Sign in")).toBeVisible();
    await secondTab.reload();
    await expect(heading(secondTab, "Hosts")).toBeVisible();
    await signInWithRecoveryCode(otherBrowserPage, recoveryCodes.pop(), NewPassword);
    await expect(heading(otherBrowserPage, "Hosts")).toBeVisible();
    await otherBrowserPage.context().close();
    expectPageStayedWithinTheHub(watch, hubOrigin);
  });
});

test("the user's menu opens from the keyboard, passes axe, and shows the role (AC-14)", async ({
  page,
}) => {
  await page.goto("/hosts");
  await accountButton(page).focus();
  await expect(page.getByRole("tooltip")).toHaveText("Account: maple");
  await page.keyboard.press("Enter");
  const menu = page.getByRole("dialog", { name: "Account" });
  await expect(menu).toContainText("maple");
  await expect(menu).toContainText("Admin");
  await expect(menu.getByRole("link", { name: "Your account" })).toBeFocused();
  await expectNoAccessibilityViolations(page);
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  await expect(accountButton(page)).toBeFocused();

  await page.getByRole("button", { name: "Expand navigation" }).click();
  await expect(accountButton(page).getByText("Admin")).toBeVisible();
  await accountButton(page).click();
  await expectNoAccessibilityViolations(page);
});

test("signing out says that the user is still signed in when the hub doesn't answer (AC-14)", async ({
  page,
}) => {
  await page.goto("/hosts");
  await page.route("**/api/v1/session", (route) =>
    route.request().method() === "DELETE" ? route.abort() : route.continue(),
  );
  await signOut(page);
  await expect(heading(page, "Overview")).toBeVisible();
  const banner = page.locator("[data-banner]").filter({ hasText: "You're still signed in." });
  await expect(banner).toContainText("Couldn't reach the hub.");
  await expectNoAccessibilityViolations(page);
});

test("only what the user does counts as use of the session", async ({ page }) => {
  /** What each question who is signed in said of the user's presence. */
  const presences: (string | undefined)[] = [];
  page.on("request", (request) => {
    if (request.url().endsWith("/api/v1/session"))
      presences.push(request.headers()["elohim-user-present"]);
  });
  /** What the loaded page's own question said: the page before it may ask once more as it goes. */
  const presenceAtLoad = async (load: () => Promise<unknown>) => {
    await load();
    await expect(heading(page, "Hosts")).toBeVisible();
    return presences.at(-1);
  };
  const presenceNow = async () => {
    const question = page.waitForRequest((request) => request.url().endsWith("/api/v1/session"));
    await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
    return (await question).headers()["elohim-user-present"];
  };

  // Opening the page counts, and a reload doesn't.
  expect(await presenceAtLoad(() => page.goto("/hosts"))).toBe("true");
  expect(await presenceAtLoad(() => page.reload())).toBeUndefined();
  await page.evaluate(() => {
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "x" }));
    window.dispatchEvent(new WheelEvent("wheel"));
    window.dispatchEvent(new Event("scroll"));
  });
  expect(await presenceNow()).toBeUndefined();
  // The browser may be a moment later with the wheel than Playwright.
  await page.mouse.wheel(0, 10);
  await expect.poll(presenceNow).toBe("true");
  expect(await presenceAtLoad(() => page.reload())).toBeUndefined();
  await page.keyboard.press("Shift");
  await expect.poll(presenceNow).toBe("true");
});
