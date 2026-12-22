import { expect as expectSoon, type Locator, type Page, test } from "@playwright/test";

import {
  enrollmentOf,
  expectExposedChip,
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  expectPlainChip,
  freePort,
  hasLinesOfTwoPoints,
  watchPage,
  withAgent,
  withHubToSetUp,
  withOwnHub,
} from "./support";

// m1/settings-screens AC-11: Settings and a host's modules with nothing
// answered in the hub's place, in each browser with a hub, a data folder and an
// agent of its own. The agent has made-up metrics and the real diagnostics
// module.

/**
 * How long the hub and its agent may take over what they're asked. No state
 * that lasts only a moment (Fetching, Starting, Running…) is ever waited for.
 */
const AnswerWithinMilliseconds = 20_000;
const expect = expectSoon.configure({ timeout: AnswerWithinMilliseconds });
// A click or a fill that can't be done fails as soon, which leaves time to stop the programs.
test.use({ actionTimeout: AnswerWithinMilliseconds });

/** An agent that has just enrolled is dialed again, and has to answer. */
const UpWithinMilliseconds = 90_000;
/** Two points of the heartbeat, which is collected every 15 seconds. */
const ChartWithinMilliseconds = 60_000;

const ImageRepository = "registry.example.com/elohim-agent";

/** How a run that was answered ends: how long it took, never a number to rely on, and the result's size. */
const AnsweredPattern = /^Answered in \d+(\.\d)? m?s, /;

/** The most the module sends back, and as long a note as the form accepts, in two bytes a character. */
const LargestPayloadBytes = 16_384;
const noteTheModuleRefuses = "é".repeat(64);
const ShortNote = "Note from the settings";

const saveBar = (page: Page) => page.getByRole("region", { name: "Unsaved changes" });

/** Saves what was typed, and waits until the hub has it. */
async function save(page: Page) {
  await saveBar(page).getByRole("button", { name: "Save" }).click();
  await expect(saveBar(page)).toBeHidden();
}

const hostHeaderChip = (page: Page) => page.locator("header [data-zone-chip]");

/** The host's chips on Hosts, as a tile and in the table, checked by `expectChip`. */
async function checkChipsOnHosts(
  page: Page,
  hubOrigin: string,
  zoneName: string,
  expectChip: (chip: Locator) => Promise<void>,
) {
  await page.goto(`${hubOrigin}/hosts`);
  await page.getByRole("button", { name: "Tile layout" }).click();
  const onTile = page.getByRole("listitem").locator("[data-zone-chip]");
  await expect(onTile).toContainText(zoneName);
  await expectChip(onTile);
  await page.getByRole("button", { name: "Table layout" }).click();
  const inTable = page.locator("tbody tr").locator("[data-zone-chip]");
  await expect(inTable).toContainText(zoneName);
  await expectChip(inTable);
}

/** Makes a zone on its page, starting from Zones. */
async function makeZone(page: Page, hubOrigin: string, name: string, isExposed: boolean) {
  await page.goto(`${hubOrigin}/settings?section=zones`);
  await page.getByRole("link", { name: "New zone" }).click();
  await page.getByLabel("Name").fill(name);
  if (isExposed) await page.getByLabel("Exposed").check();
  await page.getByRole("button", { name: "Save" }).click();
  await expect(page.getByRole("heading", { level: 1, name })).toBeVisible();
}

const moduleCard = (page: Page) => page.locator('[data-module="diagnostics"]');
const moduleState = (page: Page) => moduleCard(page).locator("[data-module-state]");
const modulePanel = (page: Page, id: string) => page.locator(`[data-panel="diagnostics--${id}"]`);

/** When the page was loaded: as it was, unless it was loaded again. */
const loadedAt = (page: Page) => page.evaluate(() => performance.timeOrigin);

