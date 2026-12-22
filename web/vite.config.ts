import type { ClientRequest, IncomingMessage } from "node:http";

import tailwindcss from "@tailwindcss/vite";
import vue from "@vitejs/plugin-vue";
import { defineConfig } from "vitest/config";

/** The local hub's default address (docs/specs/m2/hub-tls.md). */
export const LocalHubUrl = "https://127.0.0.1:8443";

/** Host names that only reach this machine, as a Host header writes them. */
const loopbackNames = new Set(["localhost", "127.0.0.1", "[::1]"]);

/**
 * Lets the hub's own-origin check pass for a live channel handshake from one
 * of the dev server's own pages: their Origin is the dev server's, which the
 * hub (rightly) refuses, so it's replaced with the hub's. Only a page served
 * by the dev server itself, under a loopback name, gets this: its Origin must
 * name the Host the request came to, and that Host must be loopback. Origin
 * and Host are both chosen by the page, so without the loopback check a site
 * that rebinds its own name to this machine would pass; Vite's host check
 * doesn't cover proxied upgrades. Anything else keeps its Origin for the hub
 * to refuse.
 */
export function forwardOwnOrigin(proxyRequest: ClientRequest, request: IncomingMessage): void {
  const origin = URL.parse(request.headers.origin ?? "");
  const host = URL.parse(`http://${request.headers.host ?? ""}`);
  if (origin === null || host === null) return;
  const isOwnPage =
    (origin.protocol === "http:" || origin.protocol === "https:") &&
    origin.host === host.host &&
    loopbackNames.has(host.hostname);
  if (isOwnPage) proxyRequest.setHeader("Origin", LocalHubUrl);
}

export default defineConfig({
  plugins: [vue(), tailwindcss()],
  build: {
    // Inlined assets become data: URLs, which the hub's CSP (default-src
    // 'self') blocks. Always emit them as files instead.
    assetsInlineLimit: 0,
  },
  server: {
    // The dev server serves the UI with hot reload; API calls go to the hub.
    // changeOrigin sends the hub's own address as Host, which a loopback hub
    // requires (it refuses other Host headers to block DNS rebinding). The
    // live channel is a WebSocket, whose Origin the hub checks too; it's
    // listed first so it's matched before the rest of /api. secure: false
    // accepts the certificate that the hub made itself, which is fine only
    // because the hub's address is a loopback one.
    proxy: {
      "/api/v1/live": {
        target: LocalHubUrl,
        changeOrigin: true,
        secure: false,
        ws: true,
        configure(proxy) {
          proxy.on("proxyReqWs", forwardOwnOrigin);
        },
      },
      "/api": { target: LocalHubUrl, changeOrigin: true, secure: false },
    },
  },
  test: {
    environment: "jsdom",
    // e2e/ holds Playwright specs, which Playwright runs, not Vitest.
    include: ["src/**/*.test.ts", "scripts/**/*.test.ts"],
    // Times show in the browser's zone: one zone for every machine that runs the tests.
    env: { TZ: "UTC" },
  },
});
