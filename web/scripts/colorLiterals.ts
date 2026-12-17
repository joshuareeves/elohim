import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";

/** One color literal found in a source file. */
export interface ColorLiteral {
  file: string;
  line: number;
  text: string;
}

// CSS named colors. `transparent` and `currentcolor` are not here: they name no
// color of their own, so they are allowed.
const NamedColors = new Set([
  "aliceblue",
  "antiquewhite",
  "aqua",
  "aquamarine",
  "azure",
  "beige",
  "bisque",
  "black",
  "blanchedalmond",
  "blue",
  "blueviolet",
  "brown",
  "burlywood",
  "cadetblue",
  "chartreuse",
  "chocolate",
  "coral",
  "cornflowerblue",
  "cornsilk",
  "crimson",
  "cyan",
  "darkblue",
  "darkcyan",
  "darkgoldenrod",
  "darkgray",
  "darkgreen",
  "darkgrey",
  "darkkhaki",
  "darkmagenta",
  "darkolivegreen",
  "darkorange",
  "darkorchid",
  "darkred",
  "darksalmon",
  "darkseagreen",
  "darkslateblue",
  "darkslategray",
  "darkslategrey",
  "darkturquoise",
  "darkviolet",
  "deeppink",
  "deepskyblue",
  "dimgray",
  "dimgrey",
  "dodgerblue",
  "firebrick",
  "floralwhite",
  "forestgreen",
  "fuchsia",
  "gainsboro",
  "ghostwhite",
  "gold",
  "goldenrod",
  "gray",
  "green",
  "greenyellow",
  "grey",
  "honeydew",
  "hotpink",
  "indianred",
  "indigo",
  "ivory",
  "khaki",
  "lavender",
  "lavenderblush",
  "lawngreen",
  "lemonchiffon",
  "lightblue",
  "lightcoral",
  "lightcyan",
  "lightgoldenrodyellow",
  "lightgray",
  "lightgreen",
  "lightgrey",
  "lightpink",
  "lightsalmon",
  "lightseagreen",
  "lightskyblue",
  "lightslategray",
  "lightslategrey",
  "lightsteelblue",
  "lightyellow",
  "lime",
  "limegreen",
  "linen",
  "magenta",
  "maroon",
  "mediumaquamarine",
  "mediumblue",
  "mediumorchid",
  "mediumpurple",
  "mediumseagreen",
  "mediumslateblue",
  "mediumspringgreen",
  "mediumturquoise",
  "mediumvioletred",
  "midnightblue",
  "mintcream",
  "mistyrose",
  "moccasin",
  "navajowhite",
  "navy",
  "oldlace",
  "olive",
  "olivedrab",
  "orange",
  "orangered",
  "orchid",
  "palegoldenrod",
  "palegreen",
  "paleturquoise",
  "palevioletred",
  "papayawhip",
  "peachpuff",
  "peru",
  "pink",
  "plum",
  "powderblue",
  "purple",
  "rebeccapurple",
  "red",
  "rosybrown",
  "royalblue",
  "saddlebrown",
  "salmon",
  "sandybrown",
  "seagreen",
  "seashell",
  "sienna",
  "silver",
  "skyblue",
  "slateblue",
  "slategray",
  "slategrey",
  "snow",
  "springgreen",
  "steelblue",
  "tan",
  "teal",
  "thistle",
  "tomato",
  "turquoise",
  "violet",
  "wheat",
  "white",
  "whitesmoke",
  "yellow",
  "yellowgreen",
]);

