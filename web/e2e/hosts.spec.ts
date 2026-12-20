import { expect, type Page, test } from "@playwright/test";

import { exampleFleet } from "../src/fixtures/exampleMachines";
import { fixtureEnd } from "../src/fixtures/metricSeries";
import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  watchPage,
} from "./support";

// m1/host-screens, "Hosts (f1)", ACs 4 and 5: what only a browser can tell.
// The component tests cover the states; the fleet's screenshots are task i's.

/** Opens Hosts with the example fleet, whose machines `fleet` has from then on: a test can change it. */
async function openFleet(page: Page, path = "/hosts") {
  const fleet = [...exampleFleet];
  await page.clock.install({ time: fixtureEnd });
  await page.route("**/api/v1/machines", (route) =>
    route.fulfill({ json: { machines: fleet, nextChipColor: "aqua" } }),
  );
  await page.goto(path);
  await expect(page.getByRole("link", { name: "aspen" })).toBeVisible();
  return fleet;
}

test("a hub without hosts says so and leads to Add host", async ({ page, baseURL }) => {
  const watch = await watchPage(page);
  await page.goto("/hosts");
  await expect(page.getByText("No hosts yet. Add one to start monitoring.")).toBeVisible();
  await expectNoAccessibilityViolations(page);

  await page.getByRole("link", { name: "Add host" }).click();
  await expect(page).toHaveURL("/hosts/new");
  await expect(page.getByRole("heading", { level: 1, name: "Add host" })).toBeVisible();
  expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
});

test("a fleet in every state has no axe violations, as tiles and as a table", async ({ page }) => {
  await openFleet(page);
  await expectNoAccessibilityViolations(page);
  await page.getByRole("button", { name: "Table layout" }).click();
  await expect(page.getByRole("table")).toBeVisible();
  await expectNoAccessibilityViolations(page);
});

// AC-13: the fleet's pictures, at a moment that doesn't move.
test("a fleet in every state matches its baselines, as tiles and as a table", async ({ page }) => {
  await page.clock.setFixedTime(fixtureEnd);
  await page.route("**/api/v1/machines", (route) =>
    route.fulfill({ json: { machines: exampleFleet, nextChipColor: "aqua" } }),
  );
  await page.setViewportSize({ width: 1280, height: 1230 });
  await page.goto("/hosts");
  await expect(page.getByRole("link", { name: "aspen" })).toBeVisible();
  await expect(page.locator("main")).toHaveScreenshot("hosts-tiles.png");
  await page.getByRole("button", { name: "Table layout" }).click();
  await expect(page.getByRole("table")).toBeVisible();
  // The button keeps its focus ring otherwise.
  await page.getByRole("button", { name: "Table layout" }).blur();
  await page.setViewportSize({ width: 1280, height: 900 });
  await expect(page.locator("main")).toHaveScreenshot("hosts-table.png");
});

test("a search that matches no host says so, and passes axe", async ({ page }) => {
  await openFleet(page);
  await page.getByPlaceholder("Search hosts").fill("no such host");
  await expect(page.getByText("No hosts match.")).toBeVisible();
  await expectNoAccessibilityViolations(page);
});

test("a click anywhere on a tile opens its host, and Back returns to the filtered list", async ({
  page,
}) => {
  await openFleet(page, "/hosts?status=healthy");
  const tile = page.getByRole("listitem").filter({ hasText: "aspen" });
  const box = await tile.boundingBox();
  // The corner farthest from the name.
  await tile.click({ position: { x: (box?.width ?? 0) - 5, y: (box?.height ?? 0) - 5 } });
  await expect(page).toHaveURL("/hosts/example-01");
  // This hub has no such host.
  await expect(page.getByText("There is no host with this ID.")).toBeVisible();
  await expectNoAccessibilityViolations(page);

  await page.goBack();
  await expect(page).toHaveURL("/hosts?status=healthy");
  await expect(page.getByRole("button", { name: "Remove filter Status: Healthy" })).toBeVisible();
  await expect(page.getByRole("link", { name: "birch" })).toHaveCount(0);
});

