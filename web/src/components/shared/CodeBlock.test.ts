import { flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";

import CodeBlock from "./CodeBlock.vue";

let wrapper: VueWrapper | undefined;

afterEach(() => {
  wrapper?.unmount();
  wrapper = undefined;
  vi.unstubAllGlobals();
});

function block(text: string) {
  wrapper = mount(CodeBlock, { props: { text, label: "bundle" } });
  return wrapper;
}

// Spec ruling R6 (AC 10, the code panel): copy exactly, but say when the text hides characters.
describe("CodeBlock", () => {
  it("shows plain text, tabs and newlines included, without a notice", () => {
    expect(block("line one\n\tline two").find("[data-hidden-characters]").exists()).toBe(false);
  });

  // A carriage return before a newline is a line ending, not a hidden character.
  it("takes CRLF line endings as line endings", () => {
    expect(block("line one\r\nline two\r\n").find("[data-hidden-characters]").exists()).toBe(false);
  });

  // Escapes, so this file shows every character it holds.
  it.each([
    ["a right-to-left override", "rm -rf \u202e/ etc"],
    ["a bidi isolate", "token: \u2066abc"],
    ["a zero-width space", "curl https://hub\u200b.example.test"],
    ["a byte-order mark", "\ufeffELOHIM-BUNDLE-1"],
    ["a carriage return", "safe\rrm -rf /"],
    ["an escape character", "\u001b[2Jhidden"],
    ["a C1 control", "text\u0085more"],
    // Security review W4: one per class the first check missed.
    ["an Arabic letter mark", "abc\u061Cdef"],
    ["a soft hyphen", "pass\u00ADword"],
    ["a Mongolian vowel separator", "abc\u180Edef"],
    ["a deprecated format character", "abc\u206Adef"],
    ["an interlinear annotation", "abc\uFFF9def"],
    ["a tag character", "abc\u{E0041}def"],
    ["a variation selector", "abc\uFE0Fdef"],
    ["a supplementary variation selector", "abc\u{E0100}def"],
    ["a Mongolian free variation selector", "abc\u180Bdef"],
    ["a Hangul choseong filler", "abc\u115Fdef"],
    ["a Hangul jungseong filler", "abc\u1160def"],
    ["a Hangul filler", "abc\u3164def"],
    ["a halfwidth Hangul filler", "abc\uFFA0def"],
    ["a line separator", "abc\u2028def"],
    ["a paragraph separator", "abc\u2029def"],
  ])("flags %s", (_name, text) => {
    expect(block(text).get("[data-hidden-characters]").text()).toContain(
      "This text holds a character that doesn't show, so what you copy differs from what you read.",
    );
  });

  it("counts the hidden characters", () => {
    expect(block("a\u200bb\u200bc").get("[data-hidden-characters]").text()).toContain(
      "This text holds 2 characters that don't show",
    );
  });

  it("copies the text exactly, hidden characters included", async () => {
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal("navigator", { clipboard: { writeText } });
    const text = "a\u200bb\u202ec";
    await block(text).get("button").trigger("click");
    await flushPromises();
    expect(writeText).toHaveBeenCalledWith(text);
  });
});
