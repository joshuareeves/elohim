import { mount } from "@vue/test-utils";
import { describe, expect, it } from "vitest";

import ChoiceField, { type Choice } from "./ChoiceField.vue";
import { IdentityTextClass } from "./identity";

const Choices: Choice[] = [
  { value: "aqua", label: "Aqua", swatch: "aqua" },
  { value: "mint", label: "Mint", swatch: "mint" },
];

function mountField(properties: { error?: string; hint?: string } = {}) {
  return mount(ChoiceField, {
    props: { label: "Chip color", modelValue: "mint", choices: Choices, ...properties },
  });
}

// m1/host-screens AC-11: chips named by their color, usable without seeing them.
describe("ChoiceField", () => {
  it("is a named group of radio buttons, each with its swatch and the name of its color", () => {
    const field = mountField({ hint: "Marks the host." });
    const group = field.get("[role=radiogroup]");
    const textOf = (attribute: string) =>
      field.get(`[id="${group.attributes(attribute) ?? ""}"]`).text();
    expect(textOf("aria-labelledby")).toBe("Chip color");
    expect(textOf("aria-describedby")).toBe("Marks the host.");

    const names: string[] = [];
    for (const label of group.findAll("label")) names.push(label.text().replace(/^■\s*/, ""));
    expect(names).toEqual(["Aqua", "Mint"]);
    const swatch = group.get("label [aria-hidden]");
    expect(swatch.text()).toBe("■");
    expect(swatch.classes()).toContain(IdentityTextClass.aqua);
  });

  it("marks the chosen one by its radio button, and gives what's picked", async () => {
    const field = mountField();
    const [aqua, mint] = field.findAll<HTMLInputElement>("input[type=radio]");
    expect([aqua?.element.checked, mint?.element.checked]).toEqual([false, true]);
    expect(aqua?.attributes("name")).toBe(mint?.attributes("name"));
    await aqua?.setValue();
    expect(field.emitted("update:modelValue")).toEqual([["aqua"]]);
  });

  it("ties an error to the group", () => {
    const group = mountField({ error: "Pick another." }).get("[role=radiogroup]");
    expect(group.attributes("aria-invalid")).toBe("true");
  });
});
