import { expect, type Page, test } from "@playwright/test";

import {
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  Maple,
  watchPage,
  withOwnHub,
} from "./support";

// m2/accounts-and-sessions AC-12, against real hubs: what a role doesn't allow is
// disabled and says so to a pointer, a keyboard and a screen reader, and the hub
// refuses the same. src/App.roles.test.ts goes through every control.

const ViewerReason = "Your role, Viewer, doesn't allow this.";
const OperatorReason = "Your role, Operator, doesn't allow this.";

/** The addresses of a host and a zone of the hub, which Maple makes as an admin. */
async function createHostAndZone(page: Page, hubOrigin: string) {
  const create = async (collection: string, data: object): Promise<string> => {
    const response = await page.request.post(`${hubOrigin}/api/v1/${collection}`, { data });
    expect(response.status()).toBe(201);
    // A new host's answer has what its agent enrolls with, and so another name for the ID.
    const { id, machineId } = (await response.json()) as { id?: string; machineId?: string };
    const createdId = id ?? machineId;
    if (createdId === undefined)
      throw new Error(`the answer to a new one of ${collection} has no ID`);
    return createdId;
  };
  const zoneId = await create("zones", { name: "Lab" });
  const hostId = await create("machines", {
    address: "192.0.2.10",
    displayName: "Birch",
    platform: "linux",
    zoneId,
  });
  return { hostPath: `/hosts/${hostId}`, zonePath: `/settings/zones/${zoneId}`, hostId, zoneId };
}

test("a viewer reads every page, and each control that they can't use says why", async ({
  page,
}) => {
  // It goes through nine pages, most of them with axe.
  test.setTimeout(60_000);
  await withOwnHub(page, async (hubOrigin, changeRole) => {
    const { hostPath, zonePath } = await createHostAndZone(page, hubOrigin);
    changeRole("viewer");
    const watch = await watchPage(page);

    // By keyboard: the button takes the focus, has the reason and does nothing.
    await page.goto(`${hubOrigin}/hosts`);
    const addHost = page.getByRole("button", { name: "Add host" });
    await expect(addHost).toHaveAccessibleDescription(ViewerReason);
    await expect(page.getByRole("link", { name: "Add host" })).toHaveCount(0);
    await expectNoAccessibilityViolations(page);
    for (let presses = 0; presses < 40; presses += 1) {
      await page.keyboard.press("Tab");
      if (await addHost.evaluate((button) => button === document.activeElement)) break;
    }
    await expect(addHost).toBeFocused();
    await expect(page.getByRole("tooltip")).toHaveText(ViewerReason);
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(`${hubOrigin}/hosts`);

    // A page for creating something says why at its address, without a form.
    for (const path of ["/hosts/new", "/settings/zones/new"]) {
      await page.goto(`${hubOrigin}${path}`);
      await expect(page.locator("main").getByText(ViewerReason)).toBeVisible();
      await expect(page.locator("main").getByRole("textbox")).toHaveCount(0);
      await expect(page.getByRole("button", { name: "Save" })).toHaveCount(0);
      await expectNoAccessibilityViolations(page);
    }

    // A form has the stored values, disabled, and one line that says why.
    await page.goto(`${hubOrigin}${zonePath}`);
    await expect(page.getByLabel("Name")).toBeDisabled();
    await expect(page.getByLabel("Name")).toHaveValue("Lab");
    await expect(page.getByRole("button", { name: "Delete zone" })).toHaveAccessibleDescription(
      ViewerReason,
    );
    await expectNoAccessibilityViolations(page);
    await expect(page.locator("main")).toHaveScreenshot("zone-as-viewer.png");

    await page.goto(`${hubOrigin}${hostPath}?section=settings`);
    await expect(page.getByLabel("Display name")).toBeDisabled();
    await expect(page.getByLabel("Display name")).toHaveValue("Birch");
    await expectNoAccessibilityViolations(page);
    for (const path of ["/settings?section=zones", "/settings?section=agent-distribution"]) {
      await page.goto(`${hubOrigin}${path}`);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expect(page.getByText(ViewerReason).first()).toBeAttached();
      await expectNoAccessibilityViolations(page);
    }

    // Their own account is theirs to change, and they can sign out.
    await page.getByRole("button", { name: "Account: maple Viewer" }).click();
    await page.getByRole("link", { name: "Your account" }).click();
    await page.getByLabel("Current password").fill(Maple.password);
    await page.getByLabel("New password").fill("another horse, another battery");
    await page.getByLabel("Repeat password").fill("another horse, another battery");
    await page.getByRole("button", { name: "Change password" }).click();
    await expect(page.getByLabel("Current password")).toHaveValue("");
    // Firefox reports a live channel that was still connecting when the test left the page.
    watch.consoleErrors = watch.consoleErrors.filter(({ text }) => !text.includes("/api/v1/live"));
    expectPageStayedWithinTheHub(watch, hubOrigin);
    await page.getByRole("button", { name: "Account: maple Viewer" }).click();
    await page.getByRole("button", { name: "Sign out" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "Sign in" })).toBeVisible();
  });
});

test("the hub refuses an operator what the UI's forms don't let them store", async ({ page }) => {
  await withOwnHub(page, async (hubOrigin, changeRole) => {
    const { hostPath, zonePath, hostId, zoneId } = await createHostAndZone(page, hubOrigin);
    changeRole("operator");
    const forms = [
      { address: `${hostPath}?section=settings`, field: "Display name", api: `machines/${hostId}` },
      { address: zonePath, field: "Name", api: `zones/${zoneId}` },
      { address: "/settings?section=agent-distribution", field: "Hub address", api: "settings" },
    ];
    for (const { address, field, api } of forms) {
      await page.goto(`${hubOrigin}${address}`);
      await expect(page.getByLabel(field, { exact: true })).toBeDisabled();
      await expect(page.locator("main").getByText(OperatorReason).first()).toBeVisible();
      const refusal = await page.request.patch(`${hubOrigin}/api/v1/${api}`, { data: {} });
      expect(refusal.status(), api).toBe(403);
    }
    for (const collection of ["machines", "zones"]) {
      const refusal = await page.request.post(`${hubOrigin}/api/v1/${collection}`, { data: {} });
      expect(refusal.status(), collection).toBe(403);
    }
  });
});

test("a role that changes while a form is open shows as a refusal, and then in the form", async ({
  page,
}) => {
  await withOwnHub(page, async (hubOrigin, changeRole) => {
    const { zonePath } = await createHostAndZone(page, hubOrigin);
    await page.goto(`${hubOrigin}${zonePath}`);
    await page.getByLabel("Name").fill("Lab 2");
    changeRole("viewer");
    await page.getByRole("button", { name: "Save" }).click();
    await expect(page.getByText("Your role doesn't allow this")).toBeVisible();
    await expect(page.getByLabel("Name")).toHaveValue("Lab 2");
    await expectNoAccessibilityViolations(page);

    page.on("dialog", (dialog) => void dialog.accept());
    await page.reload();
    await expect(page.getByLabel("Name")).toBeDisabled();
    await expect(page.getByLabel("Name")).toHaveValue("Lab");
    changeRole("admin");
    await page.reload();
    await expect(page.getByLabel("Name")).toBeEnabled();
  });
});
