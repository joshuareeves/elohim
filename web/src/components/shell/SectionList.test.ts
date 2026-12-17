import { mount } from "@vue/test-utils";
import { describe, expect, it } from "vitest";
import { createMemoryHistory } from "vue-router";

import { createAppRouter } from "../../router";
import SectionList, { type Section } from "./SectionList.vue";

const Sections: Section[] = [
  { id: "overview", label: "Overview" },
  { id: "disks", label: "Disks", group: "Hardware", badge: { count: 2, severity: "warning" } },
  { id: "memory", label: "Memory", group: "Hardware" },
  { id: "logs", label: "Logs", group: "Activity", badge: { count: 5, severity: "plain" } },
];

function mountList(current: string) {
  return mount(SectionList, {
    props: { sections: Sections, current },
    global: { plugins: [createAppRouter(createMemoryHistory())] },
  });
}

// AC-1: a vertical section list, with groups and badges.
describe("SectionList", () => {
  it("lists every section as a link that sets the section in the URL", () => {
    const list = mountList("overview");
    const targets: (string | undefined)[] = [];
    for (const link of list.findAll("a")) targets.push(link.attributes("href"));

    expect(targets).toEqual([
      "/?section=overview",
      "/?section=disks",
      "/?section=memory",
      "/?section=logs",
    ]);
  });

  it("marks only the current section", () => {
    const list = mountList("memory");

    expect(list.findAll("a[aria-current=page]")).toHaveLength(1);
    expect(list.get("a[aria-current=page]").text()).toBe("Memory");
  });

  it("puts sections under their group's heading, in first-seen order", () => {
    const list = mountList("overview");
    const headings: string[] = [];
    for (const heading of list.findAll("h2")) headings.push(heading.text());

    expect(headings).toEqual(["Hardware", "Activity"]);
    expect(list.findAll("ul")[1]?.text()).toContain("Disks");
    expect(list.findAll("ul")[1]?.text()).toContain("Memory");
  });

  it("shows badges in the status colors, and grey for plain counts", () => {
    const list = mountList("overview");

    expect(list.get("span.bg-warning").text()).toContain("2");
    expect(list.get("span.bg-selected").text()).toContain("5");
  });
});
