import { expect, type Page, test } from "@playwright/test";

import { exampleMachine } from "../src/fixtures/exampleMachines";
import { fixtureEnd } from "../src/fixtures/metricSeries";
import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  watchPage,
  withOwnHub,
} from "./support";

// m1/host-screens AC-11 and AC-12 (task h): Add host, the enrollment banner with
// the bundle, and Issue new token in Settings. The test hub is a development
// build, which makes no bundle, so the hosts with one are made up in its place.

const MachineId = "abcdefghijklmnopqrstuvwxyz";
const TokenLifetimeMilliseconds = 15 * 60_000;
/** A made-up token, pin and port, which a test can find in the bundle. */
const FakeToken = "c0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ffeeabcd";
const FakePin = "sha256:abababababababababababababababababababababababababababababababab";

function dockerBundle(port: number): string {
  return [
    "services:",
    "  elohim-agent:",
    "    image: registry.example.com/elohim-agent:v0.3.0",
    "    environment:",
    `      ELOHIM_AGENT_TOKEN: "${FakeToken}"`,
    `      ELOHIM_HUB_PIN: "${FakePin}"`,
    "    ports:",
    `      - "${String(port)}:${String(port)}"`,
    "",
  ].join("\n");
}
const LinuxBundle = `curl -fsSL https://hub.example.com/install.sh | sh -s -- --token ${FakeToken}\n`;

const Waiting = {
  code: "waitingForAgent",
  severity: "informational",
  reason: "The hub waits for an agent to enroll with the token.",
} as const;
const Expired = {
  code: "tokenExpired",
  severity: "down",
  reason: "The token expired before an agent used it.",
} as const;

const waitingHost = exampleMachine({
  id: MachineId,
  displayName: "birch",
  address: "birch.example.com",
  platform: "docker",
  state: "awaitingEnrollment",
  health: "informational",
  healthCause: Waiting,
  conditions: [Waiting],
  tokenExpiresAt: fixtureEnd + TokenLifetimeMilliseconds,
  tokenState: "usable",
  meters: {},
  uptimeSeconds: undefined,
  agent: undefined,
  lastSeenAt: undefined,
  clockOffsetMilliseconds: undefined,
  totalMemoryBytes: undefined,
});
const ExpiredHost = {
  ...waitingHost,
  state: "down",
  health: "down",
  healthCause: Expired,
  conditions: [Expired],
  tokenExpiresAt: fixtureEnd - 60_000,
  tokenState: "expired",
};
const upHost = exampleMachine({ id: MachineId, displayName: "birch", platform: "linux" });

/**
 * Serves `machine` in the hub's place, and its new tokens: a bundle on
 * Docker and Linux, which the machine then waits with.
 */
async function serveMachine(page: Page, machine: object, linuxBundle = LinuxBundle) {
  let served = machine;
  await page.clock.setFixedTime(fixtureEnd);
  await page.route(`**/api/v1/machines/${MachineId}`, (route) => route.fulfill({ json: served }));
  await page.route(`**/api/v1/machines/${MachineId}/metrics?*`, (route) =>
    route.fulfill({ json: { pointIntervalMilliseconds: 10_000, series: [] } }),
  );
  await page.route("**/api/v1/release", (route) =>
    route.fulfill({ json: { status: "verified", version: "v0.3.0", artifacts: [] } }),
  );
  const issue = (platform: string) => {
    served = { ...waitingHost, platform };
    return {
      machineId: MachineId,
      pin: FakePin,
      token: FakeToken,
      tokenExpiresAt: waitingHost.tokenExpiresAt,
      bundle: platform === "linux" ? linuxBundle : dockerBundle(7475),
    };
  };
  await page.route("**/api/v1/machines", (route) =>
    route.request().method() === "POST"
      ? route.fulfill({
          status: 201,
          json: issue((route.request().postDataJSON() as { platform: string }).platform),
        })
      : route.fallback(),
  );
  await page.route(`**/api/v1/machines/${MachineId}/token`, (route) =>
    route.fulfill({
      json: issue((route.request().postDataJSON() as { platform: string }).platform),
    }),
  );
}

