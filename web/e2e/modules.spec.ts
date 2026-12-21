import { readFileSync } from "node:fs";

import { expect, type Page, test } from "@playwright/test";

import { NoAnswer, notUp } from "../src/fixtures/exampleMachines";
import { fixtureMachines, hostHistory } from "../src/fixtures/hosts";
import { machineModules } from "../src/fixtures/machineModules";
import { fixtureEnd } from "../src/fixtures/metricSeries";
import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  watchPage,
} from "./support";

// m1/settings-screens AC-9 and AC-10, and what it asks of task f for AC-11: a
// module's panels in their places on a host's page, from the host screen that
// the hub serves with two modules (a Go test writes it) and made-up answers.

const hostWithModules = JSON.parse(
  readFileSync(
    new URL("../../internal/hub/screens/testdata/host-with-modules.json", import.meta.url),
    "utf8",
  ),
) as { sections: { id: string }[] };
const hostAlone = JSON.parse(
  readFileSync(new URL("../../internal/hub/screens/core/host.json", import.meta.url), "utf8"),
) as unknown;

const Diagnostics = "/hosts/server?section=diagnostics--section";
const SampleMilliseconds = 15_000;

/** The heartbeat's count over the last hour, which a restart of the module set back at 20 minutes. */
function heartbeat(from: number, to: number) {
  const points: [number, number, number, number][] = [];
  const restart = fixtureEnd - 20 * 60_000;
  for (let time = fixtureEnd; time >= from && time <= to; time -= SampleMilliseconds) {
    const count = (time - (time > restart ? restart : from)) / SampleMilliseconds;
    points.push([time, count, count, count]);
  }
  points.reverse();
  return {
    pointIntervalMilliseconds: SampleMilliseconds,
    series: [{ name: "diagnostics.heartbeat_count", labels: {}, points }],
  };
}

const TestEvents = [
  {
    id: 3,
    module: "diagnostics",
    event: "test",
    time: fixtureEnd - 42_000,
    summary: "Checking the event path after the update",
  },
  {
    id: 2,
    module: "diagnostics",
    event: "test",
    time: fixtureEnd - 1_802_000,
    summary: "Second try",
  },
  {
    id: 1,
    module: "diagnostics",
    event: "test",
    time: fixtureEnd - 1_815_000,
    summary: "Hello from the example host",
  },
];

interface Served {
  screen?: unknown;
  modules?: unknown;
  machine?: object;
}

/** Answers in the hub's place for the server fixture with its two modules, and a live channel that is quiet. */
async function serveHostWithModules(page: Page, served: Served = {}) {
  await page.clock.setFixedTime(fixtureEnd);
  await page.route("**/api/v1/screens/host?machine=server", (route) =>
    route.fulfill({ json: served.screen ?? hostWithModules }),
  );
  await page.route("**/api/v1/machines/server", (route) =>
    route.fulfill({ json: served.machine ?? fixtureMachines.server }),
  );
  await page.route("**/api/v1/release", (route) =>
    route.fulfill({ json: { status: "verified", version: "v0.3.0", artifacts: [] } }),
  );
  await page.route("**/api/v1/machines/server/modules", (route) =>
    route.fulfill({ json: served.modules ?? machineModules() }),
  );
  await page.route("**/api/v1/machines/server/events?*", (route) =>
    route.fulfill({ json: { events: TestEvents } }),
  );
  await page.route("**/api/v1/machines/server/metrics?*", (route) => {
    const parameters = new URL(route.request().url()).searchParams;
    const name = parameters.get("name") ?? "";
    const [from, to] = [Number(parameters.get("from")), Number(parameters.get("to"))];
    if (name === "diagnostics.heartbeat_count") return route.fulfill({ json: heartbeat(from, to) });
    const points = Number(parameters.get("points"));
    return route.fulfill({ json: hostHistory("server", { name, from, to, points }) });
  });
  await page.route("**/api/v1/machines/server/modules/*/capabilities/*", (route) => {
    const [module, , capability] =
      new URL(route.request().url()).pathname.split("/modules/")[1]?.split("/") ?? [];
    const asked = `${module ?? ""}/${capability ?? ""}`;
    const input = route.request().postDataJSON() as Record<string, unknown>;
    const results: Record<string, unknown> = {
      "backup/status": { ageSeconds: 7200 },
      "backup/run": {},
      "diagnostics/echo": { text: input.text, note: "Example note from the module's settings" },
    };
    return route.fulfill({ json: { result: results[asked] ?? {}, durationMilliseconds: 23 } });
  });
  await page.routeWebSocket("**/api/v1/live", (socket) => {
    socket.onMessage((message) => {
      const sent = JSON.parse(String(message)) as { type: string; topic: unknown };
      if (sent.type === "subscribe")
        socket.send(JSON.stringify({ type: "subscribed", topic: sent.topic }));
    });
  });
}

