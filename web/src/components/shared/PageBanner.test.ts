import { mount } from "@vue/test-utils";
import { describe, expect, it } from "vitest";

import PageBanner from "./PageBanner.vue";

// AC-5: banners with their fix action.
describe("PageBanner", () => {
  it("says the problem in words and offers the fix", async () => {
    const banner = mount(PageBanner, {
      props: { severity: "down", message: "The host is unreachable.", actionLabel: "Retry now" },
    });

    expect(banner.attributes("role")).toBe("alert");
    expect(banner.classes()).toContain("bg-down-tint");
    expect(banner.text()).toContain("The host is unreachable.");
    await banner.get("button").trigger("click");
    expect(banner.emitted("action")).toHaveLength(1);
  });

  it("has no button without a fix action, and a less urgent role for warnings", () => {
    const banner = mount(PageBanner, {
      props: { severity: "warning", message: "Disk is filling." },
    });

    expect(banner.find("button").exists()).toBe(false);
    expect(banner.attributes("role")).toBe("status");
    expect(banner.classes()).toContain("bg-warning-tint");
  });
});
