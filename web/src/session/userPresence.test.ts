import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { createHubClient } from "../api/client";
import { createUserPresence } from "./userPresence";

// m2/accounts-and-sessions, "Use of a session", "Opening the app counts as use" and
// "Elohim-User-Present".

/** A page as `createUserPresence` sees it, whose events the test makes up, real ones included. */
function fakePage(visibilityState: DocumentVisibilityState = "visible", type = "navigate") {
  const listeners = new Map<string, (event: { isTrusted: boolean }) => void>();
  const page = {
    document: { visibilityState },
    performance: { getEntriesByType: () => [{ type }] },
    addEventListener: (name: string, listener: (event: { isTrusted: boolean }) => void) =>
      listeners.set(name, listener),
  };
  return {
    presence: createUserPresence(page as unknown as Window),
    listenedTo: () => [...listeners.keys()].sort(),
    happen: (name: string, isTrusted = true) => listeners.get(name)?.({ isTrusted }),
  };
}

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
});

describe("the user's presence", () => {
  it("begins with opening a page that shows, but not with a reload or a tab in the background", () => {
    expect(fakePage("visible", "navigate").presence.isPresent()).toBe(true);
    expect(fakePage("visible", "back_forward").presence.isPresent()).toBe(true);
    expect(fakePage("visible", "reload").presence.isPresent()).toBe(false);
    expect(fakePage("hidden", "navigate").presence.isPresent()).toBe(false);
  });

  it("lasts a minute from the last key or pointer press, touch move or turn of the wheel", () => {
    const { presence, happen, listenedTo } = fakePage("hidden");
    expect(listenedTo()).toEqual(["keydown", "pointerdown", "touchmove", "wheel"]);
    for (const name of listenedTo()) {
      happen(name);
      vi.advanceTimersByTime(60_000);
      expect(presence.isPresent(), name).toBe(true);
      vi.advanceTimersByTime(1);
      expect(presence.isPresent(), name).toBe(false);
    }
  });

  it("isn't what a script does", () => {
    const { presence, happen } = fakePage("hidden");
    const listener = vi.fn();
    presence.onActivity(listener);
    happen("keydown", false);
    expect(presence.isPresent()).toBe(false);
    expect(listener).not.toHaveBeenCalled();
    happen("keydown");
    expect(listener).toHaveBeenCalledOnce();
  });

  it("is on every request while it lasts, and only then", async () => {
    const { presence, happen } = fakePage("hidden");
    const presenceHeaders: (string | null)[] = [];
    const client = createHubClient(presence, (request) => {
      presenceHeaders.push(request.headers.get("Elohim-User-Present"));
      return Promise.resolve(new Response("{}"));
    });
    await client.GET("/api/v1/session");
    happen("wheel");
    await client.GET("/api/v1/session");
    await client.POST("/api/v1/zones", { body: { name: "Lab", exposed: false } });
    vi.advanceTimersByTime(60_001);
    await client.GET("/api/v1/session");
    expect(presenceHeaders).toEqual([null, "true", "true", null]);
  });
});
