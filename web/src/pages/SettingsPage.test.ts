import { flushPromises, mount } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createMemoryHistory } from "vue-router";

const fetchMock = vi.fn<typeof fetch>();

// The API client binds to the global fetch when its module loads, so each
// test stubs fetch first and then imports a fresh copy of the app.
async function mountAboutSection() {
  const { default: App } = await import("../App.vue");
  const { createAppRouter } = await import("../router");
  const router = createAppRouter(createMemoryHistory());
  await router.push("/settings?section=about");
  const wrapper = mount(App, { global: { plugins: [router] } });
  await flushPromises();
  return wrapper;
}

function jsonResponse(status: number, body: unknown, contentType = "application/json") {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": contentType } });
}

describe("Settings page, About section", () => {
  beforeEach(() => {
    vi.resetModules();
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  // hub-skeleton AC-15, AC-9: the version comes from GET /api/v1/version via the generated client.
  it("shows the hub version from the API", async () => {
    fetchMock.mockResolvedValue(jsonResponse(200, { version: "v1.2.3" }));
    const wrapper = await mountAboutSection();

    expect(wrapper.text()).toContain("Hub version v1.2.3");
    expect(wrapper.find("[role=alert]").exists()).toBe(false);
    const request = fetchMock.mock.calls[0]?.[0];
    expect(request).toBeInstanceOf(Request);
    expect((request as Request).method).toBe("GET");
    expect(new URL((request as Request).url).pathname).toBe("/api/v1/version");
  });

  // hub-skeleton AC-15: a failed call shows a visible error state.
  it("shows an error when the API answers with a problem", async () => {
    fetchMock.mockResolvedValue(
      jsonResponse(
        500,
        { type: "about:blank", title: "Internal Server Error", status: 500 },
        "application/problem+json",
      ),
    );
    const wrapper = await mountAboutSection();

    expect(wrapper.get("[role=alert]").text()).toContain("Couldn't reach the hub");
    expect(wrapper.text()).not.toContain("Hub version");
  });

  // hub-skeleton AC-15: an unreachable hub shows the same error state.
  it("shows an error when the hub is unreachable", async () => {
    fetchMock.mockRejectedValue(new TypeError("Failed to fetch"));
    const wrapper = await mountAboutSection();

    expect(wrapper.get("[role=alert]").text()).toContain("Couldn't reach the hub");
  });
});