// A hex color not glued to a word (so `&#123;` entities and `a#b` stay clear)
// and not followed by more word characters (so `#add-item` is a selector).
const HexadecimalColor = /(?<![\w&])#(?:[0-9a-f]{8}|[0-9a-f]{6}|[0-9a-f]{3,4})(?![\w-])/gi;
const ColorFunction = /\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix|light-dark)\(/gi;
// Tailwind's default palette is switched off in tokens.css, so a class like
// bg-red-500 would silently do nothing; failing here tells the author why.
const DefaultPaletteClass =
  /\b(?:bg|text|border|fill|stroke|ring|divide|outline|from|via|to|accent|caret|shadow|decoration)-(?:white|black|slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)(?:-\d{2,3})?\b/g;
// Declarations whose value is or contains a color; the value is captured.
const ColorDeclaration =
  /(?:^|[;{\s"'])(?:[\w-]*color|fill|stroke|background[\w-]*|border[\w-]*|outline[\w-]*|box-shadow|text-shadow|filter)\s*:\s*([^;}"']*)/gi;
// The same properties with a quoted value: d3's .attr("fill", "steelblue") and
// .style("stroke", "white"), and object styles like { color: 'red' }. The key
// (1) and the separator (2) are captured, then the value (3). The key starts
// at a word boundary, so statusFilter is not a filter.
const QuotedColorValue =
  /["']?((?<![\w-])(?:[\w-]*color|fill|stroke|background[\w-]*|border[\w-]*|outline[\w-]*|box-shadow|text-shadow|filter))["']?\s*([,:])\s*["']([^"']*)["']/gi;

// CSS properties whose name ends in "color", without hyphens and lower-cased
// (so caret-color and caretColor are the same). Those starting with
// background, border or outline are covered by prefix.
const ColorProperties = new Set([
  "color",
  "accentcolor",
  "caretcolor",
  "columnrulecolor",
  "floodcolor",
  "lightingcolor",
  "scrollbarcolor",
  "stopcolor",
  "textdecorationcolor",
  "textemphasiscolor",
  "webkittaphighlightcolor",
  "webkittextfillcolor",
  "webkittextstrokecolor",
]);

// The guide's identity and dusty names (teal, lavender...) are also CSS color
// names, and the app stores them as data (a machine's chip color is "teal").
// Under a data key such as chipColor they name a palette entry, not a color
// literal. Anywhere the browser would draw them (a CSS property, or d3's
// .attr and .style, whose first argument names one) they would draw the CSS
// color instead of the token, so there they stay literals.
function isPaletteDataKey(key: string, separator: string): boolean {
  if (separator === ",") return false;
  const property = key.toLowerCase().replaceAll("-", "");
  return (
    property.endsWith("color") &&
    !ColorProperties.has(property) &&
    !/^(?:background|border|outline)/.test(property)
  );
}

// The palette names come from the theme, which the token tests tie to the guide.
function readPaletteNames(): Set<string> {
  const tokens = readFileSync(fileURLToPath(new URL("../src/tokens.css", import.meta.url)), "utf8");
  const names = new Set<string>();
  for (const match of tokens.matchAll(/--color-(?:identity|dusty)-([a-z]+):/g))
    names.add(match[1] ?? "");

  return names;
}
const paletteNames = readPaletteNames();
// SVG and HTML attributes that take a color.
const ColorAttribute =
  /\s(?::)?(?:fill|stroke|color|stop-color|flood-color|lighting-color)\s*=\s*["']([a-z]+)["']/gi;
// Tailwind arbitrary values: bg-[red], text-[white], [color:red].
const ArbitraryValue = /\b[\w-]+-\[([a-z]+)\]|\[[\w-]*color:\s*([a-z]+)\]/gi;
// Where a `#word` is a link or reference, not a color: href="#face", url(#face).
const HashReference =
  /(?:\b(?:xlink:)?href|\bto|\bid|\bfor|\bsrc)\s*=\s*["'][^"']*["']|url\(\s*["']?#[^)]*\)/gi;

// Words that are part of a hyphenated name (fill-identity-teal) are token or
// class names, not colors; `allowed` lists names exempt in this context.
function namedColorsIn(text: string, allowed: Set<string> = new Set()): string[] {
  const found: string[] = [];
  for (const word of text.replace(/var\([^)]*\)/gi, "").match(/(?<![\w-])[a-z]+(?![\w-])/gi) ??
    []) {
    const lowered = word.toLowerCase();
    if (NamedColors.has(lowered) && !allowed.has(lowered)) found.push(word);
  }

  return found;
}

function addMatches(found: string[], text: string, pattern: RegExp): void {
  for (const match of text.matchAll(pattern)) found.push(match[0]);
}

/**
 * Finds color literals in one file's text: hex colors, color functions, named
 * colors (in color declarations, quoted style values such as d3 `.attr("fill", "steelblue")`,
 * color attributes and Tailwind arbitrary values) and Tailwind default-palette classes. Colors belong in tokens.css
 * and are used by token name; `task check` runs this over web/src.
 */
export function findColorLiterals(file: string, text: string): ColorLiteral[] {
  const found: ColorLiteral[] = [];
  const lines = text.split("\n");
  for (const [lineIndex, line] of lines.entries()) {
    const matched: string[] = [];
    addMatches(
      matched,
      line.replace(HashReference, (reference) => " ".repeat(reference.length)),
      HexadecimalColor,
    );
    addMatches(matched, line, ColorFunction);
    addMatches(matched, line, DefaultPaletteClass);
    for (const match of line.matchAll(ColorDeclaration))
      matched.push(...namedColorsIn(match[1] ?? ""));
    for (const match of line.matchAll(QuotedColorValue)) {
      const allowed = isPaletteDataKey(match[1] ?? "", match[2] ?? "") ? paletteNames : undefined;
      matched.push(...namedColorsIn(match[3] ?? "", allowed));
    }
    for (const match of line.matchAll(ColorAttribute))
      matched.push(...namedColorsIn(match[1] ?? ""));
    for (const match of line.matchAll(ArbitraryValue))
      matched.push(...namedColorsIn(match[1] ?? match[2] ?? ""));
    for (const literal of matched) found.push({ file, line: lineIndex + 1, text: literal });
  }
  return found;
}

const CheckedExtensions = new Set([".css", ".vue", ".ts", ".html", ".svg"]);
// Token definitions are the one allowed home; the generated API types hold
// strings from the OpenAPI document, not styling.
const ExemptFiles = new Set(["tokens.css", "api/openapi.gen.ts"]);

function listSourceFiles(directory: string): string[] {
  const files: string[] = [];
  for (const entry of readdirSync(directory, { withFileTypes: true })) {
    const path = join(directory, entry.name);
    if (entry.isDirectory()) files.push(...listSourceFiles(path));
    else if (CheckedExtensions.has(entry.name.slice(entry.name.lastIndexOf(".")))) files.push(path);
  }
  return files;
}

/** Scans every source file under `sourceDirectory`, skipping the token definitions. */
export function findColorLiteralsInDirectory(sourceDirectory: string): ColorLiteral[] {
  const found: ColorLiteral[] = [];
  for (const path of listSourceFiles(sourceDirectory)) {
    const relativePath = relative(sourceDirectory, path);
    if (ExemptFiles.has(relativePath)) continue;
    found.push(...findColorLiterals(relativePath, readFileSync(path, "utf8")));
  }
  return found;
}