const banner = (page: Page) => page.locator('[data-panel="enrollment"] section');

test.describe("Add host (AC-12)", () => {
  test("is a host's page with the Save bar, says what's missing and the hub's word on an address, and passes axe", async ({
    page,
  }) => {
    await page.goto("/hosts/new");
    await expect(page.getByRole("heading", { level: 1 })).toHaveText("Add host");
    await expect(page.getByText("Save to add it.")).toBeVisible();
    await expectNoAccessibilityViolations(page);
    const save = page.getByRole("button", { name: "Save" });
    await save.focus();
    await expect(page.getByRole("tooltip")).toHaveText("Fill in Display name and Address first.");

    // The real hub's word on the address, at the field.
    await page.getByLabel("Display name").fill("birch");
    await page.getByLabel("Address").fill("not an address!");
    await save.click();
    await expect(page.getByText("Enter a hostname or an IP address.")).toBeVisible();
    await expect(page.getByLabel("Address")).toBeFocused();
    await expect(page).toHaveURL("/hosts/new");
    await expectNoAccessibilityViolations(page);

    await page.getByRole("button", { name: "Discard" }).click();
    await expect(page).toHaveURL("/hosts");
  });

  test("registers the host on the hub, which can't make a bundle yet, and nothing asks", async ({
    page,
  }) => {
    await withOwnHub(page, async (hubOrigin) => {
      await page.goto(`${hubOrigin}/hosts`);
      await page.goto(`${hubOrigin}/hosts/new`);
      await page.getByLabel("Display name").fill("birch");
      await page.getByLabel("Address").fill("birch.example.com");
      await page.getByRole("button", { name: "Save" }).click();

      await expect(page).toHaveURL(/\/hosts\/[a-z2-7]{26}$/);
      await expect(page.getByRole("heading", { level: 1 })).toHaveText("birch");
      await expect(banner(page)).toBeFocused();
      await expect(banner(page).getByRole("status").first()).toHaveText("No install bundle");
      // A fresh hub has no agent image to put in a Docker bundle.
      await expect(banner(page)).toContainText(
        "The bundle needs Agent image repository, which has no value.",
      );
      await expect(
        banner(page).getByRole("link", { name: "Go to the agent distribution settings" }),
      ).toHaveAttribute("href", "/settings?section=agent-distribution");
      await expectNoAccessibilityViolations(page);

      // It took Add host's place: Back goes to Hosts, without a question.
      await page.goBack();
      await expect(page).toHaveURL(`${hubOrigin}/hosts`);
      await expect(page.getByRole("alertdialog")).toHaveCount(0);
    });
  });

  test("shows the bundle once, with Copy and what to do, and asks before it's left", async ({
    page,
    context,
    browserName,
    baseURL,
  }) => {
    const watch = await watchPage(page);
    await serveMachine(page, waitingHost);
    await page.goto("/hosts/new");
    await page.getByLabel("Display name").fill("birch");
    await page.getByLabel("Address").fill("birch.example.com");
    await page.getByRole("button", { name: "Save" }).click();

    await expect(page).toHaveURL(`/hosts/${MachineId}`);
    await expect(banner(page)).toBeFocused();
    await expect(banner(page)).toContainText("Save this as compose.yaml on the host");
    await expect(banner(page)).toContainText("About 15 minutes left before the token expires.");
    await expectNoAccessibilityViolations(page);

    // Copy writes the bundle as it is. Only Chromium lets a test read the clipboard.
    if (browserName === "chromium") {
      await context.grantPermissions(["clipboard-read", "clipboard-write"]);
      await banner(page).getByRole("button", { name: /^Copy/ }).click();
      const copied = await page.evaluate(() => navigator.clipboard.readText());
      expect(copied).toBe(dockerBundle(7475));
    }

    await page.getByRole("link", { name: "Hosts" }).first().click();
    const question = page.getByRole("alertdialog");
    await expect(question).toContainText("Leave without the bundle?");
    await expectNoAccessibilityViolations(page);
    await question.getByRole("button", { name: "Stay" }).click();
    await expect(page).toHaveURL(`/hosts/${MachineId}`);
    await expect(banner(page)).toContainText(FakeToken);

    // Settings is the same page: no question.
    await page.locator(`a[href="/hosts/${MachineId}?section=settings"]`).click();
    await expect(page.getByRole("alertdialog")).toHaveCount(0);
    await expect(banner(page)).toContainText(FakeToken);
    expectPageStayedWithinTheHub(watch, new URL(baseURL ?? "").origin);
  });
});

