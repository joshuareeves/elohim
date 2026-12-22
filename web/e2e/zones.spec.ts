import { expect, type Locator, type Page, test } from "@playwright/test";

import {
  exampleFleet,
  exampleMachine,
  ExposedZone,
  PlainZone,
} from "../src/fixtures/exampleMachines";
import { fixtureEnd } from "../src/fixtures/metricSeries";
import {
  expectExposedChip,
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  expectPlainChip,
  watchPage,
  withOwnHub,
} from "./support";

// m1/settings-screens AC-5 and AC-6: zones, in a browser and through axe, and
// the purple of an exposed zone's chip by its computed color. What stores
// something has a hub of its own. And AC-11's pictures of Zones and of a zone's
// page, from made-up answers.

test("zones are made, shown, changed and deleted, and pass axe at every step", async ({ page }) => {
  await withOwnHub(page, async (hubOrigin) => {
    const watch = await watchPage(page);
    await page.goto(`${hubOrigin}/settings`);
    await expect(page.getByText("No zones yet.")).toBeVisible();
    await expectNoAccessibilityViolations(page);

    await page.getByRole("link", { name: "New zone" }).click();
    await expect(page).toHaveURL(`${hubOrigin}/settings/zones/new`);
    await expectNoAccessibilityViolations(page);
    await page.getByLabel("Name").fill("Lab");
    await page.getByRole("button", { name: "Save" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "Lab" })).toBeVisible();
    await expect(page).toHaveURL(/\/settings\/zones\/[a-z2-7]{26}$/);
    const labAddress = page.url();

    await page.goto(`${hubOrigin}/settings/zones/new`);
    await page.getByLabel("Name").fill("DMZ");
    await page.getByLabel("Exposed").check();
    await expectExposedChip(page.locator('[data-panel="chip"] [data-zone-chip]'));
    await page.getByRole("button", { name: "Save" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "DMZ" })).toBeVisible();

    await page.getByRole("link", { name: "Zones" }).click();
    const rows = page.locator("tbody tr");
    await expect(rows).toHaveCount(2);
    await expectExposedChip(rows.nth(0).locator("[data-zone-chip]"));
    await expectPlainChip(rows.nth(1).locator("[data-zone-chip]"));
    await expectNoAccessibilityViolations(page);

    await page.goto(labAddress);
    await page.getByLabel("Name").fill("Lab 2");
    await expect(page.locator('[data-panel="chip"] [data-zone-chip]')).toHaveText("Lab 2");
    await expectNoAccessibilityViolations(page);
    await page.getByRole("button", { name: "Delete zone" }).click();
    const dialog = page.getByRole("alertdialog", { name: "Delete Lab?" });
    await expect(dialog).toContainText("No host is in it.");
    await expectNoAccessibilityViolations(page);
    await dialog.getByRole("button", { name: "Delete zone" }).click();
    await expect(page).toHaveURL(`${hubOrigin}/settings?section=zones`);
    await expect(rows).toHaveCount(1);

    await page.goto(labAddress);
    await expect(page.getByText("There is no zone with this ID.")).toBeVisible();
    await expectNoAccessibilityViolations(page);

    // Chromium reports the zone that's gone on the console itself, which no page can prevent.
    watch.consoleErrors = watch.consoleErrors.filter(({ text }) => !text.includes("status of 404"));
    expectPageStayedWithinTheHub(watch, hubOrigin);
  });
});

/** Answers for Hosts in the hub's place: the example fleet, one host exposed and one plain. */
async function serveFleet(page: Page) {
  await page.clock.setFixedTime(fixtureEnd);
  await page.route("**/api/v1/machines", (route) =>
    route.fulfill({ json: { machines: exampleFleet, nextChipColor: "aqua" } }),
  );
}

test("hosts have their zone's chip on tiles and in the table, and a zone filter that passes axe", async ({
  page,
}) => {
  await serveFleet(page);
  await page.goto("/hosts");
  const aspen = page.getByRole("listitem").filter({ hasText: "aspen" });
  await expectExposedChip(aspen.locator("[data-zone-chip]"));
  await expectPlainChip(
    page.getByRole("listitem").filter({ hasText: "cedar" }).locator("[data-zone-chip]"),
  );

  await page.getByRole("button", { name: "Zone" }).click();
  await expect(page.getByRole("checkbox", { name: "DMZ" })).toBeVisible();
  await expectNoAccessibilityViolations(page);
  await page.getByRole("checkbox", { name: "DMZ" }).check();
  await expect(page).toHaveURL(`/hosts?zone=${ExposedZone.id}`);
  await page.keyboard.press("Escape");

  await page.getByRole("button", { name: "Table layout" }).click();
  await expect(page.locator("tbody tr")).toHaveCount(1);
  await expectExposedChip(page.locator("tbody [data-zone-chip]"));
  await expectNoAccessibilityViolations(page);
});