test("the fleet is set up, a host's diagnostics module is used, and both end in another tab (AC-11)", async ({
  page,
  context,
}) => {
  // The waits above, the starts and stops of hub and agent (support.ts: 30 s
  // and 15 s at most each), and room for the rest.
  test.setTimeout(360_000);
  await withHubToSetUp(page, async (hubOrigin, distributionPointUrl) => {
    const watch = await watchPage(page);

    // Agent distribution: a URL without the release, then the right one.
    await page.goto(`${hubOrigin}/settings?section=agent-distribution`);
    const releaseStatus = page.locator('[data-panel="release"]');
    await expect(releaseStatus).toContainText("Not set up");
    const releaseFilesUrl = page.getByLabel("Release files URL");
    await releaseFilesUrl.fill(`${distributionPointUrl}/not-here`);
    await page.getByLabel("Agent image repository").fill(ImageRepository);
    await page.getByLabel("Hub address").fill("192.0.2.10");
    await save(page);
    const banner = page.locator("[data-banner]");
    await expect(banner).toContainText("the release files URL has no such file");
    await expect(releaseStatus).toContainText("Not verified");
    await releaseFilesUrl.fill(`${distributionPointUrl}/releases`);
    await save(page);
    await expect(releaseStatus.locator("dd").getByRole("status")).toHaveText("Verified");
    await expect(banner).toHaveCount(0);
    await page.reload();
    await expect(releaseFilesUrl).toHaveValue(`${distributionPointUrl}/releases`);
    await expect(page.getByLabel("Agent image repository")).toHaveValue(ImageRepository);
    await expect(page.getByLabel("Hub address")).toHaveValue("192.0.2.10");

    // Zones, then a host in the plain one, whose bundle has the image that was set.
    await makeZone(page, hubOrigin, "Lab", false);
    await makeZone(page, hubOrigin, "DMZ", true);
    const zoneAddress = page.url();
    const port = await freePort();
    await page.goto(`${hubOrigin}/hosts/new`);
    await page.getByLabel("Display name").fill("birch");
    await page.getByLabel("Address").fill("127.0.0.1");
    await page.getByLabel("Port").fill(String(port));
    await page.getByLabel("Zone").selectOption({ label: "Lab" });
    await page.getByRole("radio", { name: "Docker or TrueNAS app" }).check();
    await expectNoAccessibilityViolations(page);
    await page.getByRole("button", { name: "Save" }).click();
    await expect(page).toHaveURL(/\/hosts\/[a-z2-7]{26}$/);
    const hostAddress = page.url();
    const bundle = await page.locator('[data-panel="enrollment"] pre').innerText();
    // As a boolean: the token in the bundle must not reach the report.
    expect(
      bundle.includes(`image: "${ImageRepository}@sha256:`),
      "the bundle has the image that was set",
    ).toBe(true);

    await withAgent(enrollmentOf(bundle), async () => {
      await expect(page.locator('[data-panel="header"]')).toContainText("Healthy", {
        timeout: UpWithinMilliseconds,
      });

      // The plain zone's chip, then the exposed one's, in the three places that have it.
      await expect(hostHeaderChip(page)).toContainText("Lab");
      await expectPlainChip(hostHeaderChip(page));
      await checkChipsOnHosts(page, hubOrigin, "Lab", expectPlainChip);
      await page.goto(`${hostAddress}?section=settings`);
      await page.getByLabel("Zone", { exact: true }).selectOption({ label: "DMZ (exposed)" });
      await save(page);
      await expect(hostHeaderChip(page)).toContainText("DMZ");
      await expectExposedChip(hostHeaderChip(page));
      await checkChipsOnHosts(page, hubOrigin, "DMZ", expectExposedChip);

      // Developer mode offers the module, which is then enabled on the host.
      await page.goto(`${hostAddress}?section=modules`);
      await expect(page.getByText("This host's agent offers no modules.")).toBeVisible();
      await page.getByRole("link", { name: "developer mode" }).click();
      const developerMode = page.getByRole("switch", { name: "Developer mode" });
      await developerMode.click();
      await expect(developerMode).toBeChecked();
      await expect(developerMode).not.toHaveAttribute("aria-disabled", "true");
      await page.goto(`${hostAddress}?section=modules`);
      await moduleCard(page).getByRole("switch", { name: "Enabled" }).click();
      await expect(moduleState(page)).toHaveText("Running");

      // A note that the form accepts and the module refuses, then a short one.
      // Before the chart: each save starts the module afresh.
      const note = moduleCard(page).getByLabel("Note");
      await note.fill(noteTheModuleRefuses);
      await save(page);
      await expect(moduleState(page)).toHaveText("Failed");
      await expect(moduleCard(page)).toContainText("The module refused its settings.");
      await expectNoAccessibilityViolations(page);
      await note.fill(ShortNote);
      await save(page);
      await expect(moduleState(page)).toHaveText("Running");

      // The Diagnostics section, by its entry in the list.
      const sectionEntry = page.getByRole("link", { name: "Diagnostics" });
      await sectionEntry.click();
      const openedAt = await loadedAt(page);
      const echo = modulePanel(page, "echo");
      await echo.getByLabel("Text").fill("Hello from the browser");
      await echo.getByRole("button", { name: "Send" }).click();
      await expect(echo.getByRole("status").locator("p")).toHaveText(AnsweredPattern);
      await expect(echo.getByRole("definition")).toHaveText(["Hello from the browser", ShortNote]);

      const roundTrip = modulePanel(page, "round-trip");
      await roundTrip.getByLabel("Payload size in bytes").fill(String(LargestPayloadBytes));
      await roundTrip.getByRole("button", { name: "Measure" }).click();
      await expect(roundTrip.getByRole("status")).toHaveText(AnsweredPattern);
      await expect(roundTrip.getByRole("status")).toContainText("16 KiB");

      const selfTest = modulePanel(page, "self-test");
      await selfTest.getByRole("button", { name: "Run self-test" }).click();
      await expect(selfTest.getByRole("status").locator("p")).toHaveText(AnsweredPattern);
      await expect(selfTest.getByRole("definition")).toHaveText([
        "Failed",
        "Starting it",
        /no such file or directory/,
      ]);

      const testEvents = modulePanel(page, "test-events");
      await expect(testEvents).toContainText("No test events yet.");
      const sendEvent = modulePanel(page, "send-test-event");
      await sendEvent.getByLabel("Message").fill("Sent from the browser");
      await sendEvent.getByRole("button", { name: "Send event" }).click();
      await expect(testEvents.locator("tbody tr")).toHaveCount(1);
      await expect(testEvents.locator("tbody tr")).toContainText("Sent from the browser");

      await expect
        .poll(() => hasLinesOfTwoPoints(page, "diagnostics--heartbeat"), {
          message: "the heartbeat's line has two points",
          timeout: ChartWithinMilliseconds,
        })
        .toBe(true);
      await expectNoAccessibilityViolations(page);

      // Developer mode ends in a second tab, and the first follows without a reload.
      const secondTab = await context.newPage();
      const secondWatch = await watchPage(secondTab);
      await secondTab.goto(`${hubOrigin}/settings?section=developer-mode`);
      await secondTab.getByRole("switch", { name: "Developer mode" }).click();
      const turnOffDialog = secondTab.getByRole("alertdialog", {
        name: "Turn off developer mode?",
      });
      await expect(turnOffDialog).toContainText("1 host has the diagnostics module enabled.");
      await expect(sectionEntry).toBeVisible();
      await turnOffDialog.getByRole("button", { name: "Turn off developer mode" }).click();
      await expect(
        page.getByText("The section of the module diagnostics isn't on this page now."),
      ).toBeVisible();
      await expect(sectionEntry).toHaveCount(0);
      await expect(echo).toHaveCount(0);

      // So does the zone, and its chip goes from the first.
      await secondTab.goto(zoneAddress);
      await secondTab.getByRole("button", { name: "Delete zone" }).click();
      const deleteDialog = secondTab.getByRole("alertdialog", { name: "Delete DMZ?" });
      await expect(deleteDialog).toContainText("1 host is in it, and will be in no zone.");
      await expect(hostHeaderChip(page)).toBeVisible();
      await deleteDialog.getByRole("button", { name: "Delete zone" }).click();
      await expect(hostHeaderChip(page)).toHaveCount(0);
      expect(await loadedAt(page)).toBe(openedAt);

      // The zone's page may read it once more while it's being deleted, and Chromium
      // reports that 404 on the console itself, which no page can prevent.
      const zoneId = zoneAddress.split("/").at(-1) ?? "";
      secondWatch.consoleErrors = secondWatch.consoleErrors.filter(
        ({ text, url }) => !text.includes("status of 404") || !url.endsWith(`/zones/${zoneId}`),
      );
      expectPageStayedWithinTheHub(secondWatch, hubOrigin);
    });
    expectPageStayedWithinTheHub(watch, hubOrigin);
  });
});

