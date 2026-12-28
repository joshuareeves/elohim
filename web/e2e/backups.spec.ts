import { mkdir } from "node:fs/promises";

import { expect, type Page, test } from "@playwright/test";

import {
  type BackupsAnswer,
  ExampleBackupName,
  exampleBackups,
  exampleBackupsWithoutAny,
  exampleReplacedData,
} from "../src/testing/exampleBackups";
import {
  authenticatorCode,
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  signInWithRecoveryCode,
  watchPage,
  withBackupFolder,
  wrongAuthenticatorCode,
} from "./support";

// m2/backup AC-2, AC-12, AC-13, and of AC-5 "the page says why it failed": Settings →
// Backups. Once with a real hub, from the missing folder to the restored hub's sign-in
// page, and then its pictures, from made-up answers. src/App.backups.test.ts has every state.

const BackupsPath = "/settings?section=backups";
const PhoneSize = { width: 390, height: 844 };

const panel = (page: Page, id: string) => page.locator(`[data-panel="${id}"]`);
const heading = (page: Page, name: string) => page.getByRole("heading", { level: 1, name });
const press = (page: Page, name: string) => page.getByRole("button", { name, exact: true }).click();
const choices = (page: Page) => page.getByLabel("Backup to restore");
const dialog = (page: Page) => page.getByRole("alertdialog");
const codeField = (page: Page) => dialog(page).getByRole("textbox");

test("a hub is backed up and restored, and every tab ends on the sign-in page (AC-2, AC-12, AC-13)", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withBackupFolder(page, async ({ origin, secondFactor }, backupPath) => {
    const watch = await watchPage(page);
    await page.goto(`${origin}${BackupsPath}`);
    await expect(
      panel(page, "back-up").getByRole("paragraph").getByText("The backup folder is missing."),
    ).toBeVisible();
    await expectNoAccessibilityViolations(page);

    // Without a reload.
    await mkdir(backupPath, { mode: 0o700 });
    await expect(page.getByText("No backups yet.")).toBeVisible({ timeout: 15_000 });
    await press(page, "Back up now");
    await expect(page.getByText("The backup is done.")).toBeVisible({ timeout: 30_000 });
    await expect(panel(page, "back-up").locator("tbody tr")).toHaveCount(1);
    await expectNoAccessibilityViolations(page);

    // What the restored hub doesn't have.
    const zoneCreation = await page.request.post(`${origin}/api/v1/zones`, {
      data: { name: "Lab" },
    });
    expect(zoneCreation.status()).toBe(201);
    const otherTab = await page.context().newPage();
    await otherTab.goto(`${origin}/settings`);
    await expect(otherTab.getByRole("link", { name: "Lab" })).toBeVisible();

    await choices(page).selectOption({ index: 1 });
    await press(page, "Restore");
    await expect(codeField(page)).toBeFocused();
    await expectNoAccessibilityViolations(page);
    await codeField(page).fill(wrongAuthenticatorCode(secondFactor.key));
    await page.keyboard.press("Enter");
    await expect(codeField(page)).toHaveAccessibleDescription(/This code is wrong/);
    await expect(codeField(page)).toHaveValue("");
    await expectNoAccessibilityViolations(page);
    // The first code of the app was for setting it up.
    await codeField(page).fill(authenticatorCode(secondFactor.key, 1));
    await page.keyboard.press("Enter");

    const notePattern =
      /This hub was restored to .+\. Sign in with the password and the authenticator/;
    await expect(heading(page, "Sign in")).toBeVisible({ timeout: 40_000 });
    await expect(page.locator("[data-entry-note]")).toContainText(notePattern);
    await expectNoAccessibilityViolations(page);
    // It asks every minute, or once somebody comes back to it.
    await otherTab.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
    await expect(heading(otherTab, "Sign in")).toBeVisible({ timeout: 70_000 });
    await expect(otherTab.locator("[data-entry-note]")).toContainText(notePattern);
    await otherTab.close();

    await signInWithRecoveryCode(page, secondFactor.recoveryCodes[0]);
    await expect(page.getByText("Data from before the restore on")).toBeVisible();
    await expect(page).toHaveURL(`${origin}${BackupsPath}`);
    const zonesResponse = await page.request.get(`${origin}/api/v1/zones`);
    expect(await zonesResponse.json()).toEqual({ zones: [] });
    await press(page, "Delete");
    await expectNoAccessibilityViolations(page);
    await dialog(page).getByRole("button", { name: "Delete" }).click();
    await expect(page.getByText("Data from before the restore on")).toHaveCount(0);

    // The browsers report on the console what no page can prevent: the wrong code, the
    // session that ended with the old data, and a hub that is away while it starts again.
    const expectedErrorPattern = /status of 40[01]|net::ERR_|\/api\/v1\/live/;
    watch.consoleErrors = watch.consoleErrors.filter(
      ({ text }) => !expectedErrorPattern.test(text),
    );
    expectPageStayedWithinTheHub(watch, origin);
  });
});

