import { expect, type Page, test } from "@playwright/test";

import { fixtureEnd } from "../src/fixtures/metricSeries";
import {
  exampleRestoreNotice,
  refusedHost,
  returnedHost,
  silentHost,
} from "../src/testing/exampleRestoredFleet";
import { expectNoAccessibilityViolations } from "./support";

// m2/backup AC-14: what only a browser can tell of the notice after a restore, from made-up answers.
// src/App.restoreNotice.test.ts has every state, and internal/hub's tests have real restores.

const banner = (page: Page) => page.locator('[data-panel="restore-notice"] [data-banner]');

async function openHosts(page: Page, machines: ReturnType<typeof refusedHost>[]) {
  await page.clock.setFixedTime(fixtureEnd);
  await page.route("**/api/v1/restore-notice", (route) =>
    route.fulfill({ json: exampleRestoreNotice() }),
  );
  await page.route("**/api/v1/machines", (route) =>
    route.fulfill({ json: { machines, nextChipColor: "aqua" } }),
  );
  await page.goto("/hosts");
  await expect(banner(page)).toBeVisible();
}

test("hosts that need a new token, and one that is silent, match their baseline and pass axe", async ({
  page,
}) => {
  const machines = [
    refusedHost("aspen"),
    refusedHost("birch"),
    refusedHost("cedar"),
    returnedHost("dogwood"),
    silentHost("elder"),
  ];
  await openHosts(page, machines);
  await expectNoAccessibilityViolations(page);
  await expect(banner(page)).toHaveScreenshot("restore-notice.png");
});

test("the notice once every host is back matches its baseline and passes axe", async ({ page }) => {
  await openHosts(page, [returnedHost("aspen")]);
  await expectNoAccessibilityViolations(page);
  await expect(banner(page)).toHaveScreenshot("restore-notice-calm.png");
});

test("many hosts with long names don't make a narrow page wider than it is", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const machines: ReturnType<typeof refusedHost>[] = [];
  for (let number = 1; number <= 20; number += 1)
    machines.push(refusedHost(`${String(number)}-${"x".repeat(60)}`));
  await openHosts(page, machines);
  await expect(banner(page).getByRole("link")).toHaveCount(20);
  const overflow = await page
    .locator("main")
    .evaluate((main) => main.scrollWidth - main.clientWidth);
  expect(overflow).toBe(0);
  // Reachable, below the text.
  const dismissButton = banner(page).getByRole("button", { name: "Dismiss" });
  await dismissButton.scrollIntoViewIfNeeded();
  await expect(dismissButton).toBeInViewport({ ratio: 1 });
});