test("Tab goes from host to host, one stop for each", async ({ page }) => {
  await openFleet(page, "/hosts?status=warning&status=healthy&platform=linux");
  await page.getByRole("link", { name: "hawthorn" }).focus();
  await page.keyboard.press("Tab");
  await expect(page.getByRole("link", { name: "ironwood" })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(page.getByRole("link", { name: "aspen" })).toBeFocused();
});

for (const layout of ["Tile", "Table"]) {
  test(`new data reorders the hosts without moving the page or the focus: ${layout}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 800, height: 420 });
    const fleet = await openFleet(page);
    await page.getByRole("button", { name: `${layout} layout` }).click();
    const link = page.getByRole("link", { name: "dogwood" });
    await link.focus();
    const scrolled = () => page.locator("main").evaluate((main) => main.scrollTop);
    const before = await scrolled();
    expect(before).toBeGreaterThan(0);

    const { health, healthCause, conditions } = exampleFleet[1] ?? {};
    if (fleet[3] === undefined || health === undefined) throw new Error("the fleet has changed");
    // The last host becomes the first but one.
    fleet[3] = { ...fleet[3], health, healthCause, conditions: conditions ?? [] };
    await page.clock.runFor(15_000);
    const hostLinks = page.locator("a[href^='/hosts/example-']");
    await expect(hostLinks.nth(1)).toHaveText("dogwood");

    await expect(link).toBeFocused();
    expect(await scrolled()).toBe(before);
  });
}

test("long names and a narrow window don't make the page wider than it is", async ({ page }) => {
  await page.setViewportSize({ width: 420, height: 900 });
  await openFleet(page);
  const overflow = () =>
    page.locator("main").evaluate((main) => main.scrollWidth - main.clientWidth);
  expect(await overflow()).toBe(0);
  await page.getByRole("button", { name: "Table layout" }).click();
  await expect(page.getByRole("table")).toBeVisible();
  expect(await overflow()).toBe(0);
});

test("long texts of a tile are cut: the name with a tooltip, hardware and OS after two lines", async ({
  page,
}) => {
  await openFleet(page);
  const tile = page.getByRole("listitem").filter({ hasText: "juniper" });
  for (const text of ["Example Manufacturing", "Exampleos"]) {
    const lines = await tile.getByText(text).evaluate((paragraph) => {
      const lineHeight = Number.parseFloat(getComputedStyle(paragraph).lineHeight);
      return Math.round(paragraph.clientHeight / lineHeight);
    });
    expect(lines).toBe(2);
  }

  const link = tile.getByRole("link");
  await link.focus();
  await expect(page.getByRole("tooltip")).toHaveText(await link.innerText());
  // A name that fits has none.
  await page.getByRole("link", { name: "aspen" }).focus();
  await expect(page.getByRole("tooltip")).toHaveCount(0);
});

test("the tiles of a row line up, whatever their texts take", async ({ page }) => {
  await openFleet(page);
  const tops = new Map<string, number>();
  for (const name of ["katsura", "aspen", "dogwood"]) {
    const tile = page.getByRole("listitem").filter({ hasText: name });
    const box = await tile.getByText("CPU", { exact: true }).boundingBox();
    tops.set(name, box?.y ?? 0);
  }
  expect(new Set(tops.values()).size).toBe(1);
});

// The owner's idea: the reason takes the second line of a table row to itself.
test.describe("a table row with a reason", () => {
  async function openTable(page: Page) {
    const fleet = await openFleet(page);
    await page.getByRole("button", { name: "Table layout" }).click();
    return fleet;
  }

  test("leaves the State column the width of its words, and other rows one line", async ({
    page,
  }) => {
    // Wide enough that the table has width to spare, which is the other columns'.
    await page.setViewportSize({ width: 3400, height: 900 });
    await openTable(page);
    const state = await page.getByRole("columnheader", { name: "State" }).boundingBox();
    const longestWord = await page.getByText("Waiting for agent").boundingBox();
    // The cells' padding, 12 px on either side.
    expect(state?.width).toBeCloseTo((longestWord?.width ?? 0) + 24, 0);

    for (const name of ["aspen", "dogwood"]) {
      const row = await page.getByRole("row").filter({ hasText: name }).boundingBox();
      // The style guide's 42 px and the line below.
      expect(row?.height, name).toBeLessThanOrEqual(44);
    }
  });

  test("keeps the reason in view while the table scrolls, wrapped within what it shows", async ({
    page,
  }) => {
    const fleet = await openTable(page);
    const [first] = fleet.splice(1, 1);
    if (first?.healthCause === undefined) throw new Error("the fleet has changed");
    const reason = "A reason that is longer than the table is wide. ".repeat(8).trim();
    fleet.push({ ...first, healthCause: { ...first.healthCause, reason } });
    await page.clock.runFor(15_000);

    const shown = page.getByText(reason);
    const scroller = page
      .locator("div")
      .filter({ has: page.getByRole("table") })
      .last();
    const reachesPast = async () => {
      const textBox = await shown.boundingBox();
      const visibleBox = await scroller.boundingBox();
      if (textBox === null || visibleBox === null) throw new Error("nothing is shown");
      return {
        left: textBox.x < visibleBox.x,
        right: textBox.x + textBox.width > visibleBox.x + visibleBox.width,
      };
    };
    expect(await reachesPast()).toEqual({ left: false, right: false });
    const scrolled = await scroller.evaluate((element) => {
      element.scrollLeft = element.scrollWidth;
      return element.scrollLeft;
    });
    expect(scrolled).toBeGreaterThan(0);
    expect(await reachesPast()).toEqual({ left: false, right: false });
  });

  test("keeps the reason on one line with every column hidden", async ({ page }) => {
    await openTable(page);
    await page.getByRole("button", { name: "View" }).click();
    const menu = page.getByRole("dialog", { name: "View" });
    // all() doesn't wait for the menu.
    await expect(menu).toBeVisible();
    for (const checkbox of await menu.getByRole("checkbox").all())
      if (await checkbox.isChecked()) await checkbox.uncheck();

    await expect(page.getByRole("columnheader")).toHaveCount(2);
    const reason = await page.getByText("waits for its first answer.").boundingBox();
    // 12 px text has lines of 16 px.
    expect(reason?.height).toBe(16);
  });

  test("has its name as the header of both lines", async ({ page }) => {
    await openTable(page);
    const name = await page.getByRole("rowheader", { name: "birch" }).boundingBox();
    const reason = await page
      .getByRole("cell", { name: "The agent doesn't answer the hub." })
      .boundingBox();
    const bottomOf = (box: typeof name) => (box?.y ?? 0) + (box?.height ?? 0);
    expect(bottomOf(name)).toBeCloseTo(bottomOf(reason), 0);
    // One for the column headers, and one for each line.
    const linesWithReason = 9;
    await expect(page.getByRole("row")).toHaveCount(1 + exampleFleet.length + linesWithReason);
  });

  test("wraps long values with Wrap text, over two lines at most", async ({ page }) => {
    await openTable(page);
    const hardware = page.getByText("Example Manufacturing");
    const lineCount = () =>
      hardware.evaluate((text) =>
        Math.round(text.clientHeight / Number.parseFloat(getComputedStyle(text).lineHeight)),
      );
    expect(await lineCount()).toBe(1);
    await page.getByRole("button", { name: "View" }).click();
    await page.getByLabel("Wrap text").check();
    expect(await lineCount()).toBe(2);
  });
});
