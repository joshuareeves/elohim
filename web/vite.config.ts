import tailwindcss from "@tailwindcss/vite";
import vue from "@vitejs/plugin-vue";
import { defineConfig } from "vitest/config";

/** The local hub's default listen address (docs/specs/m1/hub-skeleton.md). */
export const localHubURL = "http://127.0.0.1:8080";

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
    // requires (it refuses other Host headers to block DNS rebinding).
    proxy: { "/api": { target: localHubURL, changeOrigin: true } },
  },
  test: {
    environment: "jsdom",
    // e2e/ holds Playwright specs, which Playwright runs, not Vitest.
    include: ["src/**/*.test.ts", "scripts/**/*.test.ts"],
    // Times show in the browser's zone: one zone for every machine that runs the tests.
    env: { TZ: "UTC" },
  },
});
