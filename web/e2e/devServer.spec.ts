import { expect, test } from "@playwright/test";
import { createServer } from "vite";

import { LocalHubUrl } from "../vite.config";
import { withOwnHubAt } from "./support";

// m2/hub-tls AC-11: npm run dev works against the hub at its default address,
// over HTTPS with the certificate that the hub made itself.
test("the dev server passes API calls and the live channel on to the local hub", async ({
  page,
  browserName,
}) => {
  // The address is fixed, so only one test can have it.
  test.skip(browserName !== "chromium", "this is about the dev server, not the browser");
  // Vite prepares the dependencies before the page's first load.
  test.setTimeout(60_000);
  await withOwnHubAt(new URL(LocalHubUrl).host, async () => {
    const devServer = await createServer({
      configFile: "vite.config.ts",
      server: { host: "127.0.0.1", port: 0 },
    });
    try {
      await devServer.listen();
      const devServerUrl = devServer.resolvedUrls?.local[0] ?? "";
      const liveMessages: string[] = [];
      page.on("websocket", (socket) => {
        // Not the dev server's own, for hot reload.
        if (socket.url().endsWith("/api/v1/live"))
          socket.on("framereceived", ({ payload }) => liveMessages.push(String(payload)));
      });

      await page.goto(new URL("/hosts", devServerUrl).href);

      // Listed over the API, and followed on the live channel.
      await expect(page.getByText("No hosts yet")).toBeVisible({ timeout: 30_000 });
      await expect.poll(() => liveMessages.join("\n")).toContain('"type":"subscribed"');
    } finally {
      await devServer.close();
    }
  });
});
