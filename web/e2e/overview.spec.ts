import { expect, type Page, test } from "@playwright/test";

import { exampleOverview } from "../src/fixtures/exampleOverview";
import { fixtureEnd } from "../src/fixtures/metricSeries";
import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  watchPage,
} from "./support";

// m1/host-screens, "The Overview (f2)", AC 6: what only a browser can tell.
// The component tests cover the states; the fleet's screenshots are task i's.

type Overview = typeof exampleOverview;

async function openOverview(page: Page, overview: Overview, width = 1280) {
  await page.setViewportSize({ width, height: 900 });
  await page.route("**/api/v1/overview", (route) => route.fulfill({ json: overview }));
  await page.goto("/");
  await expect(page.getByRole("heading", { level: 2, name: "Hot spots" })).toBeVisible();
}

/** The example with nothing that needs attention. */
const CalmOverview: Overview = { ...exampleOverview, needsAttention: [] };

/** The example with `count` problems. */
function withProblems(count: number): Overview {
  const needsAttention: Overview["needsAttention"] = [];
  while (needsAttention.length < count) needsAttention.push(...exampleOverview.needsAttention);
  return { ...exampleOverview, needsAttention: needsAttention.slice(0, count) };
}

/** Where the card with this heading is. */
async function cardBox(page: Page, title: string) {
  const heading = page.getByRole("heading", { level: 2, name: title, exact: true });
  const box = await heading.locator("xpath=..").boundingBox();
  if (box === null) throw new Error(`there is no card ${title}`);
  return { ...box, bottom: box.y + box.height };
}

test("a hub without hosts says so, has no axe violations and leads to Add host", async ({
  page,
  baseURL,
}) => {
  const watch = await watchPage(page);
  await page.goto("/");
  await expect(page.getByText("No hosts yet. Add one to start monitoring.")).toBeVisible();
  await expectNoAccessibilityViolations(page);

  await page.getByRole("link", { name: "Add host" }).click();
  await expect(page).toHaveURL("/hosts/new");
  expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
});

// AC-13: the fleet's picture.
test("a fleet in every state matches its baseline", async ({ page }) => {
  await page.clock.setFixedTime(fixtureEnd);
  await openOverview(page, exampleOverview);
  await page.setViewportSize({ width: 1280, height: 720 });
  await expect(page.locator("main")).toHaveScreenshot("overview.png");
});

const AxeCases: [string, Overview][] = [
  ["with problems of every severity", exampleOverview],
  ["whose metrics couldn't be read", { ...CalmOverview, hotSpots: {}, metricsUnavailable: true }],
];
for (const [name, overview] of AxeCases) {
  test(`a fleet ${name} has no axe violations`, async ({ page }) => {
    await openOverview(page, overview);
    await expectNoAccessibilityViolations(page);
  });
}

for (const width of [420, 800, 1000, 1280, 2400]) {
  test(`nothing sticks out of its card or the page, ${String(width)} px wide`, async ({ page }) => {
    const [first, ...others] = exampleOverview.needsAttention;
    const { disk } = exampleOverview.hotSpots;
    if (first === undefined || disk === undefined) throw new Error("the fixture has changed");
    // Without a space to break at, and as long as the API allows.
    const reason = `${"x".repeat(300)} 93% full`;
    await openOverview(
      page,
      {
        ...exampleOverview,
        needsAttention: [{ ...first, condition: { ...first.condition, reason } }, ...others],
        hotSpots: {
          ...exampleOverview.hotSpots,
          disk: { ...disk, meter: { ...disk.meter, name: "/".padEnd(256, "x") } },
        },
      },
      width,
    );
    const main = page.locator("main");
    expect(await main.evaluate((element) => element.scrollWidth - element.clientWidth)).toBe(0);
    const stickingOut = await main.evaluate((element) => {
      const found: string[] = [];
      for (const card of element.querySelectorAll("section.bg-card")) {
        const cardRight = card.getBoundingClientRect().right;
        for (const inner of card.querySelectorAll("li, dt, dd, a, p"))
          if (inner.getBoundingClientRect().right > cardRight) found.push(inner.textContent);
        // A name in a hot spot's label ends in "…" below, and is never cut at the side.
        for (const label of card.querySelectorAll("dt"))
          if (label.scrollWidth > label.clientWidth) found.push(label.textContent);
      }
      return found;
    });
    expect(stickingOut).toEqual([]);
  });
}

test("thirty problems leave the hot spots in sight, beside them", async ({ page }) => {
  await openOverview(page, withProblems(30));
  const problems = await cardBox(page, "Needs attention");
  const hotSpots = await cardBox(page, "Hot spots");
  expect(problems.height).toBeGreaterThan(900);
  expect(hotSpots.y).toBe(problems.y);
  expect(hotSpots.x).toBeGreaterThan(problems.x + problems.width);
  // As high as its content, so all of it is in the window.
  expect(hotSpots.bottom).toBeLessThan(900);
});

test("a short list's card is as high as the hot spots' beside it", async ({ page }) => {
  await openOverview(page, withProblems(1));
  const problems = await cardBox(page, "Needs attention");
  const hotSpots = await cardBox(page, "Hot spots");
  expect(problems.bottom).toBeCloseTo(hotSpots.bottom, 0);
});

test("the cards are below each other in a narrow window, and with nothing on the list", async ({
  page,
}) => {
  for (const [overview, width] of [
    [exampleOverview, 420],
    [CalmOverview, 1280],
  ] as const) {
    await openOverview(page, overview, width);
    const hosts = await cardBox(page, "Hosts");
    const problems = await cardBox(page, "Needs attention");
    const hotSpots = await cardBox(page, "Hot spots");
    expect(problems.y).toBeGreaterThan(hosts.bottom);
    expect(hotSpots.y).toBeGreaterThan(problems.bottom);
    expect([problems.width, hotSpots.width]).toEqual([hosts.width, hosts.width]);
  }
});

test("hot spots side by side have their values on one line, whatever their names take", async ({
  page,
}) => {
  await openOverview(page, exampleOverview, 2400);
  const tops = new Set<number>();
  for (const value of ["99%", "93%", "96 °C"]) {
    const box = await page.getByText(value, { exact: true }).boundingBox();
    if (box === null) throw new Error(`the value ${value} isn't shown`);
    tops.add(box.y);
  }
  expect(tops.size).toBe(1);
});

test("Tab goes through the counts, the problems' hosts and the hot spots'", async ({ page }) => {
  await openOverview(page, withProblems(2));
  await page.getByRole("link", { name: "All hosts" }).focus();
  const counts = ["Down", "Critical", "Warning", "In progress", "Healthy"];
  for (const text of [...counts, "birch", "cedar", /^juniper/, "cedar", /^juniper/]) {
    await page.keyboard.press("Tab");
    await expect(page.locator(":focus")).toHaveText(text);
  }
});

test("a host's name that is cut has the whole of it as a tooltip, by keyboard too", async ({
  page,
}) => {
  await openOverview(page, exampleOverview);
  const cut = page.getByRole("link", { name: /^juniper/ }).first();
  await cut.focus();
  await expect(page.getByRole("tooltip")).toHaveText(await cut.innerText());
  await page.getByRole("link", { name: "birch" }).focus();
  await expect(page.getByRole("tooltip")).toHaveCount(0);
});
