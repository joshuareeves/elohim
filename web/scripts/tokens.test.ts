// @vitest-environment node
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

const guide = readFileSync(
  fileURLToPath(new URL("../../docs/design/ui-style-guide.md", import.meta.url)),
  "utf8",
);
const tokenSource = readFileSync(
  fileURLToPath(new URL("../src/tokens.css", import.meta.url)),
  "utf8",
);

/** Every `--name: value;` of tokens.css (names keep any escaped dot as a plain dot). */
function readTokens(): Map<string, string> {
  const tokens = new Map<string, string>();
  for (const match of tokenSource.matchAll(/^\s*(--[\w\\.-]+):\s*([^;]+);/gm)) {
    const name = match[1];
    const value = match[2];
    if (name !== undefined && value !== undefined)
      tokens.set(name.replaceAll("\\", ""), value.trim());
  }
  return tokens;
}

const tokens = readTokens();

/** The guide's text between a heading line and the next heading of the same or higher level. */
function section(heading: string): string {
  const start = guide.indexOf(`\n${heading}\n`);
  if (start === -1) throw new Error(`guide has no "${heading}"`);
  const level = heading.match(/^#+/)?.[0].length ?? 1;
  const rest = guide.slice(start + heading.length + 2);
  const next = rest.search(new RegExp(`^#{1,${String(level)}} `, "m"));
  return next === -1 ? rest : rest.slice(0, next);
}

function token(name: string): string {
  const value = tokens.get(name);
  if (value === undefined) throw new Error(`tokens.css has no ${name}`);
  return value.toLowerCase();
}

function expectColorTokensFromRows(
  text: string,
  rowPattern: RegExp,
  tokenName: (rowName: string, column: number) => string,
) {
  let rowCount = 0;
  for (const row of text.matchAll(rowPattern)) {
    const rowName = row[1] ?? "";
    for (const [column, expectedColor] of row.slice(2).entries()) {
      expect(token(tokenName(rowName, column)), `${rowName} column ${String(column)}`).toBe(
        expectedColor,
      );
    }

    rowCount += 1;
  }
  return rowCount;
}

// AC-2: the style guide's tokens are the Tailwind theme. These tests read the
// guide itself, so a change to either side that isn't mirrored fails here.
describe("design tokens match the style guide", () => {
  it("neutrals", () => {
    const rowCount = expectColorTokensFromRows(
      section("### Neutrals"),
      /^\| `([a-z0-9-]+)` \| `(#[0-9a-f]{6})` \|/gim,
      (name) => `--color-${name}`,
    );
    expect(rowCount).toBe(12);
  });

  it("status solids, tints and borders", () => {
    const text = section("### Status palette");
    const rowCount = expectColorTokensFromRows(
      text,
      /^\| (Down|Critical|Warning) \| `(#[0-9a-f]{6})` \| `(#[0-9a-f]{6})` \| `(#[0-9a-f]{6})` \|/gim,
      (name, column) => `--color-${name.toLowerCase()}${["", "-tint", "-border"][column] ?? ""}`,
    );
    expect(rowCount).toBe(3);
    const healthy = text.match(/^\| Healthy \| `(#[0-9a-f]{6})`/im)?.[1];
    expect(token("--color-healthy")).toBe(healthy);
  });

  it("the exposed-zone purple", () => {
    const match = guide.match(
      /solid `(#[0-9a-f]{6})` as text, tint `(#[0-9a-f]{6})`, border `(#[0-9a-f]{6})`/i,
    );
    expect([
      token("--color-exposed"),
      token("--color-exposed-tint"),
      token("--color-exposed-border"),
    ]).toEqual([match?.[1], match?.[2], match?.[3]]);
  });

  it("blue: fill and text shades with their hovers", () => {
    const text = section("### Blue");
    const fill = text.match(/^\| Fill:[^|]*\| `(#[0-9a-f]{6})` \| `(#[0-9a-f]{6})` \|/im);
    const link = text.match(/^\| Text:[^|]*\| `(#[0-9a-f]{6})` \| `(#[0-9a-f]{6})` \|/im);
    expect([token("--color-action"), token("--color-action-hover")]).toEqual([
      fill?.[1],
      fill?.[2],
    ]);
    expect([token("--color-link"), token("--color-link-hover")]).toEqual([link?.[1], link?.[2]]);
  });

  it("diff colors", () => {
    const text = section("### Diffs");
    for (const [line, prefix] of [
      ["Removed", "removed"],
      ["Added", "added"],
    ] as const) {
      const match = text.match(
        new RegExp(`^\\| ${line} \\| \`(#[0-9a-f]{6})\` \\| \`(#[0-9a-f]{6})\``, "im"),
      );
      expect(token(`--color-diff-${prefix}`)).toBe(match?.[1]);
      expect(token(`--color-diff-${prefix}-background`)).toBe(match?.[2]);
    }
  });

  it("the identity palette, all eight", () => {
    let found = 0;
    for (const match of section("### Identity palette").matchAll(
      /\| ([A-Z][a-z]+) \| `(#[0-9a-f]{6})`/g,
    )) {
      expect(token(`--color-identity-${(match[1] ?? "").toLowerCase()}`)).toBe(match[2]);
      found += 1;
    }
    expect(found).toBe(8);
  });

  it("the dusty palette, all five", () => {
    let found = 0;
    for (const match of section("#### Dusty palette").matchAll(
      /^\| ([A-Z][a-z]+) \| `(#[0-9a-f]{6})` \|/gm,
    )) {
      expect(token(`--color-dusty-${(match[1] ?? "").toLowerCase()}`)).toBe(match[2]);
      found += 1;
    }
    expect(found).toBe(5);
  });

  it("the type scale: sizes, line heights and the font stacks", () => {
    const names = ["metric", "title", "heading", "body", "secondary", "badge"];
    const rows = [...section("### Type").matchAll(/^\| (\d+) \/ (\d+)px \|/gm)];
    expect(rows).toHaveLength(names.length);
    for (const [position, row] of rows.entries()) {
      const name = names[position] ?? "";
      expect(token(`--text-${name}`)).toBe(`${row[1] ?? ""}px`);
      expect(token(`--text-${name}--line-height`)).toBe(`${row[2] ?? ""}px`);
    }
    const stacks = [
      ...section("### Type").matchAll(
        /`((?:Roboto|'Roboto Mono')[^`]*sans-serif|'Roboto Mono'[^`]*monospace)`/g,
      ),
    ];
    const normalized = (stack: string) => stack.replaceAll("'", '"');
    expect(token("--font-sans")).toBe(normalized(stacks[0]?.[1] ?? "").toLowerCase());
    expect(token("--font-mono")).toBe(normalized(stacks[1]?.[1] ?? "").toLowerCase());
  });

  it("the spacing scale and control height", () => {
    const listed = guide.match(/4px grid, plus 2 and 6 for tight spots: ([\d, ]+)\./)?.[1] ?? "";
    const expected = listed.split(",").map((value) => Number(value.trim()));
    const themed: number[] = [];
    for (const [name, value] of tokens)
      if (/^--spacing-[\d.]+$/.test(name) && value !== "0px") themed.push(Number.parseFloat(value));

    expect(themed.sort((first, second) => first - second)).toEqual(expected);
    // Each Tailwind unit is 4px, so p-4 is the guide's 16px.
    for (const [name, value] of tokens) {
      const unit = /^--spacing-([\d.]+)$/.exec(name)?.[1];
      if (unit !== undefined) expect(Number.parseFloat(value)).toBe(Number(unit) * 4);
    }
    const control = guide.match(/Control height \| (\d+)px/)?.[1];
    expect(token("--spacing-control")).toBe(`${control ?? ""}px`);
  });

  it("corners", () => {
    expect(token("--radius-chip")).toBe(
      `${guide.match(/(\d+)px for chips and tags/)?.[1] ?? ""}px`,
    );
    expect(token("--radius-control")).toBe(`${guide.match(/(\d+)px for controls/)?.[1] ?? ""}px`);
    expect(token("--radius-card")).toBe(`${guide.match(/(\d+)px for cards/)?.[1] ?? ""}px`);
  });

  it("the one shadow", () => {
    const normalize = (shadow: string) => shadow.replaceAll(" ", "").replaceAll("0.", ".");
    const guideShadow = guide.match(/all share one: `([^`]+)`/)?.[1] ?? "";
    expect(normalize(token("--shadow-floating"))).toBe(normalize(guideShadow));
  });
});
