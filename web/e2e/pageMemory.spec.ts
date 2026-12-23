import {
  type Browser,
  expect,
  type JSHandle,
  type Page,
  type PlaywrightWorkerArgs,
  test,
} from "@playwright/test";

import { expectNoAccessibilityViolations, Maple, withViewer } from "./support";

// m2/accounts-and-sessions AC-13, "A page that the browser brings back from its
// memory": it's hidden until the hub has said who is signed in.

/** The channel over which the account page says what shows of it after going back to it. */
const ReportChannel = "what-the-page-shows";
/** The report of a page that the browser loaded again: it had thrown it out of its memory. */
const LoadedAgainReport = "loaded again";

/** Runs in a page before the app: after going back to it, reports what shows, at first and at each change. */
function reportOnceBack({
  channelName,
  loadedAgainReport,
}: {
  channelName: string;
  loadedAgainReport: string;
}) {
  const report = (text: string) => {
    // Only for the message: a page with an open channel may be thrown out of the memory.
    const channel = new BroadcastChannel(channelName);
    channel.postMessage(text);
    channel.close();
  };
  const reportWhatShows = () => {
    const texts: string[] = [];
    for (const element of document.querySelectorAll("h1, input[name=newPassword]")) {
      if (getComputedStyle(element).visibility !== "visible") continue;
      texts.push(element instanceof HTMLInputElement ? element.value : element.textContent);
    }
    if (document.activeElement instanceof HTMLInputElement)
      texts.push(`focus on ${document.activeElement.name}`);
    report(texts.join(", "));
  };
  window.addEventListener("pageshow", ({ persisted }) => {
    const [navigation] = performance.getEntriesByType("navigation");
    if (persisted) {
      reportWhatShows();
      new MutationObserver(reportWhatShows).observe(document.body, {
        attributes: true,
        childList: true,
        subtree: true,
      });
    } else if ((navigation as PerformanceNavigationTiming).type === "back_forward")
      report(loadedAgainReport);
  });
}

/** Starts a browser that keeps pages in its memory: Playwright turns that off, and its small Chromium can't. */
function launchWithMemory({
  playwright,
  browserName,
}: Pick<PlaywrightWorkerArgs, "playwright"> & { browserName: string }): Promise<Browser> {
  return browserName === "firefox"
    ? playwright.firefox.launch({ firefoxUserPrefs: { "fission.bfcacheInParent": true } })
    : playwright.chromium.launch({
        channel: "chromium",
        ignoreDefaultArgs: ["--disable-back-forward-cache"],
      });
}

/**
 * Leaves the account page with something typed, runs `meanwhile`, and goes back.
 * Resolves with the reports of what showed from then on, in their order, which
 * grow. Another tab collects them, since Playwright loses hold of a page that
 * comes from the memory. `signedInPage` is signed in to the hub.
 */
async function leaveAndComeBack(
  browser: Browser,
  signedInPage: Page,
  hubOrigin: string,
  meanwhile: () => Promise<void>,
): Promise<JSHandle<string[]>> {
  const context = await browser.newContext({
    storageState: await signedInPage.context().storageState(),
  });
  const observingPage = await context.newPage();
  await observingPage.goto(`${hubOrigin}/account`);
  const reports = await observingPage.evaluateHandle((channelName) => {
    const texts: string[] = [];
    new BroadcastChannel(channelName).addEventListener("message", ({ data }) => {
      texts.push(String(data));
    });
    return texts;
  }, ReportChannel);

  const page = await context.newPage();
  await page.addInitScript(reportOnceBack, {
    channelName: ReportChannel,
    loadedAgainReport: LoadedAgainReport,
  });
  await page.goto(`${hubOrigin}/account`);
  await page.getByLabel("New password").fill("typed");
  // Chromium seldom keeps a page that is left at once.
  await page.waitForTimeout(500);
  await page.goto(`${hubOrigin}/api/v1/setup`);
  await meanwhile();
  await page.waitForTimeout(500);
  // Never resolves if the page comes from the memory, and fails as the browser closes.
  page.goBack().catch(() => undefined);
  return reports;
}

