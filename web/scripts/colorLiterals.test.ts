// @vitest-environment node
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, describe, expect, it } from "vitest";

import { findColorLiterals, findColorLiteralsInDirectory } from "./colorLiterals.ts";

function texts(text: string): string[] {
  const found = findColorLiterals("example.vue", text);
  const matched: string[] = [];
  for (const literal of found) matched.push(literal.text);
  return matched;
}

// AC-2: a color literal outside the token definitions fails task check.
describe("findColorLiterals", () => {
  it("finds hex colors of every length", () => {
    expect(texts("a { color: #fff; b: #ffff; c: #A1B2C3; d: #a1b2c3d4 }")).toEqual([
      "#fff",
      "#ffff",
      "#A1B2C3",
      "#a1b2c3d4",
    ]);
  });

  it("finds color functions", () => {
    expect(texts("x: rgb(0 0 0); y: oklch(1 0 0); z: color-mix(in srgb, a, b)")).toEqual([
      "rgb(",
      "oklch(",
      "color-mix(",
    ]);
  });

  it("finds Tailwind arbitrary values and default palette classes", () => {
    expect(texts('class="bg-[#123456] text-red-500 border-white"')).toEqual([
      "#123456",
      "text-red-500",
      "border-white",
    ]);
  });

  it("reports the line number", () => {
    expect(findColorLiterals("a.css", "ok\nbad: #fff")).toEqual([
      { file: "a.css", line: 2, text: "#fff" },
    ]);
  });

  it("finds named colors in declarations, attributes and arbitrary values", () => {
    expect(
      texts("a { color: red; background: url(x.png) Tomato no-repeat; border: 1px solid white }"),
    ).toEqual(["red", "Tomato", "white"]);
    expect(texts("<path fill=\"white\" stroke='Navy' />")).toEqual(["white", "Navy"]);
    expect(texts('class="bg-[red] text-[White] [color:teal]"')).toEqual(["red", "White", "teal"]);
  });

  it("finds named colors in quoted style values", () => {
    expect(texts('selection.attr("fill", "steelblue").style("stroke", "white")')).toEqual([
      "steelblue",
      "white",
    ]);
    expect(texts(`:style="{ color: 'red', 'background-color': 'Navy' }"`)).toEqual(["red", "Navy"]);
    expect(texts("a { background-image: linear-gradient(to right, red, white) }")).toEqual([
      "red",
      "white",
    ]);
    expect(
      texts(
        '.attr("fill", "var(--color-card)").attr("stroke", "currentColor").attr("width", "red-zone")',
      ),
    ).toEqual([]);
  });

  it("accepts the guide's palette names under data keys, and token names in quoted values", () => {
    expect(
      texts('{ chipColor: "teal", "host-color": "Lavender", identityColor: \'pink\' }'),
    ).toEqual([]);
    expect(texts('class="fill-identity-teal" :class="\'fill-dusty-mesa\'"')).toEqual([]);
    expect(texts('.attr("fill", "fill-identity-teal")')).toEqual([]);
  });

  // The browser draws these as the CSS color, not the token of the same name.
  it("finds palette names where the browser would draw them", () => {
    expect(texts('selection.attr("fill", "teal").style("stroke", "aqua")')).toEqual([
      "teal",
      "aqua",
    ]);
    expect(texts('.style("color", "pink").attr("chipColor", "violet")')).toEqual([
      "pink",
      "violet",
    ]);
    expect(texts(`:style="{ color: 'pink', backgroundColor: 'teal' }"`)).toEqual(["pink", "teal"]);
    expect(
      texts(
        `{ fill: "orchid", stroke: "magenta", "border-left-color": "Lavender", outline: "teal" }`,
      ),
    ).toEqual(["orchid", "magenta", "Lavender", "teal"]);
    expect(
      texts(`{ caretColor: "aqua", "stop-color": "violet", accent: { color: "pink" } }`),
    ).toEqual(["aqua", "violet", "pink"]);
  });

  it("finds colors in a quoted filter, but statusFilter is not a filter", () => {
    expect(texts('.style("filter", "drop-shadow(0 0 2px red)")')).toEqual(["red"]);
    expect(texts("{ filter: 'drop-shadow(0 0 2px teal)' }")).toEqual(["teal"]);
    expect(texts('{ statusFilter: "red", strokeWidth: "red" }')).toEqual([]);
    expect(texts('{ chipColor: "red" }')).toEqual(["red"]);
  });

  it("stays strict outside quoted values and for non-palette colors", () => {
    expect(texts('{ color: "red" }')).toEqual(["red"]);
    expect(texts('<path fill="teal" />')).toEqual(["teal"]);
    expect(texts("a { color: teal; background: Lavender }")).toEqual(["teal", "Lavender"]);
    expect(texts('class="bg-[teal]"')).toEqual(["teal"]);
    expect(texts('{ fill: "steelblue" }')).toEqual(["steelblue"]);
  });

  it("finds color functions in any case", () => {
    expect(texts("a { color: RGB(0 0 0); b: Hsl(0 0% 0%); c: OKLCH(1 0 0) }")).toEqual([
      "RGB(",
      "Hsl(",
      "OKLCH(",
    ]);
  });

  it("allows keywords that name no color", () => {
    expect(
      texts(
        "a { color: currentColor; background: transparent; fill: none; border: 1px solid var(--color-red) }",
      ),
    ).toEqual([]);
    expect(texts('<path fill="currentColor" stroke="none" />')).toEqual([]);
  });

  it("does not mistake hex-digit fragments and references for colors", () => {
    expect(
      texts('<a href="#face">x</a> <use href="#add" /> <g fill="url(#bad)"> <label for="cafe">'),
    ).toEqual([]);
    expect(texts('<path fill="#face" />')).toEqual(["#face"]);
  });

  it("leaves tokens, entities, selectors and anchors alone", () => {
    expect(texts('bg-card text-down &#123; #add-item #main <a href="#top">')).toEqual([]);
  });
});

describe("findColorLiteralsInDirectory", () => {
  const directories: string[] = [];

  afterEach(() => {
    for (const directory of directories) rmSync(directory, { recursive: true, force: true });
    directories.length = 0;
  });

  it("skips the token definitions and scans the rest", () => {
    const directory = mkdtempSync(join(tmpdir(), "colors-"));
    directories.push(directory);
    mkdirSync(join(directory, "nested"));
    writeFileSync(join(directory, "tokens.css"), "--color-a: #123456;");
    writeFileSync(join(directory, "nested", "Panel.vue"), "<p style='color: #abcdef'>");
    writeFileSync(join(directory, "notes.md"), "#abcdef");

    expect(findColorLiteralsInDirectory(directory)).toEqual([
      { file: join("nested", "Panel.vue"), line: 1, text: "#abcdef" },
    ]);
  });
});
