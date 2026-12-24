import { readFileSync } from "node:fs";

import { expect, type Page, test, type WebSocketRoute } from "@playwright/test";

import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  watchPage,
} from "./support";

// The panels of the demo screen (internal/hub/screens/core/demo.json): one
// or more of every M1 panel type. The header action sits in the page header.
const DemoPanels = [
  "open-hosts",
  "busy-banner",
  "fleet",
  "cpu-now",
  "cpu",
  "overview",
  "host-tiles",
  "temperatures",
  "host-list",
  "latest-event",
  "connection-check",
];

// What the hub's demo source makes at one moment (written by
// go test ./internal/hub/demo -update): the screenshot's frozen data.
const frozenState = readFileSync("e2e/fixtures/demo-state.json", "utf8");
// The moment of the frozen state: the end of every fixture series
// (src/fixtures/metricSeries.ts).
const frozenMoment = Date.UTC(2026, 11, 1, 12, 0, 0);

const IndicatorText = "Live updates paused. Reconnecting…";

interface DemoEvent {
  id: string;
}

// The demo's module events are numbered in order (event-65 follows event-64).
function eventNumber(id: string): number {
  const match = /^event-(\d+)$/.exec(id);
  expect(match, `${id} isn't a demo event's ID`).not.toBeNull();
  return Number(match?.[1]);
}

/** The number of the newest module event the hub's demo source has made so far; fails if there's none. */
async function newestEvent(page: Page): Promise<number> {
  const state = (await (await page.request.get("/api/v1/demo")).json()) as {
    events: DemoEvent[];
  };
  const newest = state.events[0];
  expect(newest, "the demo has made no module events yet").toBeDefined();
  return eventNumber(newest?.id ?? "");
}

/** The number of the module event the page's code panel shows. */
async function shownEvent(page: Page): Promise<number> {
  const shown = await page.locator('[data-panel="latest-event"]').innerText();
  const match = /"id": "(event-\d+)"/.exec(shown);
  expect(match, `the latest-event panel shows no event:\n${shown}`).not.toBeNull();
  return eventNumber(match?.[1] ?? "");
}

async function openDemo(page: Page) {
  await page.goto("/fixtures/demo");
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Live demo");
  await expect(page.getByText("Loading…")).toHaveCount(0);
}

// AC-14: the demo screen, declared from panels and fed by the hub's fake
// live source.
test.describe("live demo", () => {
  test("renders every M1 panel type with the hub's live data, and passes axe", async ({
    page,
    baseURL,
  }) => {
    const watch = await watchPage(page);
    await openDemo(page);
    // The banner is quiet while the made-up machine is healthy: it's there, empty.
    for (const panelId of DemoPanels) {
      if (panelId === "busy-banner")
        await expect(page.locator(`[data-panel="${panelId}"]`)).toBeAttached();
      else await expect(page.locator(`[data-panel="${panelId}"]`)).toBeVisible();
    }
    await expect(page.locator('[data-panel="host-tiles"]')).toContainText("Made-up machine");
    await expect(page.locator('[data-panel="host-list"]')).toContainText("docker1");
    // The page shows the hub's newest event (live, should one arrive meanwhile).
    await expect.poll(async () => (await shownEvent(page)) >= (await newestEvent(page))).toBe(true);
    await expectNoAccessibilityViolations(page);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  // AC-13: panels bound to a live topic update in place.
  test("updates its panels in place as the fake source publishes", async ({ page }) => {
    await openDemo(page);
    const cpuNow = page.locator('[data-panel="cpu-now"]');
    const firstCpu = await cpuNow.innerText();
    const firstEvent = await shownEvent(page);

    // A new module event every five seconds; a CPU sample every second.
    await expect.poll(() => shownEvent(page), { timeout: 15_000 }).toBeGreaterThan(firstEvent);
    await expect.poll(() => cpuNow.innerText(), { timeout: 15_000 }).not.toBe(firstCpu);
    // Nothing reloaded the page meanwhile.
    await expect(page.getByText("Loading…")).toHaveCount(0);
  });

  test("matches its baseline, with the fake source's data frozen", async ({ page }) => {
    // The hub's demo changes every second: the page gets its state at one
    // moment instead, and no live events.
    await page.clock.setFixedTime(frozenMoment);
    await page.route("**/api/v1/demo", (route) =>
      route.fulfill({ contentType: "application/json", body: frozenState }),
    );
    await page.routeWebSocket("**/api/v1/live", (socket) => {
      // Not connected to the hub: each subscribe is acknowledged, and no
      // event arrives.
      socket.onMessage((message) => {
        const sent = JSON.parse(String(message)) as { type: string; topic: unknown };
        if (sent.type === "subscribe")
          socket.send(JSON.stringify({ type: "subscribed", topic: sent.topic }));
      });
    });
    await page.setViewportSize({ width: 1280, height: 2400 });
    await openDemo(page);
    await expect(page.locator('[data-panel="busy-banner"]')).toContainText("demo is busy");
    await expect(page.locator("main")).toHaveScreenshot("demo.png");
    await expectNoAccessibilityViolations(page);
  });
});

// AC-13: when the socket drops, a quiet indicator says so; the UI reconnects
// with backoff, subscribes again and refetches what's on screen.
test.describe("live channel", () => {
  test("says when the socket drops, reconnects, and catches up with what it missed", async ({
    page,
    baseURL,
  }) => {
    // Its waits add up past the default 30 s at worst (an event every 5 s,
    // backoff, the client's 10 s answer timer on the dead socket); the
    // assertions stay as they are, only the budget grows.
    test.setTimeout(60_000);
    const watch = await watchPage(page);
    // Every live socket the page opens goes through here, so the test can
    // cut it and keep the next ones from reaching the hub. A socket after
    // the first gets none of the hub's events: only the reconnect's refetch
    // can show the page what it missed.
    let hubReachable = true;
    const sockets: WebSocketRoute[] = [];
    await page.routeWebSocket("**/api/v1/live", (socket) => {
      sockets.push(socket);
      if (!hubReachable) return;
      const hub = socket.connectToServer();
      if (sockets.length === 1) return;
      hub.onMessage((message) => {
        const received = JSON.parse(String(message)) as { type: string };
        if (received.type !== "event") socket.send(message);
      });
    });
    await openDemo(page);
    const indicator = page.getByText(IndicatorText);
    await expect.poll(async () => (await shownEvent(page)) >= (await newestEvent(page))).toBe(true);
    await expect(indicator).toHaveCount(0);

    // Kill the socket; the reconnect gets a socket that never answers.
    hubReachable = false;
    await sockets[sockets.length - 1]?.close();
    await expect(indicator).toBeVisible();
    await expectNoAccessibilityViolations(page);

    // The hub carries on meanwhile: wait for an event the page can't have seen.
    const shownBefore = await shownEvent(page);
    await expect.poll(() => newestEvent(page), { timeout: 15_000 }).toBeGreaterThan(shownBefore);
    const missed = await newestEvent(page);
    expect(await shownEvent(page)).toBe(shownBefore);

    // The missed event can come before the page has tried again at all; then
    // that first attempt would get through, and none would have failed.
    await expect.poll(() => sockets.length).toBeGreaterThanOrEqual(2);

    // Let the next attempt through: the values catch up.
    hubReachable = true;
    await sockets[sockets.length - 1]?.close();
    await expect(indicator).toHaveCount(0, { timeout: 15_000 });
    await expect.poll(() => shownEvent(page)).toBeGreaterThanOrEqual(missed);
    expect(sockets.length).toBeGreaterThanOrEqual(3);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });
});
