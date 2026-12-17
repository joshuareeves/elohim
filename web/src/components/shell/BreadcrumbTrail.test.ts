import { mount } from "@vue/test-utils";
import { describe, expect, it } from "vitest";
import { createMemoryHistory } from "vue-router";

import { createAppRouter } from "../../router";
import BreadcrumbTrail from "./BreadcrumbTrail.vue";

// AC-1: breadcrumbs on object pages (section / list / object).
describe("BreadcrumbTrail", () => {
  it("links every breadcrumb but the last, which is the current page", () => {
    const trail = mount(BreadcrumbTrail, {
      props: {
        breadcrumbs: [
          { label: "Hosts", to: "/hosts" },
          { label: "Examples", to: "/fixtures/list" },
          { label: "example-01" },
        ],
      },
      global: { plugins: [createAppRouter(createMemoryHistory())] },
    });

    const links = trail.findAll("a");
    expect(links.map((link) => link.text())).toEqual(["Hosts", "Examples"]);
    expect(trail.get("[aria-current=page]").text()).toBe("example-01");
    expect(trail.get("nav").attributes("aria-label")).toBe("Breadcrumb");
  });

  it("marks only the last breadcrumb as current, even when an earlier one has no link", () => {
    const trail = mount(BreadcrumbTrail, {
      props: {
        breadcrumbs: [
          { label: "Fixtures" },
          { label: "List", to: "/fixtures/list" },
          { label: "example-01" },
        ],
      },
      global: { plugins: [createAppRouter(createMemoryHistory())] },
    });

    expect(trail.findAll("[aria-current=page]")).toHaveLength(1);
    expect(trail.get("[aria-current=page]").text()).toBe("example-01");
  });
});