// AC-13: the fleet's picture of a host waiting for its agent, with its bundle.
test("a host waiting for its agent matches its baseline", async ({ page }) => {
  await serveMachine(page, waitingHost);
  await page.setViewportSize({ width: 1280, height: 1000 });
  await page.goto("/hosts/new");
  await page.getByLabel("Display name").fill("birch");
  await page.getByLabel("Address").fill("birch.example.com");
  await page.getByRole("button", { name: "Save" }).click();
  await expect(banner(page)).toBeFocused();
  await expect(page.getByText("Loading…")).toHaveCount(0);
  // The banner keeps its focus ring otherwise.
  await banner(page).blur();
  await expect(page.locator("main")).toHaveScreenshot("host-waiting.png");
});

test.describe("the enrollment banner (AC-11)", () => {
  test("says the token expired, and Issue new token shows a new bundle without asking", async ({
    page,
  }) => {
    await serveMachine(page, ExpiredHost);
    await page.goto(`/hosts/${MachineId}`);
    await expect(banner(page).getByRole("status").first()).toHaveText("Token expired");
    await expectNoAccessibilityViolations(page);

    await banner(page).getByRole("button", { name: "Issue new token" }).click();
    await expect(page.getByRole("alertdialog")).toHaveCount(0);
    await expect(banner(page).getByRole("status").first()).toHaveText("Waiting for the agent");
    await expect(banner(page)).toContainText(
      "This is a new token: the bundle shown before won't work any more.",
    );
    await expect(banner(page)).toBeFocused();
  });

  test("is issued again in Settings for the platform picked there, after asking", async ({
    page,
  }) => {
    await serveMachine(page, upHost);
    await page.goto(`/hosts/${MachineId}?section=settings`);
    const token = page.locator('[data-panel="token"]');
    await expect(token.getByRole("radio", { name: "Linux service (systemd)" })).toBeChecked();
    await expectNoAccessibilityViolations(page);

    await token.getByRole("button", { name: "Issue new token" }).click();
    const question = page.getByRole("alertdialog", { name: "Issue a new token for birch?" });
    await expect(question).toBeVisible();
    await expectNoAccessibilityViolations(page);
    await question.getByRole("button", { name: "Issue new token" }).click();

    await expect(banner(page)).toBeFocused();
    await expect(banner(page)).toContainText("Paste this into a root shell on the host (sudo -i).");
    await expect(banner(page).locator("pre")).toHaveText(LinuxBundle.trimEnd());
    await expectNoAccessibilityViolations(page);
  });

  test("scrolls a long bundle in its box, down to the last line", async ({ page }) => {
    await serveMachine(page, upHost, `${"echo step\n".repeat(200)}echo done\n`);
    await page.goto(`/hosts/${MachineId}?section=settings`);
    await page
      .locator('[data-panel="token"]')
      .getByRole("button", { name: "Issue new token" })
      .click();
    await page.getByRole("alertdialog").getByRole("button", { name: "Issue new token" }).click();

    const code = banner(page).locator("pre");
    await expect(code).toContainText("echo done");
    expect((await code.boundingBox())?.height).toBe(384);
    await code.press("End");
    const bottomDistance = () =>
      code.evaluate((box) => box.scrollHeight - box.clientHeight - box.scrollTop);
    await expect.poll(bottomDistance).toBeLessThan(1);
  });
});
