import { resolve } from "node:path";

import { defineConfig, devices } from "@playwright/test";

// task e2e runs the tests in a network of their own, where the port is always
// free. Playwright run by hand shares the machine's.
const hubAddress = "127.0.0.1:18475";
const hubOrigin = `http://${hubAddress}`;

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
      ELOHIM_LISTEN: hubAddress,
      ELOHIM_DEMO: "1",
    },
    url: `${hubOrigin}/api/v1/version`,
    reuseExistingServer: false,
    timeout: 30_000,
  },
});
