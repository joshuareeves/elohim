import { mount } from "@vue/test-utils";
import { afterEach, describe, expect, it } from "vitest";

import { formFields } from "../../screens/formModel";
import FormFields from "./FormFields.vue";

afterEach(() => {
  document.body.innerHTML = "";
});

// m1/settings-screens, Decisions: "a boolean field shows its hint and its error like any other".
describe("a boolean field", () => {
  const fields = formFields({
    type: "object",
    properties: {
      exposed: { type: "boolean", title: "Exposed", description: "Only a label." },
    },
  });

  function mountFields(errors: Map<string, string>) {
    return mount(FormFields, {
      props: { fields, values: { exposed: false }, errors },
      attachTo: document.body,
    });
  }
  function describedBy(wrapper: ReturnType<typeof mountFields>) {
    const id = wrapper.get("input").attributes("aria-describedby") ?? "";
    return wrapper.get(`[id="${id}"]`).text();
  }

  it("shows its hint, and changes with a click", async () => {
    const wrapper = mountFields(new Map());
    expect(describedBy(wrapper)).toBe("Only a label.");
    expect(wrapper.get("input").attributes("aria-invalid")).toBeUndefined();
    await wrapper.get("input").setValue(true);
    expect(wrapper.emitted("update")).toEqual([[fields[0], true]]);
  });

  it("shows its error instead, where the focus can go", () => {
    const wrapper = mountFields(new Map([["exposed", "Must be true or false."]]));
    expect(describedBy(wrapper)).toBe("Must be true or false.");
    expect(wrapper.get("input").attributes("aria-invalid")).toBe("true");
    wrapper.vm.focusFirstError();
    expect(document.activeElement).toBe(wrapper.get("input").element);
  });
});
