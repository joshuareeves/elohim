import { expect, type Page, test } from "@playwright/test";

import { exampleMachine, notUp } from "../src/fixtures/exampleMachines";
import { type FixtureHost, fixtureMachines, hostHistory } from "../src/fixtures/hosts";
import { fixtureEnd } from "../src/fixtures/metricSeries";
import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  watchPage,
} from "./support";

// m1/host-screens AC-7 to AC-10: the host's page, declared by the hub, with the
// hub's thresholds and made-up hosts behind its operations.

/** Answers for one host in the hub's place, and a live channel that is quiet. */
async function serveHost(page: Page, host: FixtureHost, machine: object = fixtureMachines[host]) {
  await page.clock.setFixedTime(fixtureEnd);
  await page.route(`**/api/v1/machines/${host}`, (route) => route.fulfill({ json: machine }));
  // The test hub is a development build, which has no release.
  await page.route("**/api/v1/release", (route) =>
    route.fulfill({ json: { status: "verified", version: "v0.3.0", artifacts: [] } }),
  );
  await page.route(`**/api/v1/machines/${host}/metrics?*`, (route) => {
    const parameters = new URL(route.request().url()).searchParams;
    return route.fulfill({
      json: hostHistory(host, {
        name: parameters.get("name") ?? "",
        from: Number(parameters.get("from")),
        to: Number(parameters.get("to")),
        points: Number(parameters.get("points")),
      }),
    });
  });
  await page.routeWebSocket("**/api/v1/live", (socket) => {
    socket.onMessage((message) => {
      const sent = JSON.parse(String(message)) as { type: string; topic: unknown };
      if (sent.type === "subscribe")
        socket.send(JSON.stringify({ type: "subscribed", topic: sent.topic }));
    });
  });
}

async function openHost(page: Page, host: FixtureHost) {
  await page.goto(`/hosts/${host}`);
  await expect(page.locator("[data-line]").first()).toBeVisible();
  await expect(page.getByText("Loading…")).toHaveCount(0);
}

/** What sticks out: the readout of its card, or a value of the readout. */
function overflowOfReadout(card: Element): string[] {
  const readout = card.querySelector("[data-readout]");
  if (readout === null) return ["there is no readout"];
  const sticksOut = (inner: Element, outer: Element) => {
    const [innerBox, outerBox] = [inner.getBoundingClientRect(), outer.getBoundingClientRect()];
    return innerBox.left < outerBox.left - 0.5 || innerBox.right > outerBox.right + 0.5;
  };
  const found: string[] = [];
  if (sticksOut(readout, card)) found.push("the readout");
  for (const value of readout.querySelectorAll("p, span")) {
    if (sticksOut(value, readout) && value.closest(".truncate") === null)
      found.push(value.textContent);
  }
  return found;
}

/** The labels beside every chart that reach into their card's padding or out of it. */
function labelsOutsideTheirCard(main: Element): string[] {
  const found: string[] = [];
  for (const chart of main.querySelectorAll("[data-panel] [role='group']")) {
    const room = chart.getBoundingClientRect();
    // Without a width it's hidden, as each sensor's chart is at first.
    if (room.width === 0) continue;
    for (const label of chart.querySelectorAll<SVGTextElement>("svg text")) {
      // Not its box, which Firefox makes 5 px wider than the text.
      const last = label.getNumberOfChars() - 1;
      const origin = label.getScreenCTM()?.e ?? 0;
      if (
        origin + label.getStartPositionOfChar(0).x < room.left - 0.5 ||
        origin + label.getEndPositionOfChar(last).x > room.right + 0.5
      )
        found.push(label.textContent.trim());
    }
  }
  return found;
}

/** Where the plots are, across the page, of the charts in cards with the same left edge and width. */
function plotEdgesByColumn(main: Element): string[][] {
  const columns = new Map<string, Set<string>>();
  for (const card of main.querySelectorAll("[data-span] > [data-panel]")) {
    const { left, width } = card.getBoundingClientRect();
    const edges = columns.get(`${String(left)} ${String(width)}`) ?? new Set();
    columns.set(`${String(left)} ${String(width)}`, edges);
    for (const plot of card.querySelectorAll("[role='group'] svg:has(text) rect")) {
      const box = plot.getBoundingClientRect();
      if (box.width > 0) edges.add(`${String(box.left)} ${String(box.width)}`);
    }
  }
  return [...columns.values()].map((edges) => [...edges]);
}

