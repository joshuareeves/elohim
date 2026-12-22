import type { ClientRequest, IncomingMessage } from "node:http";

import { describe, expect, it, vi } from "vitest";

import config, { forwardOwnOrigin, LocalHubUrl } from "../vite.config";

// AC-16: in development, Vite proxies API calls to the local hub. AC-19: as
// the hub's own Host, which a loopback hub requires. m2/hub-tls AC-11: over
// HTTPS, without checking the certificate, which is why the address has to be a
// loopback one (e2e/devServer.spec.ts runs it against a hub).
describe("Vite dev server", () => {
  it("proxies /api to the local hub, as its own Host", () => {
    expect(LocalHubUrl).toBe("https://127.0.0.1:8443");
    expect(config.server?.proxy?.["/api"]).toEqual({
      target: LocalHubUrl,
      changeOrigin: true,
      secure: false,
    });
  });

  // ui-shell AC-13: npm run dev works with the live channel.
  it("proxies the live channel's WebSocket to the local hub, ahead of the rest of /api", () => {
    const proxy = config.server?.proxy ?? {};
    expect(Object.keys(proxy)).toEqual(["/api/v1/live", "/api"]);
    expect(proxy["/api/v1/live"]).toMatchObject({
      target: LocalHubUrl,
      changeOrigin: true,
      secure: false,
      ws: true,
    });
  });
});

function handshake(headers: IncomingMessage["headers"]) {
  const setHeader = vi.fn();
  forwardOwnOrigin(
    { setHeader } as unknown as ClientRequest,
    { headers } as unknown as IncomingMessage,
  );
  return setHeader;
}

// ui-shell AC-13: the hub's own-origin check passes for the dev server's own
// pages only.
describe("forwardOwnOrigin", () => {
  it("gives a handshake from the dev server's own page the hub's origin", () => {
    for (const host of ["localhost:5173", "LocalHost:5173", "127.0.0.1:5173", "[::1]:5173"]) {
      expect(handshake({ origin: `http://${host}`, host })).toHaveBeenCalledWith(
        "Origin",
        LocalHubUrl,
      );
    }
  });

  it("leaves another site's Origin for the hub to refuse", () => {
    for (const headers of [
      { origin: "http://evil.example", host: "localhost:5173" },
      { origin: "http://localhost:5174", host: "localhost:5173" },
      { origin: "null", host: "localhost:5173" },
      { host: "localhost:5173" },
      { origin: "file://localhost:5173", host: "localhost:5173" },
      // DNS rebinding: a site whose name now resolves to this machine.
      { origin: "http://evil.example:5173", host: "evil.example:5173" },
      { origin: "http://localhost.evil.example:5173", host: "localhost.evil.example:5173" },
      { origin: "http://192.168.1.20:5173", host: "192.168.1.20:5173" },
    ])
      expect(handshake(headers)).not.toHaveBeenCalled();
  });
});
