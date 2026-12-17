import { DOMWrapper, flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it } from "vitest";

import DisclosureMenu from "./DisclosureMenu.vue";

const mounted: VueWrapper[] = [];

function mountMenu() {
  const wrapper = mount(DisclosureMenu, {
    props: { label: "View", icon: "view" },
    slots: { default: '<label><input type="checkbox" /> Wrap text</label>' },
    attachTo: document.body,
  });
  mounted.push(wrapper);
  return wrapper;
}

function panel(): Element | null {
  return document.body.querySelector("[role=dialog][aria-label=View]");
}

afterEach(() => {
  for (const wrapper of mounted) wrapper.unmount();
  mounted.length = 0;
  document.body.innerHTML = "";
});

// AC-4: the toolbar's Sort by and View menus are Reka popovers wrapped in one component.
describe("DisclosureMenu", () => {
  it("is closed until its button is pressed, and says so for assistive technology", async () => {
    const menu = mountMenu();
    const button = menu.get("button");

    expect(panel()).toBeNull();
    expect(button.attributes("aria-expanded")).toBe("false");
    await button.trigger("click");
    await flushPromises();
    expect(button.attributes("aria-expanded")).toBe("true");
    expect(panel()?.textContent).toContain("Wrap text");
  });

  it("holds ordinary form controls in a named panel", async () => {
    const menu = mountMenu();
    await menu.get("button").trigger("click");
    await flushPromises();

    expect(new DOMWrapper(panel() ?? document.body).find("input[type=checkbox]").exists()).toBe(
      true,
    );
    expect(menu.get("button").attributes("aria-controls")).toBe(panel()?.id);
  });

  // Returning focus to the button is checked in the browser (e2e/patterns.spec.ts); jsdom's focus model differs.
  it("closes on Escape", async () => {
    const menu = mountMenu();
    await menu.get("button").trigger("click");
    await flushPromises();
    document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await flushPromises();

    expect(panel()).toBeNull();
  });

  it("closes on a press outside", async () => {
    const menu = mountMenu();
    await menu.get("button").trigger("click");
    await flushPromises();
    // Reka starts listening for outside presses one tick after opening.
    await new Promise((resolve) => setTimeout(resolve, 0));
    document.body.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true }));
    await flushPromises();

    expect(panel()).toBeNull();
  });
});
