import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it } from "vitest";

import { liveChannelKey } from "../../live/liveChannel";
import { testLiveChannel } from "../../testing/screenTesting";
import LiveIndicator from "./LiveIndicator.vue";

let wrapper: VueWrapper | undefined;

afterEach(() => {
  wrapper?.unmount();
  wrapper = undefined;
});

// AC-13: when the socket drops, a quiet indicator says so.
describe("LiveIndicator", () => {
  it("says live updates have paused while the channel reconnects, and goes once it's back", async () => {
    const live = testLiveChannel();
    const stopFollowing = live.follow({ kind: "machineState", machineId: "nas" }, () => undefined);
    wrapper = mount(LiveIndicator, { global: { provide: { [liveChannelKey as symbol]: live } } });
    const region = wrapper.get('[role="status"]');
    expect(region.text()).toBe("");

    live.setState("reconnecting");
    await flushPromises();
    expect(region.text()).toBe("Live updates paused. Reconnecting…");
    // Quiet: neutral text with Warning's icon, not a tinted banner.
    expect(region.get("p").classes()).toEqual(expect.arrayContaining(["text-text-2", "bg-card"]));
    expect(region.get("svg").classes()).toContain("text-warning");

    live.setState("live");
    await flushPromises();
    expect(region.text()).toBe("");

    // With nothing live on screen, a drop doesn't matter.
    stopFollowing();
    live.setState("reconnecting");
    await flushPromises();
    expect(region.text()).toBe("");
  });
});