/** Answers for one host in the hub's place, and the zones, or a failure for them if `areZonesReadable` is false. */
async function serveHost(page: Page, areZonesReadable: boolean) {
  await page.clock.setFixedTime(fixtureEnd);
  const machine = exampleMachine({ zoneId: ExposedZone.id, zone: { name: "DMZ", exposed: true } });
  await page.route("**/api/v1/machines/example-01", (route) => route.fulfill({ json: machine }));
  await page.route("**/api/v1/release", (route) =>
    route.fulfill({ json: { status: "verified", version: "v0.3.0", artifacts: [] } }),
  );
  await page.route("**/api/v1/zones", (route) =>
    areZonesReadable
      ? route.fulfill({ json: { zones: [ExposedZone, PlainZone] } })
      : route.fulfill({
          status: 503,
          contentType: "application/problem+json",
          body: JSON.stringify({ type: "about:blank", title: "Service Unavailable", status: 503 }),
        }),
  );
}

test("a host's header has its zone's chip, and its zone field passes axe, also when the zones can't be read", async ({
  page,
}) => {
  await serveHost(page, true);
  await page.goto("/hosts/example-01?section=settings");
  await expectExposedChip(page.locator("header [data-zone-chip]"));
  const field = page.getByLabel("Zone", { exact: true });
  await expect(field).toBeEnabled();
  await expect(field.locator("option")).toHaveText(["No zone", "DMZ (exposed)", "Lab"]);
  await expectNoAccessibilityViolations(page);

  await serveHost(page, false);
  await page.reload();
  await expect(page.getByText("The choices of Zone couldn't be read.")).toBeVisible();
  await expect(field).toBeDisabled();
  await expect(field).toHaveValue(ExposedZone.id);
  await expectNoAccessibilityViolations(page);
});

/** As long as a zone's name may be. */
const LongZoneName = "Example zone whose name is as long as the name of a zone may be.";

/** That a chip's name is cut, and hovering it shows the whole of it. */
async function expectCutWithTooltip(page: Page, chip: Locator) {
  const name = chip.locator(".truncate");
  expect(await name.evaluate((element) => element.scrollWidth > element.clientWidth)).toBe(true);
  await name.hover();
  await expect(page.getByRole("tooltip")).toHaveText(LongZoneName);
  await page.mouse.move(0, 0);
  await expect(page.getByRole("tooltip")).toHaveCount(0);
}

test("a zone's long name is cut, with the whole of it as a tooltip, wherever its chip shows", async ({
  page,
}) => {
  await page.clock.setFixedTime(fixtureEnd);
  const zone = { name: LongZoneName, exposed: true };
  const fleet = exampleFleet.map((machine) =>
    machine.zoneId === ExposedZone.id ? { ...machine, zone } : machine,
  );
  const aspen = exampleMachine({ zoneId: ExposedZone.id, zone });
  await page.route("**/api/v1/machines", (route) =>
    route.fulfill({ json: { machines: fleet, nextChipColor: "aqua" } }),
  );
  await page.route(`**/api/v1/machines/${aspen.id}`, (route) => route.fulfill({ json: aspen }));
  await page.route("**/api/v1/release", (route) =>
    route.fulfill({ json: { status: "verified", version: "v0.3.0", artifacts: [] } }),
  );
  await page.route("**/api/v1/zones", (route) =>
    route.fulfill({ json: { zones: [{ ...ExposedZone, name: LongZoneName }, PlainZone] } }),
  );

  await page.goto("/hosts");
  await expectCutWithTooltip(
    page,
    page.getByRole("listitem").filter({ hasText: "aspen" }).locator("[data-zone-chip]"),
  );
  await page.getByRole("button", { name: "Table layout" }).click();
  await expectCutWithTooltip(
    page,
    page.locator("tbody tr").filter({ hasText: "aspen" }).locator("[data-zone-chip]"),
  );
  await page.goto("/settings?section=zones");
  await expectCutWithTooltip(page, page.locator("tbody tr").first().locator("[data-zone-chip]"));
  // A host's header has room for it, but not on a phone.
  await page.setViewportSize({ width: 360, height: 800 });
  await page.goto(`/hosts/${aspen.id}`);
  await expectCutWithTooltip(page, page.locator("header [data-zone-chip]"));
});

test("Zones matches its baseline", async ({ page }) => {
  const zones = [
    ExposedZone,
    { ...PlainZone, id: `${"a".repeat(25)}b`, name: "Guests", machineCount: 0 },
    { ...PlainZone, machineCount: 4 },
  ];
  await page.route("**/api/v1/zones", (route) => route.fulfill({ json: { zones } }));
  await page.goto("/settings?section=zones");
  await expect(page.locator("tbody tr")).toHaveCount(3);
  await expect(page.locator("main")).toHaveScreenshot("zones.png");
});

test("an exposed zone's page with a change matches its baseline", async ({ page }) => {
  await page.route(`**/api/v1/zones/${ExposedZone.id}`, (route) =>
    route.fulfill({ json: ExposedZone }),
  );
  await page.goto(`/settings/zones/${ExposedZone.id}`);
  const name = page.getByLabel("Name");
  await name.fill("Public servers");
  await expect(page.locator('[data-panel="chip"] [data-zone-chip]')).toContainText(
    "Public servers",
  );
  await expect(page.getByRole("region", { name: "Unsaved changes" })).toBeVisible();
  // It keeps its focus ring and its caret otherwise.
  await name.blur();
  await expect(page.locator("main")).toHaveScreenshot("zone-exposed-changed.png");
  await expectNoAccessibilityViolations(page);
});
