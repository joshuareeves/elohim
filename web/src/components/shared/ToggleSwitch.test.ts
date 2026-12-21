import { mount } from "@vue/test-utils";
import { afterEach, describe, expect, it } from "vitest";

import ToggleSwitch from "./ToggleSwitch.vue";

// m1/settings-screens, Decisions: "a switch acts at once, a checkbox waits for Save".

afterEach(() => {
  document.body.innerHTML = "";
});

function mountSwitch(properties: Partial<InstanceType<typeof ToggleSwitch>["$props"]> = {}) {
  return mount(ToggleSwitch, {
    props: { isOn: false, label: "Example", ...properties },
    attachTo: document.body,
  });
}

describe("ToggleSwitch", () => {
  it("is a switch named by its label, which works it too", async () => {
    const wrapper = mountSwitch({ hint: "What it means." });
    const button = wrapper.get("[role=switch]");
    expect(wrapper.get("label").attributes("for")).toBe(button.attributes("id"));
    expect(button.attributes("aria-checked")).toBe("false");
    const hintId = button.attributes("aria-describedby") ?? "";
    expect(wrapper.get(`[id="${hintId}"]`).text()).toBe("What it means.");
    wrapper.get<HTMLElement>("label").element.click();
    await wrapper.vm.$nextTick();
    expect(wrapper.emitted("switch")).toEqual([[true]]);
  });

  it("asks for the other position and waits for its caller to move it", async () => {
    const wrapper = mountSwitch({ isOn: true });
    await wrapper.get("[role=switch]").trigger("click");
    expect(wrapper.emitted("switch")).toEqual([[false]]);
    expect(wrapper.get("[role=switch]").attributes("aria-checked")).toBe("true");
    await wrapper.setProps({ isOn: false });
    expect(wrapper.get("[role=switch]").attributes("aria-checked")).toBe("false");
  });

  it("does nothing while it's disabled, keeps the focus and gives the reason", async () => {
    const wrapper = mountSwitch({ hint: "What it means." });
    const button = wrapper.get<HTMLElement>("[role=switch]");
    button.element.focus();
    await wrapper.setProps({ disabledReason: "Asking the hub…" });
    await button.trigger("click");
    await button.trigger("keydown", { key: "Enter" });
    expect(wrapper.emitted("switch")).toBeUndefined();
    expect(button.attributes("aria-disabled")).toBe("true");
    expect(document.activeElement).toBe(button.element);
    const descriptions: string[] = [];
    for (const id of (button.attributes("aria-describedby") ?? "").split(" "))
      descriptions.push(wrapper.get(`[id="${id}"]`).text());
    expect(descriptions).toEqual(["What it means.", "Asking the hub…"]);
  });

  it("says a failure beside it, in a region that's there before it", async () => {
    const wrapper = mountSwitch();
    const region = wrapper.get("[role=status]");
    expect(region.text()).toBe("");
    await wrapper.setProps({ failure: "Couldn't turn it on." });
    expect(region.text()).toBe("Couldn't turn it on.");
  });
});