/** Answers in the hub's place about its backups; `serve` changes them from then on. */
async function serveBackups(page: Page, firstAnswer: BackupsAnswer) {
  let answer: BackupsAnswer | undefined = firstAnswer;
  await page.route("**/api/v1/backups", (route) =>
    answer === undefined ? route.abort() : route.fulfill({ json: answer }),
  );
  await page.route("**/api/v1/settings", (route) =>
    route.fulfill({
      json: { backupIncludesMetricHistory: true, metricsTenMinuteRetentionHours: 720 },
    }),
  );
  await page.goto(BackupsPath);
  await expect(page.getByRole("switch")).toBeVisible();
  return {
    serve: (nextAnswer: BackupsAnswer | undefined) => {
      answer = nextAnswer;
    },
  };
}

/** That neither the page nor its cards are wider than the screen. */
async function expectNothingRunsOver(page: Page) {
  const wideElementTags = await page.evaluate(() => {
    const wideElementTags: string[] = [];
    for (const element of document.querySelectorAll(
      "html, main, [data-panel], [role=alertdialog]",
    )) {
      if (element.scrollWidth > element.clientWidth)
        wideElementTags.push(element.outerHTML.slice(0, 80));
    }
    return wideElementTags;
  });
  expect(wideElementTags).toEqual([]);
}

test("the page matches its baselines, on a desktop and on a phone (AC-12)", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1100 });
  await serveBackups(page, exampleBackups({ replacedData: exampleReplacedData() }));
  await choices(page).selectOption(ExampleBackupName);
  await choices(page).blur();
  await expectNoAccessibilityViolations(page);
  await expect(page.locator("main")).toHaveScreenshot("backups.png");
  await page.setViewportSize(PhoneSize);
  await expectNothingRunsOver(page);
  await expectNoAccessibilityViolations(page);
  await expect(page.locator("main")).toHaveScreenshot("backups-phone.png");
});

test("the page without a backup folder matches its baseline (AC-2)", async ({ page }) => {
  await serveBackups(page, exampleBackupsWithoutAny({ state: "notSetUp" }));
  await expectNoAccessibilityViolations(page);
  await expect(page.locator("main")).toHaveScreenshot("backups-without-folder.png");
});

test("long texts of the hub's wrap on a phone, and a failure matches its baseline (AC-5)", async ({
  page,
}) => {
  await page.setViewportSize(PhoneSize);
  const longWord = "x".repeat(200);
  await serveBackups(
    page,
    exampleBackups({
      lastFailure: {
        kind: "restore",
        startedAt: "2026-12-28T09:20:00Z",
        failedAt: "2026-12-28T09:22:00Z",
        restoredName: ExampleBackupName,
        reason: "the hub's disk has too little space",
        missingSpace: { replacedDataSize: 417_333_248, isReplacedDataLastWorking: true },
      },
      replacedData: exampleReplacedData({
        isLastWorking: true,
        problem: "other",
        reason: longWord,
      }),
      unreadableFiles: [{ name: `elohim-backup-${longWord}.tar`, reason: longWord }],
    }),
  );
  await expectNothingRunsOver(page);
  await expectNoAccessibilityViolations(page);
  await page.setViewportSize({ width: 1280, height: 1400 });
  await expectNothingRunsOver(page);
  await expect(panel(page, "restore")).toHaveScreenshot("restore-failed.png");
});

test("restoring works by keyboard, and its dialog and the restart match their baselines (AC-12, AC-13)", async ({
  page,
}) => {
  const hub = await serveBackups(page, exampleBackups());
  let sentBody: unknown;
  await page.route("**/api/v1/backups/restore", (route) => {
    sentBody = route.request().postDataJSON();
    hub.serve(undefined);
    return route.fulfill({ status: 202, body: "" });
  });
  await choices(page).selectOption(ExampleBackupName);
  await choices(page).focus();
  await page.keyboard.press("Tab");
  const restoreButton = panel(page, "restore").getByRole("button", { name: "Restore" });
  await expect(restoreButton).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(codeField(page)).toBeFocused();
  await expect(page).toHaveScreenshot("restore-dialog.png");
  await page.keyboard.press("Escape");
  await expect(dialog(page)).toHaveCount(0);
  await expect(restoreButton).toBeFocused();

  await page.keyboard.press("Enter");
  await page.setViewportSize(PhoneSize);
  await expectNothingRunsOver(page);
  await expectNoAccessibilityViolations(page);
  await expect(page).toHaveScreenshot("restore-dialog-phone.png");
  await page.setViewportSize({ width: 1280, height: 720 });
  await page.keyboard.type("123 456");
  await page.keyboard.press("Tab");
  await expect(dialog(page).getByRole("button", { name: "Cancel" })).toBeFocused();
  await page.keyboard.press("Tab");
  await page.keyboard.press("Enter");
  await expect(heading(page, "The hub is restarting…")).toBeFocused();
  // It would look like a field.
  await expect(heading(page, "The hub is restarting…")).toHaveCSS("outline-style", "none");
  expect(sentBody).toEqual({ name: ExampleBackupName, code: "123456" });
  await expect(dialog(page)).toHaveCount(0);
  await expectNoAccessibilityViolations(page);
  await expect(page).toHaveScreenshot("hub-restarting.png");
});
