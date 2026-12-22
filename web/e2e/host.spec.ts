import { expect, type Locator, type Page, test } from "@playwright/test";

import { exampleMachine, notUp } from "../src/fixtures/exampleMachines";
import { type FixtureHost, fixtureMachines, hostHistory } from "../src/fixtures/hosts";
import { fixtureEnd } from "../src/fixtures/metricSeries";
import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  watchPage,
  withOwnHub,
} from "./support";

// m1/host-screens AC-7 to AC-11: the host's page, declared by the hub, with the
// hub's thresholds and made-up hosts behind its operations.

/**
 * Answers for one host in the hub's place, and a live channel that is quiet.
 * Its history ends at `historyEnd`: when it was last seen, or its metrics stopped.
 */
async function serveHost(
  page: Page,
  host: FixtureHost,
  machine: object = fixtureMachines[host],
  historyEnd = fixtureEnd,
) {
  await page.clock.setFixedTime(fixtureEnd);
  await page.route(`**/api/v1/machines/${host}`, (route) => route.fulfill({ json: machine }));
  // The test hub is a development build, which has no release.
  await page.route("**/api/v1/release", (route) =>
    route.fulfill({ json: { status: "verified", version: "v0.3.0", artifacts: [] } }),
  );
  await page.route(`**/api/v1/machines/${host}/metrics?*`, (route) => {
    const parameters = new URL(route.request().url()).searchParams;
    const history = hostHistory(host, {
      name: parameters.get("name") ?? "",
      from: Number(parameters.get("from")),
      to: Number(parameters.get("to")),
      points: Number(parameters.get("points")),
    });
    const series = [];
    for (const answeredSeries of history.series) {
      const points = [];
      for (const point of answeredSeries.points) if (point[0] <= historyEnd) points.push(point);
      if (points.length > 0) series.push({ ...answeredSeries, points });
    }
    return route.fulfill({ json: { ...history, series } });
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
/** When the Raspberry Pi was last seen, or its metrics stopped, in the pages below. */
const TenMinutesBefore = fixtureEnd - 600_000;
const NoMetrics = {
  code: "noMetrics",
  severity: "critical",
  reason: "The agent is connected, but no metrics arrive from it.",
  since: TenMinutesBefore,
} as const;
const SkewedClock = {
  code: "clockSkewed",
  severity: "warning",
  reason: "The host's clock is too far off the hub's.",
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

/** The Raspberry Pi in the states the fixture hosts don't show: down, and critical and warning by its connection. */
const piInEachState: [state: string, machine: Machine, historyEnd: number][] = [
  [
    "down",
    { ...fixtureMachines.raspberryPi, ...notUp("down", Down), lastSeenAt: TenMinutesBefore },
    TenMinutesBefore,
  ],
  [
    "critical",
    {
      ...fixtureMachines.raspberryPi,
      health: "critical",
      healthCause: NoMetrics,
      conditions: [NoMetrics],
      meters: {},
      uptimeSeconds: undefined,
    },
    TenMinutesBefore,
  ],
  [
    "warning",
    {
      ...fixtureMachines.raspberryPi,
      health: "warning",
      healthCause: SkewedClock,
      conditions: [SkewedClock],
      clockSkewed: true,
    },
    fixtureEnd,
  ],
];

// AC-13: the fleet's pictures, of one host in each state. The fixture hosts
// above are critical and warning by their meters, and healthy; waiting for its
// agent is in enrollment.spec.ts, with its bundle.
test.describe("host page in each state (AC-13)", () => {
  for (const [state, machine, historyEnd] of piInEachState) {
    test(`${state} matches its baseline and passes axe`, async ({ page }) => {
      await serveHost(page, "raspberryPi", machine, historyEnd);
      await page.setViewportSize({ width: 1280, height: Heights.raspberryPi + 80 });
      await openHost(page, "raspberryPi");
      await expect(page.locator("main")).toHaveScreenshot(`host-${state}.png`);
      await expectNoAccessibilityViolations(page);
    });
  }
});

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
    // The state's, and the refusal's beside Update agent (task h): both there, empty.
    const regions = page.locator('[data-panel="header"]').getByRole("status");
    await expect(regions).toHaveCount(2);
    await expect(regions.last()).toBeEmpty();
    const region = regions.first();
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

/** Answers a save with a problem, in the hub's place. */
async function refuseSave(
  page: Page,
  problem: { status: number; title: string; errors?: object[] },
) {
  await page.route("**/api/v1/machines/raspberryPi", (route) =>
    route.request().method() === "PATCH"
      ? route.fulfill({
          status: problem.status,
          contentType: "application/problem+json",
          body: JSON.stringify({ type: "about:blank", ...problem }),
        })
      : route.fallback(),
  );
}

async function openSettings(page: Page) {
  await page.goto("/hosts/raspberryPi?section=settings");
  await expect(page.getByLabel("Display name")).toBeVisible();
}

const WrongAddress = { pointer: "/address", detail: "Enter a hostname or an IP address." };

test.describe("host Settings (AC-11)", () => {
  test("match their baseline with a change and errors, and pass axe in every state", async ({
    page,
  }) => {
    await serveHost(page, "raspberryPi");
    await refuseSave(page, { status: 400, title: "Bad Request", errors: [WrongAddress] });
    await page.setViewportSize({ width: 1280, height: 900 });
    await openSettings(page);
    await expectNoAccessibilityViolations(page);

    await page.getByLabel("Address").fill("192.0.2");
    await page.getByRole("button", { name: "Save" }).click();
    await expect(page.getByText(WrongAddress.detail)).toBeVisible();
    await expect(page.getByLabel("Address")).toBeFocused();
    await page.getByRole("radio", { name: "Mint" }).check();
    await page.getByLabel("Port").fill("70000");
    await page.getByLabel("Port").blur();
    await expect(page.locator("main")).toHaveScreenshot("host-settings.png");
    await expectNoAccessibilityViolations(page);

    await page.getByRole("link", { name: "Hosts" }).last().click();
    await expect(page.getByRole("alertdialog")).toContainText("Leave without saving?");
    await expectNoAccessibilityViolations(page);
  });

  test("ask before the section, Back and closing the tab, and keep the focus on No", async ({
    page,
  }) => {
    await serveHost(page, "raspberryPi");
    await openHost(page, "raspberryPi");
    await page.locator('a[href="/hosts/raspberryPi?section=settings"]').click();
    const displayName = page.getByLabel("Display name");
    await displayName.fill("attic");
    const question = page.getByRole("alertdialog");

    const overview = page.locator('a[href="/hosts/raspberryPi?section=overview"]');
    await overview.focus();
    await page.keyboard.press("Enter");
    await expect(question.getByRole("button", { name: "Keep editing" })).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(question).toHaveCount(0);
    await expect(overview).toBeFocused();
    await expect(displayName).toHaveValue("attic");

    await displayName.focus();
    await page.evaluate(() => {
      history.back();
    });
    await expect(question).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(question).toHaveCount(0);
    await expect(displayName).toBeFocused();
    await expect(page).toHaveURL(/section=settings/);

    const asked = page.waitForEvent("dialog");
    const closing = page.close({ runBeforeUnload: true });
    const beforeUnload = await asked;
    expect(beforeUnload.type()).toBe("beforeunload");
    await beforeUnload.dismiss();
    await closing;

    await page.getByRole("button", { name: "Discard" }).click();
    await overview.click();
    await expect(displayName).toHaveCount(0);
    await expect(question).toHaveCount(0);
  });

  test("can be changed with the keyboard, never under the Save bar", async ({ page }) => {
    await serveHost(page, "raspberryPi");
    await page.setViewportSize({ width: 1280, height: 420 });
    await openSettings(page);
    await page.getByLabel("Display name").focus();
    await page.keyboard.type("x");
    const bar = page.getByRole("region", { name: "Unsaved changes" });
    for (const focused of [
      page.getByLabel("Address"),
      page.getByLabel("Port"),
      // m1/settings-screens AC-6: the zone's dropdown, after Port.
      page.getByLabel("Zone", { exact: true }),
      page.getByRole("radio", { name: "Pink" }),
      page.getByRole("radio", { name: /^Best guess/ }),
    ]) {
      await page.keyboard.press("Tab");
      await expect(focused).toBeFocused();
      const { y = 0, height = 0 } = (await focused.boundingBox()) ?? {};
      const { y: barTop = 0 } = (await bar.boundingBox()) ?? {};
      expect(y + height).toBeLessThanOrEqual(barTop);
    }
    await page.keyboard.press("ArrowDown");
    await expect(page.getByRole("radio", { name: "Raspberry Pi", exact: true })).toBeChecked();
    // Then Issue new token's card (task h), which waits for the changes, and the bar.
    const token = page.locator('[data-panel="token"]');
    for (const focused of [
      token.getByRole("radio", { name: "Linux service (systemd)" }),
      token.getByRole("button", { name: "Issue new token" }),
    ]) {
      await page.keyboard.press("Tab");
      await expect(focused).toBeFocused();
      const { y = 0, height = 0 } = (await focused.boundingBox()) ?? {};
      const { y: barTop = 0 } = (await bar.boundingBox()) ?? {};
      expect(y + height).toBeLessThanOrEqual(barTop);
    }
    await page.keyboard.press("Tab");
    await expect(page.getByRole("button", { name: "Discard" })).toBeFocused();
  });

  test("fit a narrow window, with long values too", async ({ page }) => {
    const displayName = "a-name-without-any-place-to-break-".padEnd(64, "x");
    await serveHost(page, "raspberryPi", {
      ...fixtureMachines.raspberryPi,
      displayName,
      address: `${"a".repeat(63)}.${"b".repeat(63)}.example`,
    });
    const detail = `No:${"z".repeat(200)}`;
    await refuseSave(page, {
      status: 400,
      title: "Bad Request",
      errors: [
        { pointer: "/port", detail },
        { pointer: "/other", detail },
      ],
    });
    await page.setViewportSize({ width: 360, height: 1500 });
    await openSettings(page);
    await page.getByLabel("Port").fill("22");
    await page.getByRole("button", { name: "Save" }).click();
    const bar = page.getByRole("region", { name: "Unsaved changes" });
    await expect(bar.getByRole("alert")).toContainText("Not saved.");
    const main = page.locator("main");
    expect(await main.evaluate((element) => element.scrollWidth - element.clientWidth)).toBe(0);
    for (const part of [page.locator('[data-panel="settings"]'), bar]) {
      const sideways = await part.evaluate((element) => {
        const found: string[] = [];
        const { right } = element.getBoundingClientRect();
        for (const inner of element.querySelectorAll("*"))
          if (inner.getBoundingClientRect().right > right + 0.5) found.push(inner.outerHTML);
        return found;
      });
      expect(sideways).toEqual([]);
    }
    await expectNoAccessibilityViolations(page);
  });

  // The bar grows as a long reason wraps: what has to stay clear of it goes by its height now.
  for (const width of [360, 1280]) {
    test(`keep the focused field and the note about paused live updates clear of the Save bar at ${String(width)} px`, async ({
      page,
    }) => {
      await serveHost(page, "raspberryPi");
      await page.routeWebSocket("**/api/v1/live", (socket) => socket.close());
      const reason = "This is not a field that the form knows about, so the bar says it. ".repeat(
        4,
      );
      await refuseSave(page, {
        status: 400,
        title: "Bad Request",
        errors: [{ pointer: "/zone", detail: reason }],
      });
      await page.setViewportSize({ width, height: 640 });
      await openSettings(page);
      await page.getByLabel("Port").fill("22");
      await page.getByRole("button", { name: "Save" }).click();
      const bar = page.getByRole("region", { name: "Unsaved changes" });
      await expect(bar.getByRole("alert")).toContainText(reason.trim());
      const barTop = async () => (await bar.boundingBox())?.y ?? 0;
      const bottomOf = async (shown: Locator) => {
        const { y = 0, height = 0 } = (await shown.boundingBox()) ?? {};
        return y + height;
      };

      const note = page.getByText("Live updates paused.");
      await expect(note).toBeVisible();
      expect(await bottomOf(note)).toBeLessThanOrEqual(await barTop());

      // From Discard back, past Issue new token's card (task h), into the form: its last group of choices.
      await bar.getByRole("button", { name: "Discard" }).focus();
      const issue = page
        .locator('[data-panel="token"]')
        .getByRole("button", { name: "Issue new token" });
      await page.keyboard.press("Shift+Tab");
      await expect(issue).toBeFocused();
      expect(await bottomOf(issue)).toBeLessThanOrEqual(await barTop());
      await page.keyboard.press("Shift+Tab");
      await page.keyboard.press("Shift+Tab");
      const lastChoice = page.getByRole("radio", { name: /^Best guess/ });
      await expect(lastChoice).toBeFocused();
      expect(await bottomOf(lastChoice)).toBeLessThanOrEqual(await barTop());
      await page.getByLabel("Display name").focus();
      await page.getByLabel("Port").focus();
      expect(await bottomOf(page.getByLabel("Port"))).toBeLessThanOrEqual(await barTop());
    });
  }

  // Nothing is made up here: the hub stores the values, and gives them back.
  test("are stored by the hub, and shown after a reload and in Hosts", async ({ page }) => {
    await withOwnHub(page, async (hubOrigin) => {
      const addresses = ["192.0.2.10", "192.0.2.11"];
      const machineIds: string[] = [];
      for (const address of addresses) {
        const registered = await page.request.post(`${hubOrigin}/api/v1/machines`, {
          data: { address, displayName: address, platform: "linux", chipColor: "aqua" },
        });
        expect(registered.status()).toBe(201);
        machineIds.push(((await registered.json()) as { machineId: string }).machineId);
      }
      await page.goto(`${hubOrigin}/hosts/${machineIds[0] ?? ""}?section=settings`);
      const save = page.getByRole("button", { name: "Save" });
      await page.getByLabel("Address").fill("192.0.2.11");
      await save.click();
      await expect(page.getByLabel("Address")).toHaveAccessibleDescription(
        "Another host already has this address and port.",
      );
      await expect(page.getByLabel("Address")).toBeFocused();
      await page.getByLabel("Address").fill("no good");
      await save.click();
      await expect(page.getByLabel("Address")).toHaveAttribute("aria-invalid", "true");
      await expect(page.getByLabel("Address")).toBeFocused();

      await page.getByLabel("Display name").fill(" birch ");
      await page.getByLabel("Address").fill("BIRCH.Example");
      await page.getByLabel("Port").fill("7476");
      await page.getByRole("radio", { name: "Mint" }).check();
      await page.getByRole("radio", { name: "NAS", exact: true }).check();
      await save.click();
      await expect(save).toHaveCount(0);
      await expect(page.getByRole("heading", { level: 1 })).toHaveText("birch");

      const expectStored = async () => {
        await expect(page.getByLabel("Display name")).toHaveValue("birch");
        await expect(page.getByLabel("Address")).toHaveValue("birch.example");
        await expect(page.getByLabel("Port")).toHaveValue("7476");
        await expect(page.getByRole("radio", { name: "Mint" })).toBeChecked();
        await expect(page.getByRole("radio", { name: "NAS", exact: true })).toBeChecked();
      };
      await expectStored();
      await page.reload();
      await expectStored();

      // The list, seen before: it doesn't wait for its next refetch.
      const hosts = page.getByRole("link", { name: "Hosts" }).last();
      await hosts.click();
      await page.getByRole("link", { name: "birch" }).click();
      await page.getByRole("link", { name: "Settings" }).last().click();
      await page.getByLabel("Display name").fill("cedar");
      await page.getByRole("radio", { name: /^Best guess/ }).check();
      await save.click();
      await expect(save).toHaveCount(0);
      await hosts.click();
      await expect(page.getByRole("link", { name: "cedar" })).toBeVisible();
      await expect(page.getByRole("link", { name: "birch" })).toHaveCount(0);
    });
  });
});
