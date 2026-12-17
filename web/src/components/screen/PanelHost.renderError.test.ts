import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";

import { galleryPanel } from "../../testing/gallery";
import { mountWithScreens, testSources } from "../../testing/screenTesting";
import PanelHost from "./PanelHost.vue";

// A stat panel with a bug: it throws while rendering.
vi.mock("../panels/StatPanel.vue", () => ({
  default: {
    render() {
      throw new Error("the stat panel broke");
    },
  },
}));

let wrapper: VueWrapper | undefined;

afterEach(() => {
  wrapper?.unmount();
  wrapper = undefined;
  vi.restoreAllMocks();
});

// Spec review S5: a panel that fails to render shows its error state; the page around it stays.
describe("a panel that fails to render", () => {
  it("shows its error state and logs the error", async () => {
    const logged = vi.spyOn(console, "error").mockReturnValue(undefined);
    // Vue also warns about the unhandled error in development.
    vi.spyOn(console, "warn").mockReturnValue(undefined);
    wrapper = await mountWithScreens(
      PanelHost,
      { screenId: "s", panel: galleryPanel("agent-version") },
      testSources({ fetchOperation: () => Promise.resolve({ version: "v1.2.3" }) }),
    );
    await flushPromises();
    const alert = wrapper.get('[role="alert"]');
    expect(alert.text()).toContain("Agent version");
    expect(alert.text()).toContain("Couldn't load. Something went wrong in this panel.");
    expect(alert.get("button").text()).toBe("Retry");
    expect(logged).toHaveBeenCalledWith(new Error("the stat panel broke"));
  });
});
