import { mount } from "@vue/test-utils";
import { describe, expect, it } from "vitest";

import TextField from "./TextField.vue";

// AC-5: inline validation, next to the field.
describe("TextField", () => {
  it("labels its input and updates the model", async () => {
    const field = mount(TextField, {
      props: {
        label: "Name",
        modelValue: "a",
        "onUpdate:modelValue": (value: string) => field.setProps({ modelValue: value }),
      },
    });
    await field.get("input").setValue("b");

    expect(field.get("label").text()).toBe("Name");
    expect(field.get("label").attributes("for")).toBe(field.get("input").attributes("id"));
    expect(field.emitted("update:modelValue")?.[0]).toEqual(["b"]);
  });

  // Quality review W6: an empty error isn't a message; the hint still describes the field.
  it("ties the hint to the input when the error is empty", () => {
    const field = mount(TextField, {
      props: { label: "Port", modelValue: "", error: "", hint: "1 to 65535." },
    });
    const describedBy = field.get("input").attributes("aria-describedby");
    expect(describedBy).toBeDefined();
    expect(field.get(`#${CSS.escape(describedBy ?? "")}`).text()).toBe("1 to 65535.");
    expect(field.get("input").attributes("aria-invalid")).toBeUndefined();
  });

  it("shows the error beside the field and ties it to the input", () => {
    const field = mount(TextField, {
      props: { label: "Name", modelValue: "", error: "Name is required." },
    });
    const input = field.get("input");

    expect(input.attributes("aria-invalid")).toBe("true");
    // Down red: the border, and the message with a warning icon (style guide §2).
    expect(input.classes()).toContain("border-down");
    const message = field.get(`[id="${input.attributes("aria-describedby") ?? ""}"]`);
    expect(message.classes()).toContain("text-down");
    expect(message.find("svg").exists()).toBe(true);
    expect(field.get(`[id="${input.attributes("aria-describedby") ?? ""}"]`).text()).toBe(
      "Name is required.",
    );
  });

  it("is not invalid without an error, and shows its hint", () => {
    const field = mount(TextField, {
      props: { label: "Name", modelValue: "x", hint: "Shown in lists." },
    });

    expect(field.get("input").attributes("aria-invalid")).toBeUndefined();
    expect(field.text()).toContain("Shown in lists.");
  });
});
