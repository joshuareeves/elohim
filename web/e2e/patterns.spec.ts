import { expect, test } from "@playwright/test";

import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  FixturePagesHub,
  watchPage,
} from "./support";

test.use(FixturePagesHub);

// AC-4: the list pattern, end to end.
test.describe("list pattern", () => {
  test("opens needs-attention-first with problem rows worded and explained", async ({
    page,
    baseURL,
  }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/list");
    const rows = page.locator("tbody");

    await expect(rows.first()).toContainText("Down");
    await expect(rows.first()).toContainText("No heartbeat for 12 minutes");
    await expect(page.getByText("1–20 of 23")).toBeVisible();
    // Deliberately-off rows sort last, which is the second page here.
    await page.getByRole("button", { name: "Next page" }).click();
    await expect(rows.last()).toContainText("Deliberately off");
    await expect(rows.last()).toContainText("Paused since 3 March");
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("remembers the layout per list across reloads", async ({ page, baseURL }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/list");
    await page.getByRole("button", { name: "Tile layout" }).click();
    await expect(page.getByRole("button", { name: "Sort by" })).toBeVisible();
    await page.reload();

    await expect(page.getByRole("button", { name: "Tile layout" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await expect(page.locator("table")).toHaveCount(0);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("filters with a status chip and searches", async ({ page, baseURL }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/list");
    await page.getByRole("button", { name: "Status" }).click();
    await page.getByLabel("Down", { exact: true }).check();
    await expect(page.getByRole("button", { name: "Remove filter Status: Down" })).toBeVisible();
    await expect(page.locator("tbody")).toHaveCount(2);

    await page.getByRole("button", { name: "Remove filter Status: Down" }).click();
    await page.getByRole("searchbox", { name: "Search examples" }).fill("example-0");
    await expect(page.locator("tbody")).toHaveCount(9);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("shows a Warning load error with Retry, and axe passes", async ({ page, baseURL }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/list?state=error");
    const alert = page.getByRole("alert");

    await expect(alert).toContainText("Couldn't load examples");
    await expect(alert).toContainText("The hub didn't answer within 10 s.");
    await expect(alert).toHaveClass(/bg-warning-tint/);
    await expect(alert).not.toHaveClass(/down/);
    await expectNoAccessibilityViolations(page);
    await alert.getByRole("button", { name: "Retry" }).click();
    await expect(page.locator("tbody").first()).toBeVisible();
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("closes a menu with Escape and puts focus back on its button", async ({ page, baseURL }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/list");
    const view = page.getByRole("button", { name: "View" });
    await view.click();
    await expect(page.getByRole("dialog", { name: "View" })).toBeVisible();
    await page.keyboard.press("Escape");

    await expect(page.getByRole("dialog", { name: "View" })).toHaveCount(0);
    await expect(view).toBeFocused();
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("has no axe violations in table, tiles and with menus open", async ({ page, baseURL }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/list");
    await expectNoAccessibilityViolations(page);

    await page.getByRole("button", { name: "View" }).click();
    await expectNoAccessibilityViolations(page);

    await page.getByRole("button", { name: "Tile layout" }).click();
    await page.getByRole("button", { name: "Sort by" }).click();
    await expectNoAccessibilityViolations(page);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });
});

// AC-5: the object page pattern, end to end.
test.describe("object page pattern", () => {
  test("shows the Save bar only once something changes, and validates inline", async ({
    page,
    baseURL,
  }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/object/example-01");
    await expect(page.getByRole("region", { name: "Unsaved changes" })).toHaveCount(0);

    await page.getByLabel("Retention (days)").fill("0");
    const bar = page.getByRole("region", { name: "Unsaved changes" });
    await expect(bar).toBeVisible();
    await expect(page.getByText("Enter a whole number of days from 1 to 365.")).toBeVisible();
    await expect(bar.getByRole("button", { name: "Save" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await expect(page.getByLabel("Retention (days)")).toHaveAttribute("aria-invalid", "true");

    await page.getByLabel("Retention (days)").fill("90");
    await bar.getByRole("button", { name: "Save" }).click();
    await expect(bar).toHaveCount(0);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("discards edits from the Save bar", async ({ page, baseURL }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/object/example-01");
    await page.getByLabel("Name").fill("renamed");
    await page.getByRole("button", { name: "Discard" }).click();

    await expect(page.getByLabel("Name")).toHaveValue("example-01");
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("asks before leaving with unsaved changes", async ({ page, baseURL }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/object/example-01");
    await page.getByLabel("Name").fill("renamed");
    await page.getByRole("link", { name: "Hosts" }).click();

    const dialog = page.getByRole("alertdialog", { name: "Leave without saving?" });
    await expect(dialog).toBeVisible();
    await expectNoAccessibilityViolations(page);
    await dialog.getByRole("button", { name: "Keep editing" }).click();
    await expect(page).toHaveURL("/fixtures/object/example-01");

    await page.getByRole("link", { name: "Hosts" }).click();
    await page.getByRole("button", { name: "Discard changes and leave" }).click();
    await expect(page).toHaveURL("/hosts");
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("shows a disabled action with its reason, and a banner with its fix action", async ({
    page,
    baseURL,
  }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/object/example-05");
    const remove = page.getByRole("button", { name: /^Delete/ });

    await expect(remove).toHaveAttribute("aria-disabled", "true");
    await remove.focus();
    await expect(page.getByRole("tooltip")).toHaveText(
      "Deleting is not available in this fixture.",
    );

    const banner = page.getByRole("alert");
    await expect(banner).toContainText("No heartbeat for 12 minutes");
    await banner.getByRole("button", { name: "Retry now" }).click();
    // Its live region stays, empty, for the next banner.
    await expect(banner).toHaveText("");
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("confirms a one-shot action in a dialog", async ({ page, baseURL }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/object/example-01");
    await page.getByRole("button", { name: "Restart" }).click();
    const dialog = page.getByRole("alertdialog", { name: "Restart example?" });

    await expect(dialog).toBeVisible();
    await dialog.getByRole("button", { name: "Restart" }).click();
    await expect(dialog).toHaveCount(0);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("has no axe violations as it opens, and with a dirty, invalid page", async ({
    page,
    baseURL,
  }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/object/example-05");
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    await expectNoAccessibilityViolations(page);
    await page.getByLabel("Name").fill("");
    await expect(page.getByText("Enter a name.")).toBeVisible();
    await expectNoAccessibilityViolations(page);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });
});
