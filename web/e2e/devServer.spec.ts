import { type BrowserType, expect, test } from "@playwright/test";
import { createServer, type ViteDevServer } from "vite";

import { LocalHubUrl } from "../vite.config";
import { Maple, withOwnHubAt } from "./support";

/** Signs in at the dev server in a browser of its own, and leaves it reloaded, on Hosts. */
async function signInAndReload(browserType: BrowserType, devServerUrl: string): Promise<void> {
  const browser = await browserType.launch();
  try {
    const page = await browser.newPage();
    const liveMessages: string[] = [];
    page.on("websocket", (socket) => {
      // Not the dev server's own, for hot reload.
      if (socket.url().endsWith("/api/v1/live"))
        socket.on("framereceived", ({ payload }) => liveMessages.push(String(payload)));
    });

    await page.goto(new URL("/hosts", devServerUrl).href);
    await page.getByLabel("Username").fill(Maple.username);
    await page.getByLabel("Password").fill(Maple.password);
    await page.getByRole("button", { name: "Sign in" }).click();
    // Listed over the API, and followed on the live channel.
    await expect(page.getByText("No hosts yet")).toBeVisible();
    await expect.poll(() => liveMessages.join("\n")).toContain('"type":"subscribed"');

    // The browser has kept the session's cookie, which is Secure, from http://localhost.
    await page.reload();
    await expect(page.getByText("No hosts yet")).toBeVisible();
  } finally {
    await browser.close();
  }
}

// m2/hub-tls AC-11: npm run dev works against the hub at its default address,
// over HTTPS with the certificate that the hub made itself. And
// m2/accounts-and-sessions, "The dev server": with a session, in both browsers.
test("the dev server passes signing in, API calls and the live channel on to the local hub", async ({
  playwright,
  browserName,
  request,
}) => {
  // The address is fixed, so only one test can have it.
  test.skip(browserName !== "chromium", "this is one test for both browsers");
  // Vite prepares the dependencies before a page's first load.
  test.setTimeout(120_000);
  let devServer: ViteDevServer | undefined;
  try {
    await withOwnHubAt(new URL(LocalHubUrl).host, request, async () => {
      devServer = await createServer({ configFile: "vite.config.ts", server: { port: 0 } });
      await devServer.listen();
      const devServerUrl = devServer.resolvedUrls?.local[0] ?? "";
      expect(new URL(devServerUrl).hostname).toBe("localhost");
      await signInAndReload(playwright.chromium, devServerUrl);
      await signInAndReload(playwright.firefox, devServerUrl);
    });
  } finally {
    await devServer?.close();
  }
});
