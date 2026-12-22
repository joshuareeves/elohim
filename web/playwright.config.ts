import { resolve } from "node:path";

import { defineConfig, devices } from "@playwright/test";

import { SharedSessionPath } from "./e2e/support";

// task e2e runs the tests in a network of their own, where the port is always
// free. Playwright run by hand shares the machine's.
const hubAddress = "127.0.0.1:18475";
const hubOrigin = `https://${hubAddress}`;

// End-to-end tests run against the real hub binary (built by task e2e into
// .e2e/), which serves the built UI under its production CSP. WebKit joins
// with the phone pass (docs/specs/m1/ui-shell.md).
export default defineConfig({
  testDir: "e2e",
  fullyParallel: true,
  forbidOnly: true,
  reporter: [["list"]],
  // The hubs make their own certificates, which nothing trusts: every hub of
  // the tests is on loopback, and task e2e gives the run no other network.
  // One zone and locale everywhere, so times and numbers in screenshots don't
  // depend on the machine.
  use: {
    baseURL: hubOrigin,
    ignoreHTTPSErrors: true,
    trace: "retain-on-failure",
    timezoneId: "UTC",
    locale: "en-US",
  },
  // Every test begins signed in to the shared hub, with the one session that the
  // project "sharedHub" gets by setting that hub up.
  projects: [
    { name: "sharedHub", testMatch: "sharedHub.setup.ts" },
    {
      name: "chromium",
      use: { ...devices["Desktop Chrome"], storageState: SharedSessionPath },
      dependencies: ["sharedHub"],
    },
    {
      name: "firefox",
      use: {
        ...devices["Desktop Firefox"],
        storageState: SharedSessionPath,
        // Firefox keeps the connections of a finished test open for minutes, and
        // the hub closes new ones once 64 of one address are open, which all
        // tests share. So this ends each after a second without a request.
        launchOptions: { firefoxUserPrefs: { "network.http.http2.timeout": 1 } },
      },
      dependencies: ["sharedHub"],
    },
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
    url: `${hubOrigin}/api/v1/setup`,
    // Only the log has the setup token. Playwright keeps the group as the
    // environment variable of its name in capitals, for sharedHub.setup.ts.
    wait: { stdout: /"setup_token":"(?<elohim_shared_setup_token>[0-9a-f]+)"/ },
    ignoreHTTPSErrors: true,
    reuseExistingServer: false,
    timeout: 30_000,
  },
});
