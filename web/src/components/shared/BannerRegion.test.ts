import { mount } from "@vue/test-utils";
import { describe, expect, it } from "vitest";
import { defineComponent, h, ref } from "vue";

import BannerRegion from "./BannerRegion.vue";
import PageBanner from "./PageBanner.vue";

// Spec m1/host-screens task h ("Known gap"): a banner's live region is there
// before the banner, so a screen reader says the banner when it comes.

const message = ref<string>();
const Banners = defineComponent({
  props: { isAssertive: Boolean },
  setup(properties) {
    return () =>
      h(BannerRegion, { isAssertive: properties.isAssertive }, () =>
        message.value === undefined
          ? []
          : [h(PageBanner, { severity: "warning", message: message.value })],
      );
  },
});

describe("BannerRegion", () => {
  it("is there, empty and out of the layout, before its banner, which then comes into it", async () => {
    message.value = undefined;
    const wrapper = mount(Banners);
    const region = wrapper.get("[role=status]");
    expect(region.text()).toBe("");
    expect(region.classes()).toContain("empty:sr-only");

    message.value = "Disk is filling.";
    await wrapper.vm.$nextTick();
    expect(wrapper.get("[role=status]").element).toBe(region.element);
    expect(region.text()).toBe("Disk is filling.");
  });

  it("interrupts for what is down", () => {
    message.value = "Down.";
    expect(
      mount(Banners, { props: { isAssertive: true } })
        .find("[role=alert]")
        .exists(),
    ).toBe(true);
  });
});