async function settled(page: Page) {
  await expect(page.getByText("Loading…")).toHaveCount(0);
}

test.describe("a module's panels", () => {
  test("the Diagnostics section with an echo result, a chart and events", async ({
    page,
    baseURL,
  }) => {
    const watch = await watchPage(page);
    await serveHostWithModules(page);
    await page.setViewportSize({ width: 1280, height: 1500 });
    await page.goto(Diagnostics);
    await expect(
      page.locator('[data-panel="diagnostics--heartbeat"] [data-line]').first(),
    ).toBeVisible();
    await expect(page.getByText("Hello from the example host")).toBeVisible();
    await settled(page);
    // Axe before a run, then after it.
    await expectNoAccessibilityViolations(page);
    const echo = page.locator('[data-panel="diagnostics--echo"]');
    await echo.getByLabel("Text").fill("Hello from the example");
    await echo.getByRole("button", { name: "Send" }).click();
    await expect(echo.getByRole("status")).toContainText(/^Answered in \d+ ms, \d+ B/);
    await page.mouse.move(0, 0);
    await page.evaluate(() => {
      (document.activeElement as HTMLElement).blur();
    });
    await expect(page.locator("main")).toHaveScreenshot("modules-diagnostics.png");
    await expectNoAccessibilityViolations(page);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  test("the Diagnostics section passes axe during a run", async ({ page }) => {
    await serveHostWithModules(page);
    let releaseAnswer = () => {};
    const released = new Promise<void>((resolve) => {
      releaseAnswer = resolve;
    });
    await page.route("**/capabilities/echo", async (route) => {
      await released;
      await route.fallback();
    });
    await page.goto(Diagnostics);
    await settled(page);
    const echo = page.locator('[data-panel="diagnostics--echo"]');
    await echo.getByLabel("Text").fill("Hello from the example");
    const send = echo.getByRole("button", { name: "Send" });
    await send.click();
    await expect(echo.getByRole("status")).toHaveText("Running…");
    await expect(send).toHaveAttribute("aria-disabled", "true");
    await expectNoAccessibilityViolations(page);
    releaseAnswer();
    await expect(echo.getByRole("status")).toContainText("Answered in");
  });

  test("the Diagnostics section of a failed module", async ({ page }) => {
    await serveHostWithModules(page, {
      modules: machineModules({ diagnostics: { state: "failed", stateReason: "panicked" } }),
    });
    await page.setViewportSize({ width: 1280, height: 1500 });
    await page.goto(Diagnostics);
    await expect(
      page.locator('[data-panel="diagnostics--heartbeat"] [data-line]').first(),
    ).toBeVisible();
    await expect(page.getByRole("link", { name: "Go to Modules" })).toBeVisible();
    await settled(page);
    await expect(page.locator("main")).toHaveScreenshot("modules-diagnostics-failed.png");
    await expectNoAccessibilityViolations(page);
  });

  test("the Overview with a module's card and header action", async ({ page }) => {
    await serveHostWithModules(page);
    await page.setViewportSize({ width: 1280, height: 2000 });
    await page.goto("/hosts/server");
    await expect(page.locator("[data-line]").first()).toBeVisible();
    await settled(page);
    await page.getByRole("button", { name: "Back up now" }).click();
    await expect(page.getByText(/^Done in \d+ ms$/)).toBeVisible();
    await page.mouse.move(0, 0);
    await page.evaluate(() => {
      (document.activeElement as HTMLElement).blur();
    });
    await expect(page.locator("main")).toHaveScreenshot("modules-overview.png");
    await expectNoAccessibilityViolations(page);
  });

  test("a section that has gone away", async ({ page }) => {
    await serveHostWithModules(page, { screen: hostAlone });
    await page.setViewportSize({ width: 1280, height: 720 });
    await page.goto(Diagnostics);
    await expect(
      page.getByText("The section of the module diagnostics isn't on this page now."),
    ).toBeVisible();
    await settled(page);
    await expect(page.locator("main")).toHaveScreenshot("modules-section-gone.png");
    await expectNoAccessibilityViolations(page);
  });

  test("buttons wait for a host that isn't up", async ({ page }) => {
    const down = {
      ...fixtureMachines.server,
      ...notUp("down", NoAnswer),
    };
    await serveHostWithModules(page, { machine: down });
    await page.goto(Diagnostics);
    await settled(page);
    await expect(page.getByRole("button", { name: "Send", exact: true })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await expectNoAccessibilityViolations(page);
  });

  // Everything a module declares is hostile: however it's written, it stays
  // within its card, and the core's look as they would without it.
  test("can't draw over the core's panels", async ({ page }) => {
    const zalgo = `Backup${"\u030D\u030E\u0304\u0305\u0336\u0337\u0338\u0489".repeat(40)}`;
    const hostile = structuredClone(hostWithModules) as {
      object: { headerActions: { title: string }[] };
      sections: { id: string; panels: { id: string; title?: string }[] }[];
    };
    for (const panel of hostile.sections[0]?.panels ?? [])
      if (panel.id === "backup--last-backup") panel.title = zalgo;
    for (const action of hostile.object.headerActions)
      action.title = `Back up ${"now ".repeat(50)}`;
    await page.setViewportSize({ width: 1280, height: 2000 });

    await serveHostWithModules(page);
    await page.goto("/hosts/server");
    await expect(page.locator("[data-line]").first()).toBeVisible();
    await settled(page);
    // The bottom of the card above the module's, and the gap between them:
    // where marks stacked above a title would be drawn. Not the charts, whose
    // lines a browser can draw a pixel apart from one load to the next, nor the
    // card's rounded corners, which Chromium sometimes shades one level apart.
    const above = await page.locator('[data-panel="temperatures"]').boundingBox();
    const card = await page.locator('[data-panel="backup--last-backup"]').boundingBox();
    if (above === null || card === null) throw new Error("no cards to compare");
    const between = {
      x: above.x + 8,
      y: above.y + above.height - 30,
      width: above.width - 16,
      height: card.y - (above.y + above.height) + 30,
    };
    const before = await page.screenshot({ clip: between });

    await serveHostWithModules(page, { screen: hostile });
    await page.reload();
    await expect(page.locator("[data-line]").first()).toBeVisible();
    await settled(page);
    expect(await page.screenshot({ clip: between })).toEqual(before);
    const action = page.locator('[data-panel="backup--back-up-now"] button');
    expect((await action.boundingBox())?.width).toBeLessThanOrEqual(300);
    await expectNoAccessibilityViolations(page);

    // Its title is cut as much where the header says that it failed.
    await page.route("**/api/v1/machines/server/modules/backup/capabilities/run", (route) =>
      route.fulfill({
        status: 502,
        contentType: "application/problem+json",
        json: { title: "The module failed.", status: 502, code: "moduleFailed" },
      }),
    );
    await action.click();
    const failure = page.locator('[data-panel="backup--back-up-now"] [role=status]');
    await expect(failure).toContainText("Couldn't run Back up now");
    const shownTitle = failure.locator("span span");
    expect((await shownTitle.boundingBox())?.width).toBeLessThanOrEqual(300);
    expect(await shownTitle.evaluate((element) => getComputedStyle(element).overflowY)).toBe(
      "hidden",
    );
  });
});