test("what the hub refuses of a capability's input shows at its field (AC-11)", async ({
  page,
}) => {
  test.setTimeout(240_000);
  await withOwnHub(page, async (hubOrigin) => {
    const watch = await watchPage(page);
    /** Asks the hub's API for what the test needs before its page opens. */
    const ask = async (method: string, path: string, data?: object) => {
      const response = await page.request.fetch(`${hubOrigin}/api/v1${path}`, { method, data });
      expect(response.ok(), `${method} ${path}`).toBe(true);
      return (await response.json()) as Record<string, unknown>;
    };
    const port = await freePort();
    const registered = await ask("POST", "/machines", {
      address: "127.0.0.1",
      port,
      displayName: "cedar",
      platform: "docker",
    });
    const machinePath = `/machines/${String(registered.machineId)}`;
    await ask("PATCH", "/settings", { developerMode: true });
    const enrollment = { hubPin: String(registered.pin), token: String(registered.token), port };
    await withAgent(enrollment, async () => {
      /** The states of the host's modules, once the hub has them from its agent. */
      const moduleStates = async () => {
        const { modules } = (await ask("GET", `${machinePath}/modules`)) as {
          modules: { id: string; state: string; stale: boolean }[];
        };
        const states: string[] = [];
        for (const { id, state, stale } of modules) if (!stale) states.push(`${id} ${state}`);
        return states;
      };
      await expect
        .poll(moduleStates, { timeout: UpWithinMilliseconds })
        .toEqual(["diagnostics disabled"]);
      await ask("PUT", `${machinePath}/modules/diagnostics`, { enabled: true });
      await expect.poll(moduleStates).toEqual(["diagnostics running"]);

      await page.goto(
        `${hubOrigin}/hosts/${String(registered.machineId)}?section=diagnostics--section`,
      );
      const sendEvent = modulePanel(page, "send-test-event");
      const message = sendEvent.getByLabel("Message");
      // A character that no one sees, which only the hub's check of the input knows.
      await message.fill("Hidden\u200B character");
      await sendEvent.getByRole("button", { name: "Send event" }).click();
      await expect(message).toHaveAttribute("aria-invalid", "true");
      await expect(sendEvent.getByRole("status")).toContainText("Fix the highlighted fields.");
      await expectNoAccessibilityViolations(page);
      await message.fill("Visible characters");
      await expect(message).not.toHaveAttribute("aria-invalid", "true");
      await sendEvent.getByRole("button", { name: "Send event" }).click();
      await expect(modulePanel(page, "test-events").locator("tbody tr")).toHaveText(
        /Visible characters/,
      );
    });
    // Chromium reports the refusal on the console itself, which no page can prevent.
    watch.consoleErrors = watch.consoleErrors.filter(
      ({ text, url }) => !text.includes("status of 400") || !url.endsWith("/emit_test_event"),
    );
    expectPageStayedWithinTheHub(watch, hubOrigin);
  });
});
