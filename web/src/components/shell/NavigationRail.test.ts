import { mount } from "@vue/test-utils";
import { describe, expect, it } from "vitest";
import { createMemoryHistory } from "vue-router";

import { createAppRouter } from "../../router";
import NavigationRail, { type NavigationItem } from "./NavigationRail.vue";

const Items: NavigationItem[] = [
  { label: "Overview", to: "/", icon: "overview" },
  { label: "Hosts", to: "/hosts", icon: "hosts", badge: { count: 3, severity: "critical" } },
];

function mountRail() {
  return mount(NavigationRail, {
    props: { items: Items },
    global: { plugins: [createAppRouter(createMemoryHistory())] },
  });
}

// AC-1: expandable labels, tooltips, badges.
describe("NavigationRail", () => {
  it("keeps labels available to screen readers but not shown while collapsed", () => {
    const rail = mountRail();
    const label = rail.get("a").get("span.sr-only");

    expect(label.text()).toBe("Overview");
    expect(rail.get("button").attributes("aria-expanded")).toBe("false");
  });

  it("shows the labels when expanded, and collapses again", async () => {
    const rail = mountRail();
    await rail.get("button").trigger("click");

    expect(rail.get("button").attributes("aria-expanded")).toBe("true");
    expect(rail.get("a").find("span.sr-only").exists()).toBe(false);
    expect(rail.get("button").text()).toBe("Collapse navigation");

    await rail.get("button").trigger("click");
    expect(rail.get("button").text()).toBe("Expand navigation");
  });

  it("shows a badge with its count, and speaks its severity", () => {
    const rail = mountRail();
    const hostsLink = rail.findAll("a")[1];

    expect(hostsLink?.text()).toContain("3 critical");
    expect(hostsLink?.find("span.bg-critical").exists()).toBe(true);
  });

  it("shows no badge on an item without one", () => {
    const rail = mountRail();

    expect(rail.findAll("a")[0]?.find("span.bg-critical").exists()).toBe(false);
  });
});
