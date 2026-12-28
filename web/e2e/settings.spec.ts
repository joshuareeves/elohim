import { expect, type Page, test } from "@playwright/test";

import type { components } from "../src/api/openapi.gen";
import { fixtureEnd } from "../src/fixtures/metricSeries";
import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  watchPage,
  withOwnHub,
} from "./support";

// m1/settings-screens AC-3, AC-4 and AC-7: Agent distribution with the release
// status, and Developer mode. What stores something has a hub of its own. And
// AC-11's pictures of them, from made-up answers at a fixed time.

const ExampleSettings: components["schemas"]["Settings"] = {
  releaseFilesUrl: "https://releases.example.com/elohim",
  releaseRedirectServers: ["release-assets.example.com"],
  agentImageRepository: "registry.example.com/elohim-agent",
  hubAddress: "192.0.2.10",
  metricsRawRetentionHours: 24,
  metricsOneMinuteRetentionHours: 168,
  metricsTenMinuteRetentionHours: 720,
  developerMode: true,
  backupIncludesMetricHistory: true,
};

/** Answers for the settings and the release in the hub's place: the test hub is a development build. */
async function serveRelease(page: Page, release: components["schemas"]["ReleaseStatus"]) {
  await page.clock.setFixedTime(fixtureEnd);
  await page.route("**/api/v1/settings", (route) => route.fulfill({ json: ExampleSettings }));
  await page.route("**/api/v1/release", (route) => route.fulfill({ json: release }));
}

