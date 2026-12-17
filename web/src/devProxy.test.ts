import { describe, expect, it } from "vitest";

import config, { localHubURL } from "../vite.config";

// AC-16: in development, Vite proxies API calls to the local hub. AC-19: as
// the hub's own Host, which a loopback hub requires.
describe("Vite dev server", () => {
  it("proxies /api to the local hub, as its own Host", () => {
    expect(localHubURL).toBe("http://127.0.0.1:8080");
    expect(config.server?.proxy?.["/api"]).toEqual({ target: localHubURL, changeOrigin: true });
  });
});
