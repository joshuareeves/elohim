import { expect, test, type WebSocketRoute } from "@playwright/test";

import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  watchPage,
  withDiagnosticsHost,
} from "./support";

/** How long an event may take from the agent to the hub or the page, and the page to reconnect. */
const ArrivesWithinMilliseconds = 30_000;

const EventBeforeTheDrop = "Sent while the connection is up";
const MissedEvent = "Sent while the connection is down";

// m2/hub-image AC-1, m1/ui-shell AC-13: when the socket drops, a quiet indicator
// says so; the UI reconnects with backoff, subscribes again and refetches what's on
// screen. On a host's Diagnostics section, with a hub and an agent of the test's own:
// nothing there fetches the table of events again at intervals, so only the
// reconnect can bring in one that the page missed.
test("a page says when its live channel drops, reconnects, and catches up with what it missed", async ({
  page,
}) => {
  // The starts and stops of the hub and the agent (support.ts) and the waits below.
  test.setTimeout(300_000);
  const watch = await watchPage(page);
  // Every live socket the page opens goes through here, so the test can cut it and
  // keep the next ones from reaching the hub. A socket after the first gets none of
  // the hub's events: only the reconnect's refetch can show the page what it missed.
  let isHubReachable = true;
  const sockets: WebSocketRoute[] = [];
  await page.routeWebSocket("**/api/v1/live", (socket) => {
    sockets.push(socket);
    if (!isHubReachable) return;
    const hub = socket.connectToServer();
    if (sockets.length === 1) return;
    hub.onMessage((message) => {
      const received = JSON.parse(String(message)) as { type: string };
      if (received.type !== "event") socket.send(message);
    });
  });

  await withDiagnosticsHost(page, async ({ hubOrigin, sectionUrl, machinePath, ask }) => {
    const sendEvent = (message: string) =>
      ask("POST", `${machinePath}/modules/diagnostics/capabilities/emit_test_event`, { message });
    const eventsOfTheHub = async () => JSON.stringify(await ask("GET", `${machinePath}/events`));

    await page.goto(sectionUrl);
    const shownEvents = page.locator('[data-panel="diagnostics--test-events"] tbody tr');
    const indicator = page.getByText("Live updates paused. Reconnecting…");
    await sendEvent(EventBeforeTheDrop);
    await expect(shownEvents).toHaveText([new RegExp(EventBeforeTheDrop)], {
      timeout: ArrivesWithinMilliseconds,
    });
    await expect(indicator).toHaveCount(0);

    // Kill the socket; the reconnect gets a socket that never answers.
    isHubReachable = false;
    await sockets.at(-1)?.close();
    await expect(indicator).toBeVisible();
    await expectNoAccessibilityViolations(page);

    // The hub carries on meanwhile. Once the page has tried again too, and failed, it
    // still doesn't have the event.
    await sendEvent(MissedEvent);
    await expect
      .poll(eventsOfTheHub, { timeout: ArrivesWithinMilliseconds })
      .toContain(MissedEvent);
    await expect
      .poll(() => sockets.length, { timeout: ArrivesWithinMilliseconds })
      .toBeGreaterThanOrEqual(2);
    await expect(indicator).toBeVisible();
    expect(await shownEvents.count()).toBe(1);

    // Let the next attempt through: the table catches up.
    isHubReachable = true;
    await sockets.at(-1)?.close();
    await expect(indicator).toHaveCount(0, { timeout: ArrivesWithinMilliseconds });
    await expect(shownEvents).toHaveText(
      [new RegExp(MissedEvent), new RegExp(EventBeforeTheDrop)],
      { timeout: ArrivesWithinMilliseconds },
    );
    expect(sockets.length).toBeGreaterThanOrEqual(3);
    expectPageStayedWithinTheHub(watch, hubOrigin);
  });
});