test.describe("Agent distribution", () => {
  test("stores what the hub takes, and shows at its field what the hub refuses", async ({
    page,
  }) => {
    await withOwnHub(page, async (hubOrigin) => {
      const watch = await watchPage(page);
      await page.goto(`${hubOrigin}/settings?section=agent-distribution`);
      await expect(page.getByText("This hub is a development build")).toBeVisible();
      await expectNoAccessibilityViolations(page);

      const hubAddress = page.getByRole("textbox", { name: "Hub address" });
      const saveBar = page.getByRole("region", { name: "Unsaved changes" });
      await hubAddress.fill("hub.example.com");
      await expectNoAccessibilityViolations(page);
      await saveBar.getByRole("button", { name: "Save" }).click();
      await expect(hubAddress).toHaveAttribute("aria-invalid", "true");
      await expect(hubAddress).toBeFocused();
      await expectNoAccessibilityViolations(page);

      await hubAddress.fill("192.0.2.10");
      await saveBar.getByRole("button", { name: "Save" }).click();
      await expect(saveBar).toBeHidden();
      await page.reload();
      await expect(hubAddress).toHaveValue("192.0.2.10");

      // Chromium reports the refusal on the console itself, which no page can prevent.
      watch.consoleErrors = watch.consoleErrors.filter(
        ({ text, url }) => !text.includes("status of 400") || !url.endsWith("/api/v1/settings"),
      );
      expectPageStayedWithinTheHub(watch, hubOrigin);
    });
  });

  // m2/accounts-and-sessions AC-18.
  test("changes the redirect servers, refuses a wrong one, and goes back to the default", async ({
    page,
  }) => {
    await withOwnHub(page, async (hubOrigin) => {
      const watch = await watchPage(page);
      await page.goto(`${hubOrigin}/settings?section=agent-distribution`);
      const servers = page.getByRole("textbox", { name: "Redirect servers" });
      const useDefault = page.getByRole("button", { name: "Use the default" });
      const saveBar = page.getByRole("region", { name: "Unsaved changes" });
      const save = async () => {
        await saveBar.getByRole("button", { name: "Save" }).click();
        await expect(saveBar).toBeHidden();
      };
      await expect(servers).toHaveValue("release-assets.githubusercontent.com");
      await expect(useDefault).toHaveAttribute("aria-disabled", "true");
      await expect(useDefault).toHaveAccessibleDescription("The field shows the default.");

      await servers.fill("Files.example.com:8443\n\n https://mirror.example.com ");
      await saveBar.getByRole("button", { name: "Save" }).click();
      await expect(servers).toHaveAttribute("aria-invalid", "true");
      await expect(servers).toBeFocused();
      await expect(servers).toHaveAccessibleDescription(/^Entry 2 isn't a server\./);
      await expect(servers).toHaveValue("Files.example.com:8443\nhttps://mirror.example.com");
      await expectNoAccessibilityViolations(page);

      await servers.fill("Files.example.com:8443\nmirror.example.com:443");
      await save();
      await page.reload();
      await expect(servers).toHaveValue("files.example.com:8443\nmirror.example.com");

      await servers.fill("");
      await save();
      await page.reload();
      await expect(page.getByLabel("Release files URL")).toBeVisible();
      await expect(servers).toHaveValue("");
      await expect(useDefault).not.toHaveAttribute("aria-disabled", "true");

      await useDefault.click();
      await expect(servers).toHaveValue("release-assets.githubusercontent.com");
      await save();
      await page.reload();
      await expect(servers).toHaveValue("release-assets.githubusercontent.com");
      await expect(useDefault).toHaveAttribute("aria-disabled", "true");

      // Chromium reports the refusal on the console itself, which no page can prevent.
      watch.consoleErrors = watch.consoleErrors.filter(
        ({ text, url }) => !text.includes("status of 400") || !url.endsWith("/api/v1/settings"),
      );
      expectPageStayedWithinTheHub(watch, hubOrigin);
    });
  });

  test("says that the hub's release is verified, and matches its baseline", async ({ page }) => {
    await serveRelease(page, {
      status: "verified",
      version: "v0.3.0",
      fetchedAt: fixtureEnd,
      artifacts: [],
    });
    await page.goto("/settings?section=agent-distribution");
    await expect(page.locator('[data-panel="release"]')).toContainText("Verified");
    await expect(page.locator("[data-banner]")).toHaveCount(0);
    await expect(page.getByLabel("Hub address")).toHaveValue(ExampleSettings.hubAddress ?? "");
    await expect(page.locator("main")).toHaveScreenshot("settings-distribution-verified.png");
    await expectNoAccessibilityViolations(page);
  });

  test("has a banner above the form while the hub can't get its release, and matches its baseline", async ({
    page,
  }) => {
    await serveRelease(page, {
      status: "failed",
      version: "v0.3.0",
      reason: "redirectRefused",
      artifacts: [],
    });
    await page.goto("/settings?section=agent-distribution");
    const banner = page.locator("[data-banner]");
    await expect(banner).toContainText("redirected to a server that isn't allowed");
    const bannerBox = await banner.boundingBox();
    const formBox = await page.locator('[data-panel="distribution"]').boundingBox();
    expect((bannerBox?.y ?? 0) + (bannerBox?.height ?? 0)).toBeLessThan(formBox?.y ?? 0);
    await expect(page.getByLabel("Hub address")).toHaveValue(ExampleSettings.hubAddress ?? "");
    await expect(page.locator("main")).toHaveScreenshot("settings-distribution-failed.png");
    await expectNoAccessibilityViolations(page);
  });
});

test.describe("Developer mode", () => {
  test("matches its baseline while it's on", async ({ page }) => {
    await page.route("**/api/v1/settings", (route) => route.fulfill({ json: ExampleSettings }));
    await page.goto("/settings?section=developer-mode");
    await expect(page.getByRole("switch", { name: "Developer mode" })).toBeChecked();
    await expect(page.locator("main")).toHaveScreenshot("settings-developer-mode.png");
  });

  test("turns on at once, and asks before turning off", async ({ page }) => {
    await withOwnHub(page, async (hubOrigin) => {
      const watch = await watchPage(page);
      await page.goto(`${hubOrigin}/settings?section=developer-mode`);
      const toggle = page.getByRole("switch", { name: "Developer mode" });
      await expect(toggle).not.toBeChecked();
      await expectNoAccessibilityViolations(page);

      // By its label, as by the switch itself, and without Save.
      await page.locator("label", { hasText: "Developer mode" }).click();
      await expect(toggle).toBeChecked();
      await expect(toggle).not.toHaveAttribute("aria-disabled", "true");
      await expectNoAccessibilityViolations(page);
      await page.reload();
      await expect(toggle).toBeChecked();

      const dialog = page.getByRole("alertdialog", { name: "Turn off developer mode?" });
      await toggle.focus();
      await page.keyboard.press("Space");
      await expect(dialog).toContainText("No host has the diagnostics module enabled.");
      await expectNoAccessibilityViolations(page);
      await page.keyboard.press("Escape");
      await expect(dialog).toBeHidden();
      await expect(toggle).toBeChecked();
      await expect(toggle).toBeFocused();

      await toggle.click();
      await dialog.getByRole("button", { name: "Turn off developer mode" }).click();
      await expect(toggle).not.toBeChecked();
      // It shows off as soon as the hub is asked, and is disabled until the hub
      // has answered: a reload before that would cut the change off.
      await expect(toggle).not.toHaveAttribute("aria-disabled", "true");
      await page.reload();
      await expect(toggle).not.toBeChecked();
      expectPageStayedWithinTheHub(watch, hubOrigin);
    });
  });
});
