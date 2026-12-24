import { expect, type Page, test } from "@playwright/test";

import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  watchPage,
  withOwnHub,
} from "./support";

const Pages = [
  { path: "/", title: "Overview" },
  { path: "/hosts", title: "Hosts" },
  { path: "/hosts/new", title: "Add host" },
  { path: "/settings", title: "Settings" },
  { path: "/settings?section=developer-mode", title: "Settings" },
  { path: "/no/such/page", title: "Page not found" },
];

// AC-1: nav rail, section list, breadcrumbs, not-found page.
test.describe("shell", () => {
  test("navigates between the pages from the nav rail", async ({ page }) => {
    await page.goto("/");
    const navigation = page.getByRole("navigation", { name: "Main" });
    await navigation.getByRole("link", { name: "Hosts" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "Hosts" })).toBeVisible();
    await expect(page).toHaveURL("/hosts");
    await navigation.getByRole("link", { name: "Settings" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
    await expect(navigation.getByRole("link", { name: "Settings" })).toHaveAttribute(
      "aria-current",
      "page",
    );
  });

  // The shell fills the viewport even when the page is short.
  test("spans the viewport on a short page, with the Save bar stuck to the bottom", async ({
    page,
  }) => {
    await page.goto("/settings/zones/new");
    const viewportHeight = page.viewportSize()?.height ?? 0;
    const rail = page.getByRole("navigation", { name: "Main" });
    expect((await rail.boundingBox())?.height).toBe(viewportHeight);
    const pageHeight = await page.evaluate(() => document.documentElement.scrollHeight);
    expect(pageHeight).toBe(viewportHeight);

    await page.getByLabel("Name").fill("Lab");
    const bar = page.getByRole("region", { name: "Unsaved changes" });
    const barBox = await bar.boundingBox();
    expect((barBox?.y ?? 0) + (barBox?.height ?? 0)).toBe(viewportHeight);
  });

  test("expands the nav rail to show labels", async ({ page }) => {
    await page.goto("/");
    const toggle = page.getByRole("button", { name: "Expand navigation" });
    const hostsLink = page.getByRole("link", { name: "Hosts" });
    const collapsedWidth = (await hostsLink.boundingBox())?.width ?? 0;
    await toggle.click();

    await expect(page.getByRole("button", { name: "Collapse navigation" })).toHaveAttribute(
      "aria-expanded",
      "true",
    );
    expect((await hostsLink.boundingBox())?.width ?? 0).toBeGreaterThan(collapsedWidth);
    await expect(hostsLink.getByText("Hosts")).toBeVisible();
  });

  test("shows a tooltip on a collapsed nav item", async ({ page, baseURL }) => {
    const watch = await watchPage(page);
    await page.goto("/");
    await page.getByRole("link", { name: "Hosts" }).hover();

    await expect(page.getByRole("tooltip")).toHaveText("Hosts");
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("switches sections from the section list and keeps the section on reload", async ({
    page,
  }) => {
    await page.goto("/settings");
    await page
      .getByRole("navigation", { name: "Sections" })
      .getByRole("link", { name: "Developer mode" })
      .click();
    await expect(page.getByRole("switch", { name: "Developer mode" })).toBeVisible();
    await page.reload();
    await expect(page.getByRole("switch", { name: "Developer mode" })).toBeVisible();
  });

  // m2/hub-image AC-2: the build that ships has no fixture pages, nor (AC-1) the demo's.
  for (const path of ["/no/such/page", "/fixtures/list", "/fixtures/demo"]) {
    test(`shows the not-found page for ${path}, served by the hub on direct load`, async ({
      page,
    }) => {
      const response = await page.goto(path);

      expect(response?.status()).toBe(200);
      await expect(page.getByRole("heading", { level: 1, name: "Page not found" })).toBeVisible();
      await expect(page.getByRole("navigation", { name: "Main" })).toBeVisible();
    });
  }

  test("shows breadcrumbs on an object page", async ({ page }) => {
    await page.goto("/settings/zones/new");
    const trail = page.getByRole("navigation", { name: "Breadcrumb" });

    await expect(trail.getByRole("link", { name: "Zones" })).toBeVisible();
    await expect(trail.getByText("New zone")).toHaveAttribute("aria-current", "page");
  });
});

/**
 * Opens a page of the hub's that has text in both fonts: a host's, at the section
 * of a module that isn't there. The page has to be signed in to the hub.
 */
async function openPageInBothFonts(page: Page, hubOrigin: string) {
  const registered = await page.request.post(`${hubOrigin}/api/v1/machines`, {
    data: { address: "127.0.0.1", port: 1, displayName: "birch", platform: "linux" },
  });
  expect(registered.status()).toBe(201);
  const { machineId } = (await registered.json()) as { machineId: string };
  await page.goto(`${hubOrigin}/hosts/${machineId}?section=diagnostics--section`);
  await expect(page.locator("main .font-mono")).toHaveText("diagnostics");
}

// AC-3: fonts ship with the app and nothing leaves the hub's origin; the
// page also runs under the hub's CSP without a single violation.
test.describe("self-contained UI", () => {
  for (const { path } of Pages) {
    test(`${path} makes no request outside the hub's origin and breaks no CSP rule`, async ({
      page,
      baseURL,
    }) => {
      const watch = await watchPage(page);
      await page.goto(path);
      await page.waitForLoadState("networkidle");
      await page.evaluate(() => document.fonts.ready);

      expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
    });
  }

  test("ships both families as woff2 from the hub, every file served, every face swapping", async ({
    page,
  }) => {
    await withOwnHub(page, async (hubOrigin) => {
      await openPageInBothFonts(page, hubOrigin);
      await page.evaluate(() => document.fonts.ready);

      // The font files the built stylesheet itself references, not just the ones this page happened to load.
      const faces = await page.evaluate(() => {
        const found: { family: string; source: string }[] = [];
        for (const stylesheet of document.styleSheets) {
          for (const rule of stylesheet.cssRules) {
            if (rule instanceof CSSFontFaceRule) {
              found.push({
                family: rule.style.getPropertyValue("font-family").replaceAll(/["']/g, ""),
                source: rule.style.getPropertyValue("src"),
              });
            }
          }
        }
        return found;
      });
      const families = new Set<string>();
      let fileCount = 0;
      for (const face of faces) {
        families.add(face.family);
        for (const match of face.source.matchAll(/url\(["']?([^"')]+\.woff2)["']?\)/g)) {
          const url = new URL(match[1] ?? "", hubOrigin);
          expect(url.origin).toBe(hubOrigin);
          const response = await page.request.get(url.href);
          expect(response.status(), url.href).toBe(200);
          expect((await response.body()).length, url.href).toBeGreaterThan(1000);
          fileCount += 1;
        }
      }
      expect([...families].sort()).toEqual(["Roboto", "Roboto Mono"]);
      expect(fileCount).toBe(5);

      const faceStates = await page.evaluate(() => {
        const found: { family: string; display: string; status: string }[] = [];
        for (const face of document.fonts) {
          found.push({
            family: face.family.replaceAll(/["']/g, ""),
            display: face.display,
            status: face.status,
          });
        }
        return found;
      });
      expect(faceStates).toHaveLength(5);
      for (const face of faceStates) expect(face.display, face.family).toBe("swap");
      // Both families are in use on this page, so both have really loaded.
      const loaded = new Set<string>();
      for (const face of faceStates) if (face.status === "loaded") loaded.add(face.family);
      expect([...loaded].sort()).toEqual(["Roboto", "Roboto Mono"]);
    });
  });

  test("colors native checkboxes and radios with the blue fill token", async ({ page }) => {
    await page.goto("/hosts/new");
    const accent = await page
      .getByRole("radio", { name: "Docker or TrueNAS app" })
      .evaluate((radio) => getComputedStyle(radio).accentColor);

    expect(accent).toBe("rgb(76, 141, 255)");
  });

  test("falls back to system fonts and uses tabular numbers", async ({ page }) => {
    await withOwnHub(page, async (hubOrigin) => {
      await openPageInBothFonts(page, hubOrigin);
      const stacks = await page.evaluate(() => {
        const monospaceElement = document.querySelector("main .font-mono");
        return {
          body: getComputedStyle(document.body).fontFamily,
          monospace: monospaceElement === null ? "" : getComputedStyle(monospaceElement).fontFamily,
          numbers: getComputedStyle(document.body).fontVariantNumeric,
        };
      });
      const normalize = (stack: string) =>
        stack.replaceAll(/["']/g, "").replaceAll(/\s*,\s*/g, ", ");

      expect(normalize(stacks.body)).toBe("Roboto, system-ui, sans-serif");
      expect(normalize(stacks.monospace)).toBe("Roboto Mono, ui-monospace, monospace");
      expect(stacks.numbers).toContain("tabular-nums");
    });
  });
});

// Every page and state has to pass axe (the spec's accessibility layer).
test.describe("accessibility", () => {
  for (const { path } of Pages) {
    test(`${path} has no axe violations`, async ({ page }) => {
      await page.goto(path);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expectNoAccessibilityViolations(page);
    });
  }

  test("the expanded nav rail has no axe violations", async ({ page }) => {
    await page.goto("/");
    await page.getByRole("button", { name: "Expand navigation" }).click();
    await expectNoAccessibilityViolations(page);
  });
});
