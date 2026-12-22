import { mount } from "@vue/test-utils";
import { describe, expect, it } from "vitest";

import ListField from "./ListField.vue";

// m2/accounts-and-sessions AC-18: a list, with an entry on each line.
describe("ListField", () => {
  function mountField(
    modelValue: string,
    error?: string,
    defaultEntries = ["one.example.com", "two.example.com"],
  ) {
    const field = mount(ListField, {
      props: {
        label: "Servers",
        hint: "One per line.",
        error,
        defaultEntries,
        modelValue,
        "onUpdate:modelValue": (value: string) => field.setProps({ modelValue: value }),
      },
    });
    return field;
  }
  const describedBy = (field: ReturnType<typeof mountField>, control: string) =>
    field.get(`[id="${field.get(control).attributes("aria-describedby") ?? ""}"]`).text();

  it("is a labelled field of several lines with its hint", () => {
    const field = mountField("three.example.com");
    expect(field.get("label").attributes("for")).toBe(field.get("textarea").attributes("id"));
    expect(field.get("textarea").element.value).toBe("three.example.com");
    expect(describedBy(field, "textarea")).toBe("One per line.");
    expect(field.get("textarea").attributes("aria-invalid")).toBeUndefined();
  });

  it("shows its error in Down red instead", () => {
    const field = mountField("three.example.com/", "Entry 1 isn't a server.");
    expect(describedBy(field, "textarea")).toBe("Entry 1 isn't a server.");
    expect(field.get("textarea").attributes("aria-invalid")).toBe("true");
    expect(field.get("textarea").classes()).toContain("border-down");
  });

  it("fills in the default with its button, which is disabled while the field shows it", async () => {
    const field = mountField("");
    const button = field.get("button");
    expect(button.text()).toBe("Use the default");
    expect(button.attributes("aria-disabled")).toBeUndefined();
    await button.trigger("click");
    expect(field.get("textarea").element.value).toBe("one.example.com\ntwo.example.com");
    expect(button.attributes("aria-disabled")).toBe("true");
    expect(describedBy(field, "button")).toBe("The field shows the default.");
    await field.get("textarea").setValue(" one.example.com\n\ntwo.example.com\n");
    expect(button.attributes("aria-disabled")).toBe("true");
    await field.get("textarea").setValue("one.example.com");
    expect(button.attributes("aria-disabled")).toBeUndefined();
  });

  it("tidies a default that was declared with spaces or line breaks", async () => {
    const untidyEntries = ["\u00a0one.example.com ", "two.example.com\n\n three.example.com"];
    const field = mountField("", undefined, untidyEntries);
    await field.get("button").trigger("click");
    expect(field.get("textarea").element.value).toBe(
      "one.example.com\ntwo.example.com\nthree.example.com",
    );
    expect(field.get("button").attributes("aria-disabled")).toBe("true");
  });
});
