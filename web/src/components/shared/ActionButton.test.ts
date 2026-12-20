import { mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it } from "vitest";

import ActionButton from "./ActionButton.vue";

const Mounted: VueWrapper[] = [];
const Forms: HTMLFormElement[] = [];

afterEach(() => {
  for (const wrapper of Mounted) wrapper.unmount();
  for (const form of Forms) form.remove();
  Mounted.length = 0;
  Forms.length = 0;
});

// AC-5: actions that don't apply are shown disabled, with the reason as a tooltip.
describe("ActionButton", () => {
  it("emits click when enabled", async () => {
    const button = mount(ActionButton, { slots: { default: "Restart" } });
    await button.get("button").trigger("click");

    expect(button.emitted("click")).toHaveLength(1);
    expect(button.get("button").attributes("aria-disabled")).toBeUndefined();
  });

  it("stays visible and focusable when disabled, gives the reason, and does nothing", async () => {
    const button = mount(ActionButton, {
      props: { disabledReason: "Another update is running." },
      slots: { default: "Update" },
    });
    const element = button.get("button");
    await element.trigger("click");

    expect(button.emitted("click")).toBeUndefined();
    expect(element.attributes("aria-disabled")).toBe("true");
    expect(element.attributes("disabled")).toBeUndefined();
    const describedBy = element.attributes("aria-describedby");
    expect(describedBy).toBeDefined();
    expect(button.get(`[id="${describedBy ?? ""}"]`).text()).toBe("Another update is running.");
  });

  // m1/host-screens: Update agent is disabled as soon as it has been confirmed.
  it("stays the same element, with the focus, as it becomes disabled and enabled", async () => {
    const button = mount(ActionButton, { slots: { default: "Update" }, attachTo: document.body });
    Mounted.push(button);
    const element = button.get("button").element;
    element.focus();
    for (const disabledReason of ["An update goes on.", undefined]) {
      await button.setProps({ disabledReason });
      expect(button.get("button").element).toBe(element);
      expect(document.activeElement).toBe(element);
    }
  });

  it("passes attributes to the button", () => {
    const button = mount(ActionButton, {
      attrs: { "data-testid": "go" },
      slots: { default: "Go" },
    });

    expect(button.get("button").attributes("data-testid")).toBe("go");
  });

  // The reason is the button's description, not part of its name.
  it("renders the reason beside the button, not inside it", () => {
    const button = mount(ActionButton, {
      props: { disabledReason: "Not yet." },
      slots: { default: "Go" },
    });

    expect(button.get("button").text()).toBe("Go");
    expect(button.get("span.sr-only").text()).toBe("Not yet.");
    expect(button.get("button").element.contains(button.get("span.sr-only").element)).toBe(false);
  });

  it("does not submit its form while disabled, and does when enabled", async () => {
    let submissions = 0;
    const form = document.createElement("form");
    form.addEventListener("submit", (event) => {
      event.preventDefault();
      submissions += 1;
    });
    document.body.append(form);
    Forms.push(form);
    const disabled = mount(ActionButton, {
      props: { type: "submit", disabledReason: "Fix the fields first." },
      slots: { default: "Save" },
      attachTo: form,
    });
    Mounted.push(disabled);
    await disabled.get("button").trigger("click");
    expect(submissions).toBe(0);

    const enabled = mount(ActionButton, {
      props: { type: "submit" },
      slots: { default: "Save" },
      attachTo: form,
    });
    Mounted.push(enabled);
    await enabled.get("button").trigger("click");
    expect(submissions).toBe(1);
  });
});