/** The labels of every chart's time axis that touch the one before them. */
function overlappingTimeLabels(main: Element): string[] {
  const found: string[] = [];
  for (const chart of main.querySelectorAll("svg")) {
    if (chart.getBoundingClientRect().width === 0) continue;
    let end = -Infinity;
    for (const label of chart.querySelectorAll('text[text-anchor="middle"]:not([data-peak])')) {
      const box = label.getBoundingClientRect();
      if (box.left < end + 4) found.push(label.textContent);
      end = box.right;
    }
  }
  return found;
}

const Heights: Record<FixtureHost, number> = { server: 1740, raspberryPi: 1540, windows: 1340 };

test.describe("host Overview", () => {
  for (const host of ["server", "raspberryPi", "windows"] as const) {
    test(`of the ${host} fixture matches its baseline and passes axe`, async ({
      page,
      baseURL,
    }) => {
      const watch = await watchPage(page);
      await serveHost(page, host);
      await page.setViewportSize({ width: 1280, height: Heights[host] });
      await openHost(page, host);
      await expect(page.locator("main")).toHaveScreenshot(`host-${host}.png`);
      expect(await page.locator("main").evaluate(labelsOutsideTheirCard)).toEqual([]);
      await expectNoAccessibilityViolations(page);
      expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
    });
  }

  test("opens every chart's details in its card, with the keyboard too", async ({ page }) => {
    await serveHost(page, "server");
    await page.setViewportSize({ width: 1280, height: 3490 });
    await openHost(page, "server");
    const closed = page.getByRole("button", { name: /^Show / });
    const buttonCount = await closed.count();
    expect(buttonCount).toBe(5);
    for (let opened = 1; opened <= buttonCount; opened += 1) {
      await closed.first().focus();
      await page.keyboard.press("Enter");
      await expect(page.getByRole("button", { name: /^Hide / })).toHaveCount(opened);
    }
    for (const id of ["cpu-states", "cpu-cores", "swap", "disk-transfer-devices"])
      await expect(page.locator(`[data-panel="${id}"] [data-line]`).first()).toBeVisible();
    await expect(page.getByText("Loading…")).toHaveCount(0);
    // The last button keeps its focus ring, so take the focus away.
    await page.evaluate(() => {
      (document.activeElement as HTMLElement).blur();
    });
    const main = page.locator("main");
    expect(await main.evaluate(labelsOutsideTheirCard)).toEqual([]);
    // The crosshair runs straight through a column: left, right, and the temperatures' own.
    const columns = await main.evaluate(plotEdgesByColumn);
    expect(columns.filter((edges) => edges.length > 0)).toHaveLength(3);
    for (const edges of columns) expect(edges.length).toBeLessThanOrEqual(1);
    await expect(main).toHaveScreenshot("host-server-details.png");
    await expectNoAccessibilityViolations(page);

    // Another page load starts with them closed.
    await page.reload();
    await expect(page.locator("[data-line]").first()).toBeVisible();
    await expect(page.getByRole("button", { name: /^Hide / })).toHaveCount(0);
  });

  test("picks a range with the keyboard, for this host and the next", async ({ page }) => {
    await serveHost(page, "server");
    await serveHost(page, "raspberryPi");
    await openHost(page, "server");
    const picker = page.getByRole("group", { name: "Time range" });
    await picker.getByRole("button", { name: "1 h" }).focus();
    for (let presses = 0; presses < 3; presses += 1) await page.keyboard.press("Tab");
    await page.keyboard.press("Space");
    const week = picker.getByRole("button", { name: "7 d" });
    await expect(week).toHaveAttribute("aria-pressed", "true");
    const cpu = page.locator('[data-panel="cpu"]');
    await expect(cpu.locator("svg")).toContainText("25 Nov");
    await openHost(page, "raspberryPi");
    await expect(week).toHaveAttribute("aria-pressed", "true");
    await expect(cpu.locator("svg")).toContainText("25 Nov");
  });

  test("fits a narrow window", async ({ page }) => {
    await serveHost(page, "server");
    await page.addInitScript(() => {
      localStorage.setItem("elohim.range.host", "7d");
    });
    await page.setViewportSize({ width: 520, height: 3200 });
    await openHost(page, "server");
    await expect(page.locator("main")).toHaveScreenshot("host-server-narrow.png");
    await expectNoAccessibilityViolations(page);

    // Cut text has the whole of it as a tooltip, and what fits has none.
    const mounts = page.locator("[data-mount]");
    await mounts.getByText(/^\/srv\/backups/).hover();
    await expect(page.getByRole("tooltip")).toHaveText(/verified-copies-of-the-media-library$/);
    await mounts.getByText("/mnt/usb backup", { exact: true }).hover();
    await expect(page.getByRole("tooltip")).toHaveCount(0);
  });

  // The readout's values don't wrap, so in a narrow card it's the place and the names that give way.
  for (const width of [360, 520, 900]) {
    test(`keeps the readouts in their cards and the time labels apart at ${String(width)} px`, async ({
      page,
    }) => {
      await serveHost(page, "server");
      await page.addInitScript(() => {
        localStorage.setItem("elohim.range.host", "7d");
      });
      await page.setViewportSize({ width, height: 3000 });
      await openHost(page, "server");
      await page.locator('[data-panel="network"] button').click();
      await expect(
        page.locator('[data-panel="network-interfaces"] [data-line]').first(),
      ).toBeVisible();

      for (const id of ["memory", "disk-usage", "disk-transfer", "network-interfaces"]) {
        const card = page.locator(`[data-panel="${id}"]`);
        const plot = card.locator("svg rect").first();
        for (const part of [0.05, 0.5, 0.95]) {
          const { width: plotWidth = 0, height = 0 } = (await plot.boundingBox()) ?? {};
          await plot.hover({ position: { x: plotWidth * part, y: height / 2 } });
          await expect(card.locator("[data-readout]")).toBeVisible();
          expect(await card.evaluate(overflowOfReadout)).toEqual([]);
        }
      }
      const main = page.locator("main");
      expect(await main.evaluate(overlappingTimeLabels)).toEqual([]);
      expect(await main.evaluate(labelsOutsideTheirCard)).toEqual([]);
    });
  }
});