for (const { title, isSignedOutMeanwhile, lastReport } of [
  {
    title: "shows again as it was for the same user",
    isSignedOutMeanwhile: false,
    lastReport: "Your account, typed, focus on newPassword",
  },
  {
    title: "never shows once nobody is signed in",
    isSignedOutMeanwhile: true,
    lastReport: "Sign in, focus on username",
  },
]) {
  test(`a page that comes back from the browser's memory ${title}`, async ({
    page,
    playwright,
    browserName,
  }) => {
    test.setTimeout(90_000);
    // Whom the password alone signs in, as often as it takes.
    await withViewer(page, async (hubOrigin) => {
      const sessionUrl = `${hubOrigin}/api/v1/session`;
      const browser = await launchWithMemory({ playwright, browserName });
      try {
        let reports: JSHandle<string[]> | undefined;
        // Only until the browser has really used its memory, which is up to it.
        // What it showed then is checked once.
        await expect(async () => {
          const signInResponse = await page.request.post(sessionUrl, { data: Maple });
          expect(signInResponse.status()).toBe(201);
          reports = await leaveAndComeBack(browser, page, hubOrigin, async () => {
            if (!isSignedOutMeanwhile) return;
            expect((await page.request.delete(sessionUrl)).status()).toBe(204);
          });
          await expect.poll(async () => (await reports?.jsonValue())?.length).toBeGreaterThan(0);
          expect(await reports.jsonValue()).not.toContain(LoadedAgainReport);
        }).toPass({ timeout: 60_000 });

        await expect.poll(async () => (await reports?.jsonValue())?.at(-1)).toBe(lastReport);
        const [firstReport, ...laterReports] = (await reports?.jsonValue()) ?? [];
        expect(firstReport, "what showed as the page came back").not.toMatch(/Your account|typed/);
        if (isSignedOutMeanwhile)
          for (const report of laterReports) expect(report).not.toContain("Your account");
      } finally {
        await browser.close();
      }
    });
  });
}

/**
 * Hides the page as one that came back from the memory, with a hub that can't
 * be reached until the test ends the route. The events are made up, since
 * Playwright loses hold of a page that really comes from there.
 */
async function coverWithoutHub(page: Page): Promise<void> {
  await page.route("**/api/v1/session", (route) => route.abort());
  await page.evaluate(() => {
    for (const name of ["pagehide", "pageshow"])
      window.dispatchEvent(new PageTransitionEvent(name, { persisted: true }));
  });
}

test("a page back from the browser's memory stays hidden while the hub can't be reached, and offers Retry", async ({
  page,
}) => {
  await page.goto("/account");
  await page.getByLabel("New password").fill("typed");
  await coverWithoutHub(page);
  await expect(page.getByRole("heading", { name: "The hub isn't available" })).toBeVisible();
  await expect(page.getByText("Your account")).toBeHidden();
  await expect(page.getByRole("navigation")).toHaveCount(0);
  await expectNoAccessibilityViolations(page);

  await page.unroute("**/api/v1/session");
  await page.getByRole("button", { name: "Retry" }).click();
  await expect(page.getByRole("heading", { name: "Your account" })).toBeVisible();
  await expect(page.getByLabel("New password")).toHaveValue("typed");
  await expect(page.getByLabel("New password")).toBeFocused();
});

test("Retry works from the keyboard over a page with an open dialog, which then works as before", async ({
  page,
}) => {
  await page.goto("/settings/zones/new");
  await page.getByLabel("Name").fill("Lab");
  await page.getByRole("link", { name: "Overview" }).click();
  const dialog = page.getByRole("alertdialog");
  const keepEditingButton = dialog.getByRole("button", { name: "Keep editing" });
  await expect(keepEditingButton).toBeFocused();
  await coverWithoutHub(page);

  // By role, as a screen reader finds it: not what the dialog marks as inactive.
  const retryButton = page.getByRole("button", { name: "Retry" });
  await expect(retryButton).toBeVisible();
  await expect(dialog).toHaveCount(0);
  await expectNoAccessibilityViolations(page);
  // Escape is for the dialog, which nobody can see now.
  await page.keyboard.press("Escape");
  await page.keyboard.press("Tab");
  await expect(retryButton).toBeFocused();
  await page.keyboard.press("Escape");
  await page.unroute("**/api/v1/session");
  await page.keyboard.press("Enter");

  await expect(keepEditingButton).toBeFocused();
  await expect(retryButton).toHaveCount(0);
  await page.keyboard.press("Tab");
  await expect(dialog.getByRole("button", { name: "Discard changes and leave" })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(keepEditingButton).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(page.getByLabel("Name")).toHaveValue("Lab");
  await expect(page).toHaveURL("/settings/zones/new");
  await expect(page.getByRole("link", { name: "Overview" })).toBeFocused();
});
