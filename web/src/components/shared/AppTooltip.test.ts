import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it } from "vitest";

import AppTooltip from "./AppTooltip.vue";

// m1/host-screens, "Hosts (f1)": a cut text has the whole of it as a tooltip.
describe("a tooltip for cut text", () => {
  let wrapper: VueWrapper | undefined;

  afterEach(() => {
    wrapper?.unmount();
    document.body.innerHTML = "";
  });

  /** The tooltip's text after a focus, on a link whose text takes `textWidth` of 100 pixels. */
  async function shownFor(textWidth: number): Promise<string | undefined> {
    wrapper = mount(AppTooltip, {
      attachTo: document.body,
      props: { text: "the whole name", onlyWhenCut: true },
      slots: { default: "<a href='#x'>the whole name</a>" },
    });
    const link = wrapper.get("a").element;
    // jsdom lays nothing out.
    Object.defineProperty(link, "clientWidth", { value: 100 });
    Object.defineProperty(link, "scrollWidth", { value: textWidth });
    link.focus();
    await flushPromises();
    return document.body.querySelector("[role=tooltip]")?.textContent;
  }

  it("shows where the text is cut", async () => {
    expect(await shownFor(101)).toBe("the whole name");
  });

  it("stays away where the text fits", async () => {
    expect(await shownFor(100)).toBeUndefined();
  });

  // m1/settings-screens, found in task f's security review: a module's text, as
  // a name in its summary strip, can't draw outside the tooltip.
  it("keeps what it shows within itself", async () => {
    await shownFor(101);
    const content = document.body.querySelector("[role=tooltip]")?.parentElement;
    expect(content?.classList).toContain("overflow-hidden");
    expect(content?.classList).toContain("wrap-anywhere");
  });
});
