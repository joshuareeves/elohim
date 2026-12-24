import { expect, type Page, test } from "@playwright/test";

import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  FixturePagesHub,
  watchPage,
} from "./support";

test.use(FixturePagesHub);

// AC-8: a screen declaration rendered against the real hub.
test.describe("screen renderer", () => {
  test("renders a declared screen with data from the hub's API", async ({ page, baseURL }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/screen");
    await expect(page.getByRole("heading", { level: 1 })).toHaveText("Declaration fixture");
    // The hub-version stat reads /api/v1/version through its binding and pointer.
    const version = await (await page.request.get("/api/v1/version")).json();
    await expect(page.locator('[data-panel="hub-version"]')).toContainText(version.version);
    await expectNoAccessibilityViolations(page);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("keeps every other panel when one fails, and the failing one says why", async ({
    page,
    baseURL,
  }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/screen?section=machine");
    // The hub has no machine with the screen's ID: the panels with its metrics
    // fail on their own.
    const failing = page.getByRole("alert").and(page.locator('[data-panel="cpu"]'));
    await expect(failing).toContainText(
      "Couldn't load. The hub answered 404 Not Found: No machine has this ID.",
    );
    await expect(failing).not.toContainText("..");
    await expect(failing.getByRole("button", { name: "Retry" })).toBeVisible();
    // The stat beside them still shows the hub's version.
    const version = await (await page.request.get("/api/v1/version")).json();
    await expect(page.locator('[data-panel="state"]')).toContainText(version.version);
    await expectNoAccessibilityViolations(page);
    // Chromium reports each 404 on the console itself, which no page can
    // prevent. Only those of the metrics are expected.
    watch.consoleErrors = watch.consoleErrors.filter(
      ({ text, url }) =>
        !text.includes("status of 404") || !/\/api\/v1\/machines\/[^/?]+\/metrics\?/.test(url),
    );
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });
});

async function openGallerySection(page: Page, section: string) {
  await page.goto(`/fixtures/panels?section=${section}`);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Panel gallery");
  // Everything but the panel that never loads has settled.
  await expect(page.getByText("Loading…")).toHaveCount(section === "states" ? 1 : 0);
}

// AC-10: every panel type, with fixture data, as the guide draws it.
const PanelsBySection: [section: string, panelIds: string[]][] = [
  [
    "public",
    [
      "open-hosts",
      "problem-banner",
      "fleet-summary",
      "var-disk",
      "agent-version",
      "cpu",
      "network",
      "memory",
      "disks",
      "hosts",
      "connection-check",
      "bundle",
    ],
  ],
  // Its host tiles and overview are pictured on Hosts and the Overview, with a
  // host in each state (hosts.spec.ts, overview.spec.ts).
  ["internal", ["temperatures"]],
  ["states", ["loading-example", "failing-example", "empty-example"]],
];

test.describe("panel gallery", () => {
  for (const [section, panelIds] of PanelsBySection) {
    test(`${section} panels match their baselines and pass axe`, async ({ page, baseURL }) => {
      const watch = await watchPage(page);
      await openGallerySection(page, section);
      for (const panelId of panelIds) {
        await expect(page.locator(`[data-panel="${panelId}"]`)).toHaveScreenshot(
          `panel-${panelId}.png`,
        );
      }
      await expectNoAccessibilityViolations(page);
      expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
    });
  }

  test("the form validates inline and says why it can't be sent", async ({ page }) => {
    await openGallerySection(page, "public");
    const form = page.locator('[data-panel="connection-check"]');
    await form.getByLabel("Port").fill("70000");
    await expect(form.getByText("Enter a whole number from 1 to 65535.")).toBeVisible();
    await expect(form.getByLabel("Port")).toHaveAttribute("aria-invalid", "true");
    await expect(form.getByRole("button", { name: "Run check" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
  });

  test("the code panel copies its text", async ({ page, context, browserName }) => {
    test.skip(browserName !== "chromium", "Only Chromium lets a test grant clipboard access.");
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    await page.clock.install();
    await openGallerySection(page, "public");
    // The message goes away by itself after a few seconds, so the page's time stops, a
    // little ahead of its own: it can't go back.
    await page.clock.pauseAt(Date.now() + 30_000);
    await page.getByRole("button", { name: "Copy Install bundle" }).click();
    await expect(page.getByText("Copied.")).toBeVisible();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toContain("ELOHIM-BUNDLE-1");
  });

  test("a failing panel retries on its own", async ({ page }) => {
    await openGallerySection(page, "states");
    const failing = page.locator('[data-panel="failing-example"]');
    await failing.getByRole("button", { name: "Retry" }).click();
    // The panel itself is the alert.
    await expect(failing).toHaveAttribute("role", "alert");
    await expect(failing).toContainText("The hub didn't answer within 10 s.");
    await expect(page.locator('[data-panel="empty-example"]')).toContainText("No containers yet.");
  });

  test("grouped temperatures show each sensor on request", async ({ page }) => {
    // The shell scrolls inside its content pane: tall enough to screenshot every group.
    await page.setViewportSize({ width: 1280, height: 1800 });
    await openGallerySection(page, "internal");
    const panel = page.locator('[data-panel="temperatures"]');
    await panel.getByRole("button", { name: "Show each sensor" }).click();
    await expect(panel.getByRole("button", { name: "Hide each sensor" })).toHaveAttribute(
      "aria-expanded",
      "true",
    );
    await expect(panel).toHaveScreenshot("panel-temperatures-expanded.png");
  });
});

// AC-11: the chart's color rules, bands, thresholds, labels and readout.
test.describe("chart", () => {
  for (const chart of ["single", "pair", "parts", "hosts", "categories"]) {
    test(`the ${chart} example matches its baseline`, async ({ page }) => {
      await page.goto("/fixtures/chart");
      await expect(page.locator(`[data-chart="${chart}"]`)).toHaveScreenshot(`chart-${chart}.png`);
    });
  }

  test("shows each line's values at the pointer, in tabular numbers", async ({ page, baseURL }) => {
    const watch = await watchPage(page);
    await page.goto("/fixtures/chart");
    const chart = page.locator('[data-chart="pair"]');
    const surface = chart.locator("svg rect");
    const box = await surface.boundingBox();
    if (box === null) throw new Error("the chart has no hover surface");
    await page.mouse.move(box.x + box.width * 0.25, box.y + box.height / 2);
    const readout = chart.locator("[data-readout]");
    await expect(readout).toBeVisible();
    await expect(readout).toContainText("Read");
    await expect(readout).toContainText("Write");
    await expect(readout).toContainText("/s");
    expect(await readout.evaluate((element) => getComputedStyle(element).fontVariantNumeric)).toBe(
      "tabular-nums",
    );
    await expect(chart).toHaveScreenshot("chart-pair-readout.png");
    await page.mouse.move(0, 0);
    await expect(readout).toHaveCount(0);
    await expectNoAccessibilityViolations(page);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("reads values from the keyboard, in the axis's time format", async ({ page }) => {
    await page.goto("/fixtures/chart");
    // The axis and the readout both read 24-hour times.
    const axis = page.locator('[data-chart="single"] svg');
    await expect(axis).toContainText("12:00");
    await expect(axis).not.toContainText("PM");
    const chart = page.locator('[data-chart="single"]').getByRole("group");
    await chart.focus();
    await page.keyboard.press("End");
    await expect(page.locator('[data-chart="single"] [data-readout]')).toContainText("12:00");
    await page.keyboard.press("Home");
    await expect(page.locator('[data-chart="single"] [data-readout]')).toContainText("11:00");
    await page.keyboard.press("Escape");
    await expect(page.locator('[data-chart="single"] [data-readout]')).toHaveCount(0);
  });
});

// m1/host-screens AC-9: breaks where data is missing, one time axis and one
// crosshair for a section, stacked parts and mirrored detail.
test.describe("charts of a section", () => {
  // The end of every fixture series (src/fixtures/metricSeries.ts).
  const frozenMoment = Date.UTC(2026, 11, 1, 12, 0, 0);
  const cases = [
    "gap",
    "lone-point",
    "mirrored-gap",
    "missing-part",
    "interfaces",
    "cores",
    "cpu-states",
    "load",
  ];

  async function openChartCases(page: Page) {
    await page.clock.setFixedTime(frozenMoment);
    // The shell scrolls inside its content pane: tall enough for every chart.
    await page.setViewportSize({ width: 1280, height: 1400 });
    await page.goto("/fixtures/chart-cases");
    await expect(page.getByRole("heading", { level: 1 })).toHaveText("Chart cases");
    await expect(page.locator("[data-line]").first()).toBeVisible();
    await expect(page.getByText("Loading…")).toHaveCount(0);
  }

  test("match their baselines and pass axe", async ({ page, baseURL }) => {
    const watch = await watchPage(page);
    await openChartCases(page);
    for (const chartCase of cases) {
      await expect(page.locator(`[data-panel="${chartCase}"]`)).toHaveScreenshot(
        `chart-case-${chartCase}.png`,
      );
    }
    await expectNoAccessibilityViolations(page);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("show the moment under the pointer on every chart, and its values on one", async ({
    page,
  }) => {
    await openChartCases(page);
    const pointedChart = page.locator('[data-panel="mirrored-gap"]');
    const otherChart = page.locator('[data-panel="missing-part"]');
    const surface = await pointedChart.locator("svg rect").boundingBox();
    if (surface === null) throw new Error("the chart has no hover surface");
    // In the gap of Receive.
    await page.mouse.move(surface.x + surface.width * 0.58, surface.y + surface.height / 2);
    await expect(pointedChart.locator("[data-readout]")).toContainText("Receiveno data");
    await expect(page.locator("[data-readout]")).toHaveCount(1);
    await expect(page.locator("[data-crosshair]")).toHaveCount(cases.length);
    await expect(pointedChart).toHaveScreenshot("chart-case-crosshair-read.png");
    await expect(otherChart).toHaveScreenshot("chart-case-crosshair-follows.png");
    await expectNoAccessibilityViolations(page);

    await page.mouse.move(0, 0);
    await expect(page.locator("[data-crosshair]")).toHaveCount(0);
  });
});