type Machine = (typeof fixtureMachines)[FixtureHost];

const Down = {
  code: "down",
  severity: "down",
  reason: "The agent doesn't answer the hub.",
} as const;
const FailedUpdate = {
  code: "updateFailed",
  severity: "warning",
  reason: "The last update of the agent failed.",
  since: fixtureEnd - 3_600_000,
} as const;

const outdatedPi: Machine = {
  ...fixtureMachines.raspberryPi,
  agent: { ...exampleMachine().agent, version: "v0.2.1" } as Machine["agent"],
  update: { state: "available", targetVersion: "v0.3.0" },
};
/** Down after a failed update. */
const brokenPi: Machine = {
  ...outdatedPi,
  ...notUp("down", Down),
  conditions: [Down, FailedUpdate],
  update: {
    state: "failed",
    targetVersion: "v0.3.0",
    startedAt: fixtureEnd - 3_700_000,
    failureReason: "timeout",
  },
};

test.describe("host header, banners and Update agent", () => {
  test("pass axe with several banners, and in the dialog", async ({ page, baseURL }) => {
    const watch = await watchPage(page);
    await serveHost(page, "raspberryPi", brokenPi);
    await openHost(page, "raspberryPi");
    await expect(page.getByRole("alert")).toContainText("Last seen 1 Dec 2026, 11:59.");
    await expect(page).toHaveTitle("pi1 · Elohim");
    await expectNoAccessibilityViolations(page);

    await serveHost(page, "raspberryPi", outdatedPi);
    await openHost(page, "raspberryPi");
    await page.getByRole("button", { name: "Update agent" }).click();
    await expect(page.getByRole("alertdialog")).toContainText("from v0.2.1 to v0.3.0");
    await expectNoAccessibilityViolations(page);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });

  // A live region has to be there before its text is, or a screen reader can miss that.
  test("has its status region before an update starts, without a gap", async ({
    page,
    browserName,
  }) => {
    await serveHost(page, "raspberryPi", outdatedPi);
    await openHost(page, "raspberryPi");
    const region = page.locator('[data-panel="header"]').getByRole("status");
    await expect(region).toHaveCount(1);
    await expect(region).toBeEmpty();
    const chip = page.getByText("Update available", { exact: true }).locator("..");
    const regionLeft = await region.evaluate((element) => element.getBoundingClientRect().left);
    const chipRight = await chip.evaluate((element) => element.getBoundingClientRect().right);
    expect(Math.abs(regionLeft - chipRight)).toBeLessThan(0.5);
    // Playwright works roles out by itself; only Chromium can be asked for its own tree.
    if (browserName !== "chromium") return;
    const session = await page.context().newCDPSession(page);
    const { root } = await session.send("DOM.getDocument");
    const { nodeId } = await session.send("DOM.querySelector", {
      nodeId: root.nodeId,
      selector: '[data-panel="header"] [role="status"]',
    });
    const { nodes } = await session.send("Accessibility.queryAXTree", { nodeId, role: "status" });
    expect(nodes).toHaveLength(1);
    expect(nodes[0]?.ignored).toBe(false);
  });

  test("gives the full time of last seen to the keyboard", async ({ page }) => {
    await serveHost(page, "raspberryPi", brokenPi);
    await openHost(page, "raspberryPi");
    const header = page.locator('[data-panel="header"]');
    await header.getByRole("button", { name: "Update agent" }).focus();
    await page.keyboard.press("Shift+Tab");
    await expect(header.locator("time")).toBeFocused();
    await expect(page.getByRole("tooltip")).toHaveText("1 Dec 2026, 11:59");
  });

  // The hub itself answers the request, and has no such host.
  test("updates with the keyboard, and shows the hub's refusal", async ({ page }) => {
    await serveHost(page, "raspberryPi", outdatedPi);
    await openHost(page, "raspberryPi");
    const button = page.getByRole("button", { name: "Update agent" });
    await button.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("alertdialog");
    await expect(dialog.getByRole("button", { name: "Cancel" })).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(button).toBeFocused();

    await page.keyboard.press("Enter");
    await page.keyboard.press("Tab");
    await expect(dialog.getByRole("button", { name: "Update agent" })).toBeFocused();
    const refused = page.waitForResponse("**/api/v1/machines/raspberryPi/update");
    await page.keyboard.press("Enter");
    expect((await refused).status()).toBe(404);
    await expect(page.locator('[data-panel="header"]')).toContainText("The hub answered 404");
    await expect(button).toBeFocused();
  });

  test("leaves no tooltip open after a click", async ({ page }) => {
    await serveHost(page, "raspberryPi", outdatedPi);
    await page.route("**/api/v1/machines/raspberryPi/update", (route) =>
      route.fulfill({ status: 202 }),
    );
    await openHost(page, "raspberryPi");
    await page.getByRole("button", { name: "Update agent" }).click();
    const updating = { ...outdatedPi.update, state: "updating", startedAt: fixtureEnd };
    await page.route("**/api/v1/machines/raspberryPi", (route) =>
      route.fulfill({ json: { ...outdatedPi, update: updating } }),
    );
    await page.getByRole("alertdialog").getByRole("button", { name: "Update agent" }).click();
    await expect(page.getByText("Updating to v0.3.0")).toBeVisible();
    await expect(page.getByRole("button", { name: "Update agent" })).toBeFocused();
    await expect(page.getByRole("tooltip")).toHaveCount(0);
  });

  test("keep long names and addresses within a narrow window", async ({ page }) => {
    const longTexts = {
      displayName: "a-name-without-any-place-to-break-".padEnd(64, "x"),
      address: "2001:db8:85a3:8d3:1319:8a2e:370:7348",
      agent: { ...outdatedPi.agent, hardwareModel: "M".repeat(256), osVersion: "9".repeat(64) },
    };
    await serveHost(page, "raspberryPi", { ...brokenPi, ...longTexts });
    await page.setViewportSize({ width: 360, height: 1200 });
    await openHost(page, "raspberryPi");
    const main = page.locator("main");
    await expect(main.getByRole("heading", { level: 1 })).toHaveText(longTexts.displayName);
    const sideways = await main.evaluate((element) => {
      const found: string[] = [];
      const { right } = element.getBoundingClientRect();
      for (const inner of element.querySelectorAll("[data-panel='header'] *, [role] p, nav *"))
        if (inner.getBoundingClientRect().right > right + 0.5) found.push(inner.outerHTML);
      return found;
    });
    expect(sideways).toEqual([]);
    expect(await main.evaluate((element) => element.scrollWidth - element.clientWidth)).toBe(0);
  });
});
