import { resolve } from "node:path";

import { defineConfig, devices } from "@playwright/test";

// task e2e picks a free port per run, so two runs (parallel worktrees) don't
// collide; the fallback is for running Playwright by hand.
const hubPort = process.env.ELOHIM_E2E_PORT ?? "18475";
const hubOrigin = `http://127.0.0.1:${hubPort}`;

// End-to-end tests run against the real hub binary (built by task e2e into
// .e2e/), which serves the built UI under its production CSP. WebKit joins
// with the phone pass (docs/specs/m1/ui-shell.md).
export default defineConfig({
  testDir: "e2e",
  fullyParallel: true,
  forbidOnly: true,
  reporter: [["list"]],
  // One zone and locale everywhere, so times and numbers in screenshots don't
  // depend on the machine.
  use: { baseURL: hubOrigin, trace: "retain-on-failure", timezoneId: "UTC", locale: "en-US" },
  projects: [
    { name: "chromium", use: { ...devices["Desktop Chrome"] } },
    { name: "firefox", use: { ...devices["Desktop Firefox"] } },
  ],
  webServer: {
    command: ".e2e/elohim-hub",
    // The data directory sits under .e2e/, which task e2e clears before each run.
    // ELOHIM_DEMO runs the demo's fake live source, which the live tests use.
    env: {
      ELOHIM_DATA_DIR: resolve(".e2e/data"),
      ELOHIM_LISTEN: `127.0.0.1:${hubPort}`,
      ELOHIM_DEMO: "1",
    },
    url: `${hubOrigin}/api/v1/version`,
    reuseExistingServer: false,
    timeout: 30_000,
  },
});
