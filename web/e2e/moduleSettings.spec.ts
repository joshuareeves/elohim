import { readFileSync } from "node:fs";

import { expect, type Page, test } from "@playwright/test";

import type { components } from "../src/api/openapi.gen";
import { notUp } from "../src/fixtures/exampleMachines";
import { fixtureMachines } from "../src/fixtures/hosts";
import { fixtureEnd } from "../src/fixtures/metricSeries";
import { expectNoAccessibilityViolations } from "./support";

// m1/settings-screens AC-8, and what it asks of task g for AC-11: Host → Modules
// from made-up answers in the hub's place, at a fixed time. Axe on Modules
// empty, with one card changed, with a schema that can't be a form and on a
// host that isn't up; a baseline of a running, a failed, an unavailable and a
// disabled module.

type MachineModule = components["schemas"]["MachineModule"];

const hostScreen = JSON.parse(
  readFileSync(new URL("../../internal/hub/screens/core/host.json", import.meta.url), "utf8"),
) as unknown;

const ModulesAddress = "/hosts/server?section=modules";

const BackupSchema = {
  type: "object",
  additionalProperties: false,
  required: ["repository"],
  properties: {
    repository: {
      type: "string",
      title: "Repository",
      description: "Where the snapshots go, such as sftp:backup.example:/srv/restic.",
    },
    keepDaily: { type: "integer", title: "Daily snapshots to keep", minimum: 1, default: 7 },
    verify: { type: "boolean", title: "Check the repository after each run" },
  },
};

/** A running, a failed, an unavailable and a disabled module, by their IDs. */
const ModulesInFourStates: MachineModule[] = [
  {
    id: "backup",
    title: "Backup",
    version: "v2.1.0",
    available: true,
    availabilityReason: "found restic 0.17",
    stale: false,
    enabled: true,
    config: { repository: "sftp:backup.example:/srv/restic", keepDaily: 7, verify: true },
    configSchema: BackupSchema,
    state: "running",
  },
  {
    id: "diagnostics",
    title: "Diagnostics",
    version: "1",
    available: true,
    availabilityReason: "runs on every host",
    stale: false,
    enabled: false,
    config: {},
    configSchema: {
      type: "object",
      additionalProperties: false,
      properties: {
        note: {
          type: "string",
          maxLength: 64,
          title: "Note",
          description:
            "Sent back with every echo, which shows that settings saved here reach the module.",
        },
      },
    },
    state: "disabled",
  },
  { id: "docker", available: false, stale: false, enabled: true, config: {}, state: "unavailable" },
  {
    id: "zfs",
    title: "ZFS snapshots",
    version: "0.4.2",
    available: true,
    availabilityReason: "found the pool tank",
    stale: false,
    enabled: true,
    config: {},
    configSchema: { type: "object", properties: {} },
    state: "failed",
    stateReason: "crashed",
  },
];

interface Served {
  modules?: MachineModule[];
  machine?: object;
}

/** Answers in the hub's place for the server fixture, and a live channel that is quiet. */
async function serveModules(page: Page, served: Served = {}) {
  await page.clock.setFixedTime(fixtureEnd);
  await page.route("**/api/v1/screens/host?machine=server", (route) =>
    route.fulfill({ json: hostScreen }),
  );
  await page.route("**/api/v1/machines/server", (route) =>
    route.fulfill({ json: served.machine ?? fixtureMachines.server }),
  );
  await page.route("**/api/v1/release", (route) =>
    route.fulfill({ json: { status: "verified", version: "v0.3.0", artifacts: [] } }),
  );
  await page.route("**/api/v1/machines/server/modules", (route) =>
    route.fulfill({ json: { modules: served.modules ?? ModulesInFourStates } }),
  );
  await page.routeWebSocket("**/api/v1/live", (socket) => {
    socket.onMessage((message) => {
      const sent = JSON.parse(String(message)) as { type: string; topic: unknown };
      if (sent.type === "subscribe")
        socket.send(JSON.stringify({ type: "subscribed", topic: sent.topic }));
    });
  });
}

async function settled(page: Page) {
  await expect(page.locator("[data-host-modules]")).toBeVisible();
  await expect(page.getByText("Loading…")).toHaveCount(0);
  await page.mouse.move(0, 0);
}

test.describe("Host → Modules", () => {
  test("a running, a failed, an unavailable and a disabled module", async ({ page }) => {
    await serveModules(page);
    await page.setViewportSize({ width: 1280, height: 1400 });
    await page.goto(ModulesAddress);
    await settled(page);
    await expect(page.locator("[data-module]")).toHaveCount(4);
    await expect(page.locator("main")).toHaveScreenshot("modules-settings.png");
    await expectNoAccessibilityViolations(page);
  });

  test("empty", async ({ page }) => {
    await serveModules(page, { modules: [] });
    await page.goto(ModulesAddress);
    await settled(page);
    await expect(page.getByText("This host's agent offers no modules.")).toBeVisible();
    await expectNoAccessibilityViolations(page);
  });

  test("with one card changed", async ({ page }) => {
    await serveModules(page);
    await page.goto(ModulesAddress);
    await settled(page);
    await page.locator('[data-module="backup"]').getByLabel("Repository", { exact: true }).fill("");
    await expect(page.getByRole("region", { name: "Unsaved changes" })).toBeVisible();
    await expect(page.locator('[data-module="diagnostics"]').getByLabel("Note")).toBeDisabled();
    await expectNoAccessibilityViolations(page);
  });

  test("with a schema that can't be a form", async ({ page }) => {
    const modulesWithNestedSettings = structuredClone(ModulesInFourStates);
    for (const module of modulesWithNestedSettings) {
      if (module.id === "backup")
        module.configSchema = { type: "object", properties: { targets: { type: "array" } } };
    }
    await serveModules(page, { modules: modulesWithNestedSettings });
    await page.goto(ModulesAddress);
    await settled(page);
    await expect(page.getByText("Elohim can't show these settings as a form.")).toBeVisible();
    await expectNoAccessibilityViolations(page);
  });

  test("on a host that isn't up", async ({ page }) => {
    const staleModules = structuredClone(ModulesInFourStates);
    for (const module of staleModules) module.stale = true;
    await serveModules(page, {
      modules: staleModules,
      machine: {
        ...fixtureMachines.server,
        ...notUp("down", {
          code: "down",
          severity: "down",
          reason: "The agent doesn't answer the hub.",
        }),
      },
    });
    await page.goto(ModulesAddress);
    await settled(page);
    await expect(page.getByText("Last reported: running")).toBeVisible();
    await expectNoAccessibilityViolations(page);
  });
});
