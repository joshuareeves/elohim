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

  // m1/host-screens: the enrollment banner is grey while nothing is wrong.
  it("is grey and without a warning sign for what isn't a problem", () => {
    const banner = mount(PageBanner, {
      props: { severity: "informational", message: "Waiting.", detail: "Nothing to do." },
    });

    expect(banner.attributes("role")).toBe("status");
    expect(banner.classes()).toContain("bg-card");
    expect(banner.find("svg").exists()).toBe(false);
    expect(banner.text()).toContain("Nothing to do.");
  });

  it("gives the reason why its fix doesn't apply now", async () => {
    const banner = mount(PageBanner, {
      props: {
        severity: "warning",
        message: "The update failed.",
        actionLabel: "Retry",
        actionDisabledReason: "The host isn't up.",
      },
    });

    await banner.get("button").trigger("click");
    expect(banner.emitted("action")).toBeUndefined();
    expect(banner.text()).toContain("The host isn't up.");
  });
});
